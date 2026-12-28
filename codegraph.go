package main

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	goprinter "go/printer"
	"go/token"
	"math"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"runtime/debug"
	"slices"
	"sort"
	"strings"
	"sync"
)

// The analyzers here read source files and turn them into the Graph in
// graph.go: which files exist, their top-level declarations, and which files
// depend on which. Go is parsed with the standard library; other languages
// use line-oriented patterns, which cover the common declaration and import
// forms without a parser dependency.
//
// JS and TS imports skip comments and span lines, and resolve through
// tsconfig paths and workspace packages; Vue, Svelte, Astro and MDX files
// are read as the scripts inside them (jsresolve.go).

const maxSourceSize = 512 << 10

var maxGraphFiles = 50000 // a variable for tests

// Test code lives in test files or test directories, by each language's
// convention. Fixtures, examples and vendored code aren't the project's own
// code, so they stay out of the graph.
var (
	testDirs  = map[string]bool{"test": true, "tests": true, "__tests__": true}
	graphSkip = map[string]bool{"testdata": true, "examples": true, "example": true, "fixtures": true, "vendor": true, "third_party": true}
)

// inDir reports whether any directory in rel's path is in dirs. It runs for
// every file in the tree, so it doesn't allocate.
func inDir(rel string, dirs map[string]bool) bool {
	dir := path.Dir(rel)
	for dir != "." && dir != "" {
		part := dir
		if i := strings.IndexByte(dir, '/'); i >= 0 {
			part, dir = dir[:i], dir[i+1:]
		} else {
			dir = ""
		}
		if dirs[part] {
			return true
		}
	}
	return false
}

func isTestRel(rel string) bool {
	base := path.Base(rel)
	if strings.HasSuffix(base, ".go") {
		// In Go only _test.go files are tests: test/ folders and test_*.go
		// hold shared helpers and e2e frameworks that other code imports.
		return strings.HasSuffix(base, "_test.go")
	}
	if l := langOf(base); (l == "java" || l == "kt") && isJVMTest(rel) {
		return true
	}
	return strings.Contains(base, ".test.") || strings.Contains(base, ".spec.") || strings.HasPrefix(base, "test_") ||
		strings.HasSuffix(base, "_test.py") || inDir(rel, testDirs)
}

// fileFacts is what one analyzer pass learns about one file.
type fileFacts struct {
	broken  bool // Go that doesn't parse
	symbols []string
	targets []string  // resolved dependencies (non-Go)
	goFacts *goFacts  // Go files; resolved once every file is parsed
	jvm     *jvmFacts // Java and Kotlin files; the same
}

// jsConfigPath maps a config path relative to root to a readable file, or "".
// Inherited configs may sit above root, as a monorepo's base tsconfig does,
// but not outside the enclosing git repository (root itself outside one),
// even through symlinks: a cloned project must not choose files to read
// from elsewhere on the machine. A FIFO, device or oversized file is never read.
func jsConfigPath(root string) func(string) string {
	resolved, err := resolveRoot(root)
	if err != nil {
		return func(string) string { return "" }
	}
	top := gitTop(resolved)
	if top == "" {
		top = resolved
	}
	return func(rel string) string {
		within, err := filepath.Rel(top, filepath.Join(resolved, filepath.FromSlash(rel)))
		if err != nil {
			return ""
		}
		p, err := confine(top, within)
		if err != nil {
			return ""
		}
		info, err := os.Stat(p)
		if err != nil || !info.Mode().IsRegular() || info.Size() > maxSourceSize {
			return ""
		}
		return p
	}
}

// buildGraph analyzes the source files in t. With tests, test files join
// the graph too, so each file's tests can be found; --entry and --ai don't
// need them and skip reading them, which on Go-heavy repos is a third of
// the parsing. With symbols, each file keeps its declarations' signatures,
// which only --ai prints.
func buildGraph(root string, t *Tree, tests, symbols bool) *Graph {
	return buildGraphWith(root, t, tests, symbols, nil)
}

// buildGraphWith is buildGraph with deleted files in the graph too, so
// what still depends on them can be found. gone maps their paths to what
// they held, which Go, Java and Kotlin need: they link to what files declare.
func buildGraphWith(root string, t *Tree, tests, symbols bool, gone map[string][]byte) *Graph {
	src := graphSources(t, tests)
	nodes := src.nodes
	for _, rel := range sortedPaths(gone) {
		if langOf(rel) != "" && !inDir(rel, graphSkip) && (tests || !isTestRel(rel)) {
			nodes = append(nodes, &Node{Name: path.Base(rel), Rel: rel, Missing: true})
		}
	}
	defer parseMemory(len(nodes))()

	b := newGraphBuilder(len(nodes))
	exists := map[string]bool{}
	for _, n := range nodes {
		b.add(GraphFile{Rel: n.Rel, Test: isTestRel(n.Rel), Gone: n.Missing})
		exists[n.Rel] = true
	}
	r := resolver{exists: exists, goModules: goModules(t, src.goMods), pyRoots: src.pyRoots}
	r.pyExports = pyReexports(nodes, t, r)
	r.rs = loadRSProject(src.cargos, func(rel string) string { return filepath.Join(root, filepath.FromSlash(rel)) }, exists)
	if len(src.jsConfigs)+len(src.jsManifests) > 0 {
		r.js = loadJSProject(src.jsConfigs, src.jsManifests, jsConfigPath(root))
	}

	// Parse in parallel: reading and parsing dominate on large repos.
	facts := make([]fileFacts, len(nodes))
	inParallel(len(nodes), func(i int) {
		if nodes[i].Missing {
			src := gone[nodes[i].Rel]
			if lang := langOf(nodes[i].Name); lang == "java" || lang == "kt" {
				facts[i].jvm = parseJVM(lang, nodes[i].Name, src)
			} else if _, gf := goDecls(nodes[i].Rel, src, false); gf != nil {
				facts[i].goFacts = &goFacts{pkg: gf.pkg, declares: gf.declares, methods: gf.methods} // what it offers; what it used doesn't matter now
			}
			return
		}
		facts[i] = parseSource(nodes[i], t.FSPath(nodes[i]), symbols && !b.files[i].Test, r)
	})

	for i, f := range facts {
		b.files[i].Symbols = f.symbols
		for _, target := range f.targets {
			b.link(FileID(i), b.byRel[target])
		}
	}
	linkGo(b, facts, r)
	r.jvm = linkJVM(b, facts)
	g := b.build()
	g.blind = src.blind
	for i, f := range facts {
		if f.broken {
			g.blind.broken = append(g.blind.broken, b.files[i].Rel)
		}
	}
	g.goIfaces, g.goOutside = goDispatch(g, facts, r)
	g.why = explainer(t, nodes, r, gone)
	return g
}

// sources are what a graph is built from: the source files, and the
// manifests and configs that say how their imports resolve.
type sources struct {
	nodes, goMods                           []*Node
	jsConfigs, jsManifests, pyRoots, cargos []string
	blind                                   blindSpots
}

func graphSources(t *Tree, tests bool) sources {
	var s sources
	walk(t.Root, func(n *Node) {
		if n.IsDir || n.Missing {
			return
		}
		switch n.Name {
		case "tsconfig.json", "jsconfig.json":
			s.jsConfigs = append(s.jsConfigs, n.Rel)
		case "package.json":
			s.jsManifests = append(s.jsManifests, n.Rel)
		case "Cargo.toml":
			s.cargos = append(s.cargos, n.Rel)
		case "pyproject.toml", "setup.py", "setup.cfg":
			s.pyRoots = append(s.pyRoots, path.Dir(n.Rel), path.Join(path.Dir(n.Rel), "src"))
		}
		isMod, lang := n.Name == "go.mod", langOf(n.Name) // cheap checks first: this visits every file
		if (!isMod && lang == "") || inDir(n.Rel, graphSkip) {
			return
		}
		if isMod {
			s.goMods = append(s.goMods, n)
		} else if tests || !isTestRel(n.Rel) {
			if len(s.nodes) >= maxGraphFiles {
				s.blind.beyond++
				return
			}
			if n.Size > maxSourceSize {
				s.blind.large = append(s.blind.large, n.Rel)
			}
			s.nodes = append(s.nodes, n)
		}
	})
	return s
}

// parseMemory sets the garbage collector for parsing files, and returns
// what restores it. Parsing allocates heavily and briefly; trade some memory
// for less GC, up to a soft limit: in Kubernetes, 13k files peak at ~110 MB
// live, and the limit halves peak memory (450 MB to 240 MB) at the same speed.
func parseMemory(files int) (restore func()) {
	gc := debug.SetGCPercent(400)
	limit := debug.SetMemoryLimit(-1)
	if limit == math.MaxInt64 { // GOMEMLIMIT unset
		debug.SetMemoryLimit(max(256<<20, int64(files)*20<<10))
	}
	return func() {
		debug.SetGCPercent(gc)
		debug.SetMemoryLimit(limit)
	}
}

// inParallel runs f(0) to f(n-1), one goroutine per CPU.
func inParallel(n int, f func(i int)) {
	next := make(chan int)
	var wg sync.WaitGroup
	for w := 0; w < runtime.NumCPU(); w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range next {
				f(i)
			}
		}()
	}
	for i := 0; i < n; i++ {
		next <- i
	}
	close(next)
	wg.Wait()
}

// explainer answers Graph.Why by re-reading the two files: for Go, the
// names one uses from the other; for the rest, the import that resolved to
// it. Graph.Files[i] is nodes[i]. It's safe for concurrent use.
func explainer(t *Tree, nodes []*Node, r resolver, gone map[string][]byte) func(from, to FileID) (string, []string) {
	// A query asks about many edges into or out of one file: parse each file once.
	var mu sync.Mutex
	goCache := map[FileID]*goFacts{}
	type read struct {
		src   []byte
		specs []string
	}
	readCache := map[FileID]read{}
	parseGo := func(id FileID) *goFacts {
		mu.Lock()
		gf, ok := goCache[id]
		mu.Unlock()
		if ok {
			return gf
		}
		src, err := gone[nodes[id].Rel], error(nil)
		if !nodes[id].Missing {
			src, err = os.ReadFile(t.FSPath(nodes[id]))
		}
		if err == nil {
			_, gf = goDecls(nodes[id].Name, src, false)
		}
		mu.Lock()
		goCache[id] = gf
		mu.Unlock()
		return gf
	}
	return func(from, to FileID) (string, []string) {
		fn, tn := nodes[from], nodes[to]
		lang := langOf(fn.Name)
		if lang == "java" || lang == "kt" {
			read := func(n *Node) *jvmFacts {
				src := gone[n.Rel]
				if !n.Missing {
					src, _ = os.ReadFile(t.FSPath(n))
				}
				return parseJVM(langOf(n.Name), n.Name, src)
			}
			return jvmReason(r.jvm, read(fn), read(tn), tn.Rel), nil
		}
		if lang != "go" {
			mu.Lock()
			file, ok := readCache[from]
			mu.Unlock()
			if !ok {
				if src, err := os.ReadFile(t.FSPath(fn)); err == nil {
					file.src = src
					_, file.specs = scanDecls(lang, componentScript(fn.Name, src), false)
				}
				mu.Lock()
				readCache[from] = file
				mu.Unlock()
			}
			if specs := importsOf(r, lang, fn.Rel, tn.Rel, file.specs); len(specs) > 0 {
				var names []string
				if lang == "js" && !isComponent(tn.Name) { // a component's names are its props, set in markup
					names = jsNamesUsed(componentScript(fn.Name, file.src), file.src, specs)
				}
				return "imports " + specs[0], names
			}
			if !isTestRel(fn.Rel) {
				return "", nil
			}
			for _, p := range namedPaths(lang, file.src) {
				if r.namedFile(fn.Rel, p) == tn.Rel {
					return "names " + p, nil
				}
			}
			return "", nil
		}
		ff, tf := parseGo(from), parseGo(to)
		if ff == nil || tf == nil {
			return "", nil
		}
		return goReason(r, fn.Rel, tn.Rel, ff, tf)
	}
}

// importsOf are the imports in from, of specs, that resolve to to.
func importsOf(r resolver, lang, from, to string, specs []string) []string {
	var found []string
	for _, spec := range specs {
		if slices.Contains(r.resolve(lang, from, spec), to) && !slices.Contains(found, spec) {
			found = append(found, spec)
		}
	}
	return found
}

// goReason is what Go file from uses from to: the names it declares, used
// directly within one package or through an import, with the import path
// when no name can be pinned down.
func goReason(r resolver, from, to string, ff, tf *goFacts) (string, []string) {
	declared := map[string]bool{}
	for _, d := range tf.declares {
		declared[d] = true
	}
	var names []string
	if path.Dir(from) == path.Dir(to) && ff.pkg == tf.pkg {
		for name := range ff.uses {
			if declared[name] {
				names = append(names, name)
			}
		}
		names = append(names, methodsCalled(ff, tf, declared)...)
		if len(names) == 0 {
			return "declares a type with methods there", nil
		}
		return "uses " + someOf(names), names
	}
	for _, imp := range ff.imports {
		if dir, ok := r.goPackageDir(imp.path); !ok || dir != path.Dir(to) {
			continue
		}
		pkg := imp.name
		if pkg == "" {
			pkg = tf.pkg
		}
		var shown []string
		for sel := range ff.selectors {
			if sel[0] == pkg && declared[sel[1]] {
				names = append(names, sel[1])
				shown = append(shown, pkg+"."+sel[1])
			}
		}
		if len(names) == 0 {
			if names = methodsCalled(ff, tf, declared); len(names) > 0 {
				return "uses " + someOf(names), names
			}
			return "imports " + imp.path, nil
		}
		return "uses " + someOf(shown), names
	}
	return "", nil
}

// methodsCalled are the methods tf declares on a type from elsewhere in the
// package that ff calls, like func (r resolver) probe() called as r.probe():
// changing one breaks the caller as surely as a function would. Methods on
// tf's own types are covered by naming the type.
func methodsCalled(ff, tf *goFacts, declared map[string]bool) []string {
	var names []string
	for _, m := range tf.methods {
		if !declared[m[0]] && !declared[m[1]] && ff.called[m[1]] && !slices.Contains(names, m[1]) {
			names = append(names, m[1])
		}
	}
	return names
}

// someOf lists up to three names, sorted, and counts the rest.
func someOf(names []string) string {
	sort.Strings(names)
	if len(names) <= 3 {
		return strings.Join(names, ", ")
	}
	return strings.Join(names[:3], ", ") + fmt.Sprintf(" +%d more", len(names)-3)
}

// parseSource reads one file and resolves what it can on its own. The
// resolver is read-only, so this is safe to run concurrently.
func parseSource(n *Node, fsPath string, wantSymbols bool, r resolver) fileFacts {
	var f fileFacts
	src, ok := readSource(n, fsPath)
	if !ok {
		return f
	}
	lang := langOf(n.Name)
	if lang == "go" {
		f.symbols, f.goFacts = goDecls(fsPath, src, wantSymbols)
		f.broken = f.goFacts == nil || f.goFacts.broken
		return f
	}
	if lang == "java" || lang == "kt" {
		f.jvm = parseJVM(lang, n.Name, src)
		if wantSymbols {
			f.symbols, _ = scanDecls(lang, src, true)
		}
		return f
	}
	var specs []string
	f.symbols, specs = scanDecls(lang, componentScript(n.Name, src), wantSymbols)
	for _, spec := range specs {
		for _, target := range r.resolve(lang, n.Rel, spec) {
			if target != n.Rel {
				f.targets = append(f.targets, target)
			}
		}
	}
	if isTestRel(n.Rel) {
		for _, p := range namedPaths(lang, src) {
			if target := r.namedFile(n.Rel, p); target != "" && target != n.Rel {
				f.targets = append(f.targets, target)
			}
		}
	}
	return f
}

// sourcePath is a call whose first argument is a path to a JavaScript,
// TypeScript or Python file, with a folder in it. Paths elsewhere, as in
// files: ["src/index.ts"], are as often a test's sample data.
var sourcePath = regexp.MustCompile(`\w\(\s*["']([\w@.-]+(?:/[\w@.\[\]()+-]+)+\.(?:[cm]?[jt]sx?|vue|svelte|astro|py))["']`)

// namedPaths are the source files a JavaScript or Python test names in a
// string, to read, compile or run rather than import.
func namedPaths(lang string, src []byte) []string {
	if lang != "js" && lang != "py" {
		return nil
	}
	if lang == "js" {
		src = stripJSComments(src)
	}
	var paths []string
	for _, m := range sourcePath.FindAllSubmatch(src, -1) {
		paths = append(paths, string(m[1]))
	}
	return paths
}

// namedFile is the file p names in a test: from the test's folder, or from
// the folder tests are run in, one above it. "" when there's none.
func (r resolver) namedFile(from, p string) string {
	for dir := path.Dir(from); ; dir = path.Dir(dir) {
		if f := path.Join(dir, p); r.exists[f] {
			return f
		}
		if dir == "." || strings.HasPrefix(p, ".") {
			return ""
		}
	}
}

// readSource reads a file to parse, unless it's too large or binary.
func readSource(n *Node, fsPath string) ([]byte, bool) {
	if n.Size > maxSourceSize {
		return nil, false
	}
	src, err := os.ReadFile(fsPath)
	return src, err == nil && bytes.IndexByte(src, 0) < 0
}

func langOf(name string) string {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".go":
		return "go"
	case ".ts", ".tsx", ".js", ".jsx", ".mjs", ".cjs", ".mts", ".cts", ".vue", ".svelte", ".astro", ".mdx":
		return "js"
	case ".py":
		return "py"
	case ".rs":
		return "rs"
	case ".java":
		return "java"
	case ".kt":
		return "kt"
	}
	return ""
}

// ---------- Go ----------

// goFacts is what a Go file declares and references. Edges come from it
// once every file is parsed, because they depend on what other files declare.
type goFacts struct {
	pkg       string
	broken    bool            // it doesn't parse: these are what could be read
	declares  []string        // top-level names
	methods   [][2]string     // {receiver type, method}: not links, only what a "uses" reason names
	uses      map[string]bool // every identifier: same-package references
	called    map[string]bool // every x.Name selector's Name, for methods
	ifaces    []string        // methods of the interfaces it declares
	imports   []goImport
	selectors map[[2]string]bool // {"pkg", "Name"} for every pkg.Name selector on a bare identifier
}

type goImport struct{ path, name string } // name is "" unless the import is renamed

// parseGoFile parses a Go file, keeping what it can of one that doesn't
// parse: a file being edited still declares and uses most of what it did.
// It's nil for a file without even a package clause.
func parseGoFile(fset *token.FileSet, filename string, src []byte) (file *ast.File, broken bool) {
	file, err := parser.ParseFile(fset, filename, src, parser.AllErrors)
	if file == nil || err != nil && (file.Name == nil || file.Name.Name == "" || file.Name.Name == "_") {
		return nil, true
	}
	return file, err != nil
}

// goDecls parses a Go file for its declarations (with signatures when
// wantSymbols) and its references.
func goDecls(filename string, src []byte, wantSymbols bool) ([]string, *goFacts) {
	fset := token.NewFileSet()
	// Scopes are resolved so a local can be told from a package-level name.
	file, broken := parseGoFile(fset, filename, src)
	if file == nil {
		return nil, nil
	}
	gf := &goFacts{pkg: file.Name.Name, broken: broken, uses: map[string]bool{}, called: map[string]bool{}, selectors: map[[2]string]bool{}}
	goRefs(file, gf, goImports(file, gf))
	goDeclares(file, gf)
	if !wantSymbols {
		return nil, gf
	}
	return goSignatures(fset, file), gf
}

// goImports records file's imports in gf and returns the names they may be
// referred to by. Only selectors that could be on an imported package are
// kept: every file's selectors are held until linking, so this bounds
// memory. If a package's name isn't guessable from its path, its import
// falls back to depending on the whole package, so nothing is lost.
func goImports(file *ast.File, gf *goFacts) map[string]bool {
	pkgNames := map[string]bool{}
	for _, imp := range file.Imports {
		gi := goImport{path: strings.Trim(imp.Path.Value, `"`)}
		if imp.Name != nil {
			gi.name = imp.Name.Name
			pkgNames[gi.name] = true
		} else {
			for _, n := range guessPkgNames(gi.path) {
				pkgNames[n] = true
			}
		}
		gf.imports = append(gf.imports, gi)
	}
	return pkgNames
}

// goDeclares records file's top-level names and methods in gf.
func goDeclares(file *ast.File, gf *goFacts) {
	for _, d := range file.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			if d.Recv != nil {
				gf.methods = append(gf.methods, [2]string{recvType(d.Recv), d.Name.Name})
			} else if d.Name.Name != "main" && d.Name.Name != "init" {
				gf.declares = append(gf.declares, d.Name.Name)
			}
		case *ast.GenDecl:
			for _, s := range d.Specs {
				switch s := s.(type) {
				case *ast.TypeSpec:
					gf.declares = append(gf.declares, s.Name.Name)
				case *ast.ValueSpec:
					for _, n := range s.Names {
						if n.Name != "_" {
							gf.declares = append(gf.declares, n.Name)
						}
					}
				}
			}
		}
	}
}

// goSignatures are file's function and type signatures: exported API
// first; a program's unexported functions come after, since in package
// main nothing is exported.
func goSignatures(fset *token.FileSet, file *ast.File) []string {
	var symbols, private []string
	for _, d := range file.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			sig := &ast.FuncDecl{Recv: d.Recv, Name: d.Name, Type: d.Type} // no body, no doc
			var b bytes.Buffer
			goprinter.Fprint(&b, fset, sig)
			if d.Name.IsExported() {
				symbols = append(symbols, oneLine(b.String()))
			} else if d.Name.Name != "init" {
				private = append(private, oneLine(b.String()))
			}
		case *ast.GenDecl:
			for _, s := range d.Specs {
				if ts, ok := s.(*ast.TypeSpec); ok {
					decl := "type " + ts.Name.Name + " " + goTypeKind(ts.Type)
					if ts.Name.IsExported() {
						symbols = append(symbols, strings.TrimSpace(decl))
					} else {
						private = append(private, strings.TrimSpace(decl))
					}
				}
			}
		}
	}
	return append(symbols, private...)
}

// goRefs records what file refers to in gf: the package-level names it
// uses, every x.Name selector's Name, and pkg.Name on imported packages.
func goRefs(file *ast.File, gf *goFacts, pkgNames map[string]bool) {
	var visit func(ast.Node) bool
	visit = func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.Ident:
			// A package-level name: another file's (unresolved here), or
			// this file's. Anything else resolved is a local or parameter.
			if x.Obj == nil || file.Scope.Objects[x.Name] == x.Obj {
				gf.uses[x.Name] = true
			}
		case *ast.SelectorExpr: // x.Name: Name is a field, method or package member, not a use
			gf.called[x.Sel.Name] = true
			if id, ok := x.X.(*ast.Ident); ok && pkgNames[id.Name] {
				gf.selectors[[2]string{id.Name, x.Sel.Name}] = true
			}
			ast.Inspect(x.X, visit)
			return false
		case *ast.FuncDecl: // its own name isn't a use
			if x.Recv != nil {
				ast.Inspect(x.Recv, visit)
			}
			ast.Inspect(x.Type, visit)
			if x.Body != nil {
				ast.Inspect(x.Body, visit)
			}
			return false
		case *ast.InterfaceType:
			for _, m := range x.Methods.List {
				for _, n := range m.Names {
					gf.ifaces = append(gf.ifaces, n.Name)
				}
			}
		case *ast.GenDecl:
			return x.Tok != token.IMPORT
		}
		return true
	}
	for _, d := range file.Decls {
		ast.Inspect(d, visit)
	}
}

// recvType is a method receiver's type name: T for (t T), (t *T) or (t T[K]).
func recvType(recv *ast.FieldList) string {
	if len(recv.List) == 0 {
		return ""
	}
	return typeName(recv.List[0].Type)
}

// typeName is the name of a type of this package: T for T, *T or T[K], and
// "" for anything else, such as pkg.T or []T.
func typeName(t ast.Expr) string {
	if star, ok := t.(*ast.StarExpr); ok {
		t = star.X
	}
	switch x := t.(type) {
	case *ast.IndexExpr:
		t = x.X
	case *ast.IndexListExpr:
		t = x.X
	}
	if id, ok := t.(*ast.Ident); ok {
		return id.Name
	}
	return ""
}

// linkGo adds the Go edges, file to file:
//
//   - same package: a file depends on the files in its directory and
//     package that declare the names it uses (tests may also use test files);
//   - imports: a file depends on the files in the imported package that
//     declare the names it selects (pkg.Name). Blank and dot imports, and
//     imports whose selectors match nothing we parsed, depend on the whole
//     package, so no dependency is lost.
func linkGo(b *graphBuilder, facts []fileFacts, r resolver) {
	x := indexGo(b, facts, r)
	methods := goMethodsElsewhere(b, facts, x)
	for i, f := range facts {
		if gf := f.goFacts; gf != nil {
			id, k := FileID(i), goPkgKey(path.Dir(b.files[i].Rel), gf.pkg)
			x.linkSamePackage(b, id, gf, k)
			linkMethodCalls(b, id, gf.called, methods[k])
			for dir := range x.linkImports(b, id, gf) {
				linkMethodCalls(b, id, gf.called, methods[goPkgKey(dir, x.pkgOf[dir])])
			}
		}
	}
}

// goDispatch is what tells whether a Go method could be called through an
// interface: the methods of the project's own interfaces, and the folders
// of packages importing modules Sprout doesn't read.
func goDispatch(g *Graph, facts []fileFacts, r resolver) (ifaces, outside map[string]bool) {
	ifaces, outside = map[string]bool{}, map[string]bool{}
	// testify's assertions, in most tests, call nothing but String and Error.
	inert := map[string]bool{"github.com/stretchr/testify/assert": true, "github.com/stretchr/testify/require": true}
	for i, f := range facts {
		if f.goFacts == nil {
			continue
		}
		for _, m := range f.goFacts.ifaces {
			ifaces[m] = true
		}
		for _, imp := range f.goFacts.imports {
			// Only modules have a dot in their first element; the standard library doesn't.
			first, _, _ := strings.Cut(imp.path, "/")
			if _, inside := r.goPackageDir(imp.path); !inside && strings.Contains(first, ".") && !inert[imp.path] {
				outside[path.Dir(g.Files[i].Rel)] = true
			}
		}
	}
	return ifaces, outside
}

// goIndex is what linkGo looks names up in, built once. Declarations are
// kept per package, keyed by directory and package name, so each
// identifier costs one short-string lookup: linking visits every
// identifier in every file.
type goIndex struct {
	owner     map[string]goOwners            // declared in non-test files
	testOwner map[string]goOwners            // declared in test files
	again     map[string]map[string][]FileID // the other files declaring a name: open_linux.go next to open_darwin.go
	pkgOf     map[string]string              // dir -> package name of its non-test files
	pkgFiles  map[string][]FileID
	dirOf     map[string]string // import path -> package dir ("" if not in the tree)
	r         resolver
}

func goPkgKey(dir, pkg string) string { return dir + "\x00" + pkg }

func indexGo(b *graphBuilder, facts []fileFacts, r resolver) *goIndex {
	x := &goIndex{owner: map[string]goOwners{}, testOwner: map[string]goOwners{}, again: map[string]map[string][]FileID{}, pkgOf: map[string]string{},
		pkgFiles: map[string][]FileID{}, dirOf: map[string]string{}, r: r}
	for i, f := range facts {
		gf := f.goFacts
		if gf == nil {
			continue
		}
		id, dir := FileID(i), path.Dir(b.files[i].Rel)
		table := x.owner
		if b.files[i].Test {
			table = x.testOwner
		} else {
			if _, ok := x.pkgOf[dir]; !ok {
				x.pkgOf[dir] = gf.pkg
			}
			if x.pkgOf[dir] == gf.pkg {
				x.pkgFiles[dir] = append(x.pkgFiles[dir], id)
			}
		}
		k := goPkgKey(dir, gf.pkg)
		if table[k] == nil {
			table[k] = goOwners{}
		}
		for _, name := range gf.declares {
			if _, taken := table[k][name]; !taken {
				table[k][name] = id
			} else if !b.files[i].Test {
				if x.again[k] == nil {
					x.again[k] = map[string][]FileID{}
				}
				x.again[k][name] = append(x.again[k][name], id)
			}
		}
	}
	return x
}

// linkSamePackage links id to the files of its own package declaring the
// names it uses; a test may also use test files' names.
func (x *goIndex) linkSamePackage(b *graphBuilder, id FileID, gf *goFacts, k string) {
	same, sameTests, again := x.owner[k], x.testOwner[k], x.again[k]
	for name := range gf.uses {
		if t, ok := same[name]; ok {
			b.link(id, t)
			for _, t := range again[name] {
				b.link(id, t)
			}
		} else if b.files[id].Test {
			if t, ok := sameTests[name]; ok {
				b.link(id, t)
			}
		}
	}
}

// linkImports links id to the files of the packages it imports that
// declare the names it selects (pkg.Name); a blank or dot import, or one
// whose selectors match nothing, links the whole package. It returns the
// folders of the packages imported.
func (x *goIndex) linkImports(b *graphBuilder, id FileID, gf *goFacts) (dirs map[string]bool) {
	dirs = map[string]bool{}
	local := map[string]string{} // name the file refers to a package by -> its dir
	for _, imp := range gf.imports {
		dir, seen := x.dirOf[imp.path]
		if !seen {
			dir, _ = x.r.goPackageDir(imp.path)
			x.dirOf[imp.path] = dir
		}
		if dir == "" || len(x.pkgFiles[dir]) == 0 {
			continue
		}
		dirs[dir] = true
		name := imp.name
		if name == "" {
			name = x.pkgOf[dir]
		}
		if name == "_" || name == "." {
			x.linkPackage(b, id, dir)
			continue
		}
		local[name] = dir
	}
	resolved := map[string]bool{}
	for sel := range gf.selectors {
		if dir, ok := local[sel[0]]; ok {
			k := goPkgKey(dir, x.pkgOf[dir])
			if t, ok := x.owner[k][sel[1]]; ok {
				b.link(id, t)
				for _, t := range x.again[k][sel[1]] {
					b.link(id, t)
				}
				resolved[dir] = true
			}
		}
	}
	for _, dir := range local {
		if !resolved[dir] {
			x.linkPackage(b, id, dir)
		}
	}
	return dirs
}

func (x *goIndex) linkPackage(b *graphBuilder, id FileID, dir string) {
	for _, t := range x.pkgFiles[dir] {
		b.link(id, t)
	}
}

// linkMethodCalls links id to the files declaring the methods it calls.
func linkMethodCalls(b *graphBuilder, id FileID, called map[string]bool, methods map[string][]FileID) {
	for name := range called {
		for _, t := range methods[name] {
			if t != id {
				b.link(id, t)
			}
		}
	}
}

// goOwners maps the names a Go package declares to the file declaring each.
type goOwners map[string]FileID

// goMethodsElsewhere indexes, by package and method name, the non-test
// files declaring methods on a type from another file of their package,
// like cobra's flag_groups.go adding methods to Command. Nothing names such
// a file, so x.Method() calls are what link to it, and the type's own file
// is linked to it too: code can have a value of the type, and so call the
// method, without importing the package. Methods beside their type are
// reached through the type.
// ponytail: calls match by method name, so a common one (String, Equal)
// can link a file that calls it on another type; type checking would fix it.
func goMethodsElsewhere(b *graphBuilder, facts []fileFacts, x *goIndex) map[string]map[string][]FileID {
	methods := map[string]map[string][]FileID{}
	for i, f := range facts {
		gf := f.goFacts
		if gf == nil || b.files[i].Test {
			continue
		}
		k := goPkgKey(path.Dir(b.files[i].Rel), gf.pkg)
		for _, m := range gf.methods {
			t, ok := x.owner[k][m[0]]
			if again := x.again[k][m[0]]; !ok || t == FileID(i) || slices.Contains(again, FileID(i)) {
				continue
			}
			b.link(t, FileID(i))
			if methods[k] == nil {
				methods[k] = map[string][]FileID{}
			}
			if ids := methods[k][m[1]]; len(ids) == 0 || ids[len(ids)-1] != FileID(i) {
				methods[k][m[1]] = append(ids, FileID(i))
			}
		}
	}
	return methods
}

// guessPkgNames are the likely package names for an import path: its last
// element without a gopkg.in-style ".vN" suffix or a "go-" prefix, and for
// a major-version path like example.com/bar/v2, also "bar".
func guessPkgNames(importPath string) []string {
	clean := func(name string) string {
		if i := strings.IndexByte(name, '.'); i > 0 {
			name = name[:i]
		}
		return strings.TrimPrefix(name, "go-")
	}
	base := path.Base(importPath)
	names := []string{clean(base)}
	if len(base) > 1 && base[0] == 'v' && strings.Trim(base[1:], "0123456789") == "" {
		names = append(names, clean(path.Base(path.Dir(importPath))))
	}
	return names
}

func goTypeKind(e ast.Expr) string {
	switch e.(type) {
	case *ast.StructType:
		return "struct"
	case *ast.InterfaceType:
		return "interface"
	case *ast.FuncType:
		return "func"
	case *ast.MapType:
		return "map"
	}
	return ""
}

// goModule is one go.mod in the tree: its module path and directory.
type goModule struct{ path, dir string }

// goModules reads every go.mod in the tree, longest module path first, so
// imports resolve in multi-module repositories (kubernetes' staging/, for
// one), not just against the root module. When several declare the same
// path, as test fixtures copying the project's go.mod do (cli/cli's CodeQL
// tests), the shallowest one is the project.
func goModules(t *Tree, mods []*Node) []goModule {
	sort.SliceStable(mods, func(i, j int) bool {
		return strings.Count(mods[i].Rel, "/") < strings.Count(mods[j].Rel, "/")
	})
	seen := map[string]bool{}
	var out []goModule
	for _, n := range mods {
		data, err := os.ReadFile(t.FSPath(n))
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(data), "\n") {
			if m, ok := strings.CutPrefix(strings.TrimSpace(line), "module "); ok {
				if p := strings.Trim(strings.TrimSpace(m), `"`); !seen[p] {
					seen[p] = true
					out = append(out, goModule{p, path.Dir(n.Rel)})
				}
				break
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return len(out[i].path) > len(out[j].path) })
	return out
}

// ---------- other languages ----------

var declPatterns = map[string][]*regexp.Regexp{
	"js": {
		regexp.MustCompile(`^export\s+(?:default\s+)?(?:declare\s+)?(?:abstract\s+)?(?:async\s+)?(?:function\*?|class|interface|type|enum|const|let|var)\s+[A-Za-z_$][\w$]*.*`),
	},
	"py": {
		regexp.MustCompile(`^(?:async\s+)?def\s+[A-Za-z]\w*\s*\(.*`),
		regexp.MustCompile(`^class\s+[A-Za-z]\w*.*`),
	},
	"rs": {
		regexp.MustCompile(`^\s*pub(?:\([^)]*\))?\s+(?:async\s+)?(?:unsafe\s+)?(?:fn|struct|enum|trait|type|const)\s+\w+.*`),
	},
	"java": {
		regexp.MustCompile(`^\s*public\s+(?:(?:final|abstract|static|sealed)\s+)*(?:class|interface|enum|record)\s+\w+`),
	},
	"kt": {
		regexp.MustCompile(`^(?:(?:public|internal|data|sealed|open|abstract|enum)\s+)*(?:class|interface|object|fun)\s+[\w.<>]+.*`),
	},
}

var importPatterns = map[string][]*regexp.Regexp{
	"js": {
		regexp.MustCompile(`\b(?:import|export)\s[^'";]*?from\s*['"]([^'"]+)['"]`),
		regexp.MustCompile(`import\s*\(?\s*['"]([^'"]+)['"]`),
		regexp.MustCompile(`require\(\s*['"]([^'"]+)['"]\s*\)`),
	},
}

// scanDecls finds a non-Go file's declarations (with wantSymbols) and the
// import specs it names.
func scanDecls(lang string, src []byte, wantSymbols bool) (symbols, imports []string) {
	for _, line := range strings.Split(string(src), "\n") {
		for _, re := range declPatterns[lang] {
			if !wantSymbols {
				break // only the graph is wanted: skip the declaration patterns
			}
			if m := re.FindString(line); m != "" {
				symbols = append(symbols, trimDecl(m))
				break
			}
		}
	}
	switch lang {
	case "js":
		imports = jsImports(src)
	case "py":
		imports = pyImports(src)
	case "rs":
		imports = rsSpecs(src)
	case "java", "kt":
		imports = parseJVM(lang, "", src).imports
	}
	return symbols, imports
}

// trimDecl keeps a declaration's signature and drops its body or value:
// it cuts at the first "{" or "=" outside brackets, so generic defaults
// like <T = unknown> and default arguments survive.
func trimDecl(s string) string {
	depth := 0
	cut := len(s)
scan:
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '(', '[', '<':
			depth++
		case ')', ']':
			depth--
		case '>':
			if i > 0 && s[i-1] == '=' { // "=>" is an arrow, not a bracket
				continue
			}
			depth--
		case '{':
			if depth <= 0 {
				cut = i
				break scan
			}
		case '=':
			next := byte(0)
			if i+1 < len(s) {
				next = s[i+1]
			}
			if depth <= 0 && next != '=' && next != '>' {
				cut = i
				break scan
			}
		}
	}
	s = strings.TrimSpace(s[:cut])
	s = strings.TrimSuffix(strings.TrimSuffix(s, ":"), ";")
	if strings.HasSuffix(s, "(") {
		s += "…)" // parameters continue on the next lines
	}
	return oneLine(s)
}

func oneLine(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 140 {
		s = s[:140] + "…"
	}
	return s
}

// ---------- import resolution ----------

type resolver struct {
	exists    map[string]bool
	goModules []goModule
	jvm       jvmIndex // set once every file is parsed
	js        *jsProject
	pyRoots   []string                        // folders with a pyproject.toml, setup.py or setup.cfg, and their src/
	pyExports map[string]map[string][2]string // __init__.py -> name it re-exports -> {module, name there}
	rs        *rsProject
}

// goPackageDir maps a Go import path to the directory it lives in, if a
// module in the tree provides it.
func (r resolver) goPackageDir(importPath string) (string, bool) {
	for _, m := range r.goModules {
		if importPath == m.path || strings.HasPrefix(importPath, m.path+"/") {
			dir := path.Join(m.dir, strings.TrimPrefix(importPath, m.path))
			if dir == "" {
				dir = "."
			}
			return dir, true
		}
	}
	return "", false
}

func (r resolver) resolve(lang, from, spec string) []string {
	dir := path.Dir(from)
	switch lang {
	case "js":
		if strings.HasPrefix(spec, "#") {
			return r.subpathImport(from, spec)
		}
		if !strings.HasPrefix(spec, ".") {
			return r.resolveBare(from, spec)
		}
		if f, ok := r.probeJS(path.Join(dir, spec)); ok {
			return []string{f}
		}
	case "py":
		return r.resolvePython(from, spec)
	case "rs":
		return r.resolveRust(from, spec)
	}
	return nil
}
