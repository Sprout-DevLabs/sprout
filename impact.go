package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"hash/fnv"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
)

// sprout impact: what a change could affect, and which tests cover it.
// The change is the files named, or what git says changed: uncommitted
// work (the default), the staged files, a revision range, or one commit.

type impactResult struct {
	SchemaVersion int                 `json:"schemaVersion"`
	Command       string              `json:"command"`
	Source        string              `json:"source"`
	Changed       []string            `json:"changed"`
	Deleted       []string            `json:"deleted,omitempty"`    // and renamed files' old paths
	Untracked     []string            `json:"notInGraph,omitempty"` // changed files that aren't source code Sprout reads
	Affected      []queryHit          `json:"affected"`
	Tests         []string            `json:"tests"`
	GoPackages    []string            `json:"goTestPackages,omitempty"`
	GoRun         map[string][]string `json:"goTestRun,omitempty"` // package -> the only tests that reach the change

	goWhole      map[string]string // package not narrowed -> why
	Symbol       string            `json:"symbol,omitempty"`
	Together     []togetherHit     `json:"changedTogether,omitempty"` // files that usually change with these, and didn't
	BlindSpots   []string          `json:"blindSpots,omitempty"`      // files the graph couldn't fully read, so Affected and Tests may miss some
	TestCommands []testCmd         `json:"testCommands,omitempty"`    // Python, JS/TS and Rust tests, by project

	gone []string // the deleted files in the graph
	base string   // with nothing uncommitted: the branch to suggest --diff against
}

// testCmd runs some of a change's tests: argv, run from Dir (relative to
// the root, "." for the root itself).
type testCmd struct {
	Dir    string   `json:"dir"`
	Argv   []string `json:"argv"`
	runner int      // Argv[:runner] is the runner, the rest test files
	flag   string   // if set, each test is two arguments, flag then name: cargo's --test parse_test
	files  []string // with flag: the file of each test, relative to Dir
	whole  bool     // with flag: the runner alone runs them all
}

// tests are the files c runs, relative to c.Dir.
func (c testCmd) tests() []string {
	if c.flag != "" {
		return c.files
	}
	return c.Argv[c.runner:]
}

// runImpact runs impact. root is the project root; "" finds it from the
// first file, or the current directory.
func runImpact(args []string, root string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("sprout impact", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {}
	staged := fs.Bool("staged", false, "the staged changes")
	diff := fs.String("diff", "", "the changes in a revision range, e.g. main...HEAD")
	commit := fs.String("commit", "", "the changes in one commit, e.g. HEAD")
	depth := fs.Int("depth", -1, "how many hops of dependents to follow (-1 for all)")
	all := fs.Bool("all", false, "list every affected file, not just direct dependents")
	symbol := fs.String("symbol", "", "only what uses this function, type or variable of the file")
	asJSON := fs.Bool("json", false, "print JSON")
	files, err := parseFiles(fs, args)
	if err == flag.ErrHelp {
		fmt.Fprint(stdout, "Usage: sprout impact [FILE...] [--staged | --diff REV | --commit REV] [--symbol NAME] [--depth N] [--all] [--json]\n\nWith no files, the uncommitted changes, untracked files included.\n--symbol narrows one file's impact to what uses NAME.\n")
		return 0
	}
	if err != nil {
		fmt.Fprintln(stderr, "Run 'sprout impact --help' for usage.")
		return 2
	}
	if count(*staged, *diff != "", *commit != "", len(files) > 0) > 1 {
		fmt.Fprintln(stderr, "sprout: impact takes files, --staged, --diff or --commit, one at a time")
		return 2
	}

	if root == "" {
		if root, err = impactRoot(files); err != nil {
			fmt.Fprintln(stderr, "sprout:", err)
			return 1
		}
	}

	// The changed paths, relative to root.
	res := impactResult{SchemaVersion: 1, Command: "impact", Source: "files"}
	var changed, deleted []string
	var gone map[string][]byte
	if len(files) > 0 {
		changed, err = namedChanges(root, files)
	} else {
		res.Source, changed, deleted, err = gitChanges(root, *staged, *diff, *commit)
		if err == nil {
			gone, deleted = goneFiles(root, *staged, *diff, *commit, deleted)
		}
	}
	if err != nil {
		if len(files) == 0 && strings.Contains(err.Error(), "not inside a git repository") {
			err = fmt.Errorf("%w; name the changed files instead: sprout impact src/a.ts", err)
		}
		fmt.Fprintln(stderr, "sprout:", err)
		return 1
	}
	var g *Graph
	if len(gone) > 0 {
		g, err = graphWithGone(root, gone)
	} else {
		g, err = projectGraph(root, false)
	}
	if err != nil {
		fmt.Fprintln(stderr, "sprout:", err)
		return 1
	}
	if len(files) == 0 && len(changed)+len(deleted) == 0 {
		if repo, err := openRepo(root); err == nil {
			res.base = repo.defaultBranch()
		}
	}
	if err := checkSymbol(root, g, changed, *symbol); err != nil {
		fmt.Fprintln(stderr, "sprout:", err)
		return 2
	}
	res.Symbol = *symbol
	traceImpact(g, &res, root, changed, deleted, *depth)
	res.BlindSpots = g.BlindSpots()
	if *symbol == "" { // history is by file: it says nothing about one function
		res.Together = changedTogether(root, append(changed, deleted...))
	}

	if *asJSON {
		explain(g, res.Affected, true)
		data, _ := json.Marshal(res)
		fmt.Fprintf(stdout, "%s\n", data)
		return 0
	}
	printImpact(stdout, g, res, *all)
	return 0
}

// checkSymbol checks that a --symbol is declared in the one file named.
func checkSymbol(root string, g *Graph, changed []string, symbol string) error {
	switch {
	case symbol == "":
		return nil
	case len(changed) != 1 || langOf(changed[0]) == "":
		return fmt.Errorf("--symbol needs one source file, e.g. sprout impact store.go --symbol Save")
	case strings.HasSuffix(changed[0], ".go") && symbolKeys(packageDecls(root, path.Dir(changed[0]), g), changed[0], symbol) == nil,
		!strings.HasSuffix(changed[0], ".go") && !declaresWord(root, changed[0], symbol):
		return fmt.Errorf("%s doesn't declare %s", changed[0], symbol)
	}
	return nil
}

// count is how many of on are true.
func count(on ...bool) int {
	n := 0
	for _, b := range on {
		if b {
			n++
		}
	}
	return n
}

// impactRoot is the project the change belongs to: around the first file
// named, else around the current folder.
func impactRoot(files []string) (string, error) {
	start, err := os.Getwd()
	if err == nil && len(files) > 0 {
		start, err = filepath.Abs(files[0])
	}
	if err != nil {
		return "", err
	}
	return projectRoot(start), nil
}

// parseFiles parses fs from args, with flags before, between or after any
// number of files.
func parseFiles(fs *flag.FlagSet, args []string) ([]string, error) {
	var files []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		if fs.NArg() == 0 {
			return files, nil
		}
		files = append(files, fs.Arg(0))
		args = fs.Args()[1:]
	}
}

// namedChanges is files as paths relative to root; each must exist.
func namedChanges(root string, files []string) ([]string, error) {
	var changed []string
	for _, f := range files {
		if url, ok := remoteURL(f); ok {
			return nil, fmt.Errorf("impact works on a local checkout; clone it first (git clone %s), then run sprout impact inside", url)
		}
		abs, err := filepath.Abs(f)
		if err == nil {
			_, err = os.Stat(abs)
		}
		if err != nil {
			return nil, fmt.Errorf("%s: no such file", f)
		}
		rel, _ := filepath.Rel(root, abs)
		changed = append(changed, filepath.ToSlash(rel))
	}
	sort.Strings(changed)
	return changed, nil
}

// gitChanges is what changed according to git: the staged changes, a
// revision range, one commit, or by default everything uncommitted.
func gitChanges(root string, staged bool, diff, commit string) (source string, changed, deleted []string, err error) {
	repo, err := openRepo(root)
	if err != nil {
		return "", nil, nil, err
	}
	var codes map[string]string
	switch {
	case staged:
		source = "staged changes"
		codes, err = repo.staged()
	case diff != "":
		source = "diff " + diff
		codes, err = repo.changedIn(diff)
	case commit != "":
		source = "commit " + commit
		var rev string
		if rev, err = commitDiff(repo, commit); err == nil {
			codes, err = repo.changedIn(rev)
		}
	default:
		source = "uncommitted changes"
		codes, err = repo.status()
	}
	if err != nil {
		return "", nil, nil, err
	}
	for rel, code := range codes {
		if code == "D" {
			deleted = append(deleted, rel)
		} else {
			changed = append(changed, rel)
		}
	}
	sort.Strings(changed)
	sort.Strings(deleted)
	return source, changed, deleted, nil
}

// goneFiles are the source files a change deleted or renamed, with what git
// says they held, and deleted with renames' old paths added. A path that's
// back on disk isn't gone.
func goneFiles(root string, staged bool, diff, commit string, deleted []string) (map[string][]byte, []string) {
	repo, err := openRepo(root)
	if err != nil {
		return nil, deleted
	}
	args := []string{"HEAD"}
	switch {
	case staged:
		args = []string{"--cached"}
	case diff != "":
		args = []string{"--end-of-options", diff}
	case commit != "":
		rev, err := commitDiff(repo, commit)
		if err != nil {
			return nil, deleted
		}
		args = []string{"--end-of-options", rev}
	}
	removed, err := repo.gone(args...)
	if err != nil {
		return nil, deleted // no commit yet, so nothing to have deleted
	}
	all, gone := map[string]bool{}, map[string][]byte{}
	for _, rel := range deleted {
		all[rel] = true
	}
	for rel, src := range removed {
		if _, err := os.Lstat(filepath.Join(root, filepath.FromSlash(rel))); err == nil {
			continue
		}
		all[rel] = true
		if langOf(rel) != "" {
			gone[rel] = src
		}
	}
	return gone, sortedKeys(all)
}

// commitDiff is what to diff for one commit's changes: against its parents,
// or for a first commit, against nothing. A shallow clone that lacks the
// parent is an error, not "nothing changed": CI checkouts are shallow.
func commitDiff(repo *gitRepo, commit string) (string, error) {
	if strings.HasPrefix(commit, "-") {
		return "", fmt.Errorf("invalid revision %q", commit)
	}
	if _, err := repo.run("rev-parse", "--verify", "--quiet", commit+"^{commit}"); err != nil {
		return "", fmt.Errorf("no commit %q in this repository", commit)
	}
	if _, err := repo.run("rev-parse", "--verify", "--quiet", commit+"^"); err == nil {
		return commit + "^!", nil
	}
	if out, _ := repo.run("rev-parse", "--is-shallow-repository"); strings.TrimSpace(out) == "true" {
		return "", fmt.Errorf("the commit before %s isn't in this shallow clone; fetch it (git fetch --deepen=1), or check out with fetch-depth: 2", commit)
	}
	// ponytail: git's empty tree in SHA-1; a SHA-256 repository's first commit would need its own.
	return "4b825dc642cb6eb9a060e54bf8d69288fbee4904.." + commit, nil
}

// traceImpact fills res from the changed files: what's in the graph, what
// depends on it, and the tests that reach it, with commands to run them.
func traceImpact(g *Graph, res *impactResult, root string, changed, deleted []string, depth int) {
	var ids []FileID
	res.Changed, res.Deleted = []string{}, deleted
	for _, rel := range changed {
		if id, ok := g.ID(rel); ok {
			ids = append(ids, id)
			res.Changed = append(res.Changed, rel)
		} else {
			res.Untracked = append(res.Untracked, rel)
		}
	}
	for _, rel := range deleted {
		if id, ok := g.ID(rel); ok && g.Files[id].Gone {
			ids = append(ids, id)
			res.gone = append(res.gone, rel)
		}
	}
	if res.Symbol != "" && strings.HasSuffix(res.Changed[0], ".go") {
		res.Affected = symbolImpact(root, g, ids[0], res.Symbol, depth)
	} else if res.Symbol != "" {
		res.Affected = mentionImpact(root, g, ids[0], res.Symbol, depth)
	} else {
		res.Affected = follow(g, ids, true, depth, false)
	}

	// Tests: the changed tests themselves, and every test that reaches a change.
	tests := map[string]bool{}
	for _, id := range ids {
		if runnableTest(g.Files[id]) && !g.Files[id].Gone {
			tests[g.Files[id].Rel] = true
		}
	}
	for _, h := range res.Affected {
		if h.Test && runnableTest(g.Files[h.id]) {
			tests[h.Path] = true
		}
	}
	for rel := range inlineRustTests(root, g, ids, res.Affected) {
		tests[rel] = true
	}
	res.Tests = sortedKeys(tests)
	res.GoPackages = goTestPackages(res.Tests)
	full := res.Affected
	if depth >= 0 {
		full = nil // cut short: importers can't be told safe to narrow
	}
	if slices.ContainsFunc(res.gone, func(rel string) bool { return strings.HasSuffix(rel, ".go") }) {
		// What a deleted file declared isn't there to follow: test whole packages.
		res.TestCommands = testCommands(root, res.Tests)
		return
	}
	res.GoRun, res.goWhole = goTestRun(root, g, res.Changed, res.Symbol, full)
	res.TestCommands = testCommands(root, res.Tests)
}

// runnableTest reports whether a test file is one you run, rather than a
// helper living among the tests: in Python, conftest.py and tests/utils/
// are followed, so tests reached through them are found, but only files
// named test_*.py or *_test.py are tests to run.
func runnableTest(f GraphFile) bool {
	if !f.Test {
		return false
	}
	if base := path.Base(f.Rel); strings.HasSuffix(base, ".py") {
		return strings.HasPrefix(base, "test_") || strings.HasSuffix(base, "_test.py")
	}
	return true
}

// rustTest is a test attribute in a Rust file: #[test], #[tokio::test].
var rustTest = regexp.MustCompile(`#\[(?:\w+::)*test\b`)

// inlineRustTests are the Rust files, changed or affected, with tests among
// their own code, which the graph has no edge for.
func inlineRustTests(root string, g *Graph, changed []FileID, affected []queryHit) map[string]bool {
	ids := slices.Clone(changed)
	for _, h := range affected {
		ids = append(ids, h.id)
	}
	found := map[string]bool{}
	for _, id := range ids {
		f := g.Files[id]
		if f.Test || f.Gone || langOf(f.Rel) != "rs" {
			continue
		}
		file := filepath.Join(root, filepath.FromSlash(f.Rel))
		if info, err := os.Lstat(file); err != nil || !info.Mode().IsRegular() || info.Size() > maxSourceSize {
			continue
		}
		if src, err := os.ReadFile(file); err == nil && rustTest.Match(stripRustComments(src)) {
			found[f.Rel] = true
		}
	}
	return found
}

var pyProjectFiles = []string{"pyproject.toml", "setup.cfg", "tox.ini", "pytest.ini", "setup.py"}

// testCommands groups Python and JS/TS tests by the project they belong to,
// the nearest folder with a Python project file or package.json, and builds
// that project's test command when its runner is recognisable: pytest,
// vitest, jest or node --test. Tests with no recognisable runner aren't given one. Rust
// integration tests, the files right in a crate's tests/ folder, each get a
// --test target in their crate's cargo test.
func testCommands(root string, tests []string) []testCmd {
	runners := map[string][]string{} // "lang dir" -> runner, read once
	var cmds []testCmd
	index := map[string]int{} // "dir runner" -> its command in cmds
	for _, t := range tests {
		lang := langOf(path.Base(t))
		if lang == "rs" {
			cmds = cargoTest(root, t, cmds, index)
			continue
		}
		if lang != "py" && lang != "js" {
			continue
		}
		names := pyProjectFiles
		if lang == "js" {
			names = []string{"package.json"}
		}
		dir := nearestWith(root, path.Dir(t), names)
		key := lang + " " + dir
		runner, ok := runners[key]
		if !ok {
			runner = testRunner(root, dir, lang)
			runners[key] = runner
		}
		if runner == nil {
			continue
		}
		k := dir + " " + strings.Join(runner, " ")
		if _, ok := index[k]; !ok {
			index[k] = len(cmds)
			cmds = append(cmds, testCmd{Dir: dir, Argv: append([]string{}, runner...), runner: len(runner)})
		}
		rel := t
		if dir != "." {
			rel = strings.TrimPrefix(t, dir+"/")
		}
		cmds[index[k]].Argv = append(cmds[index[k]].Argv, rel)
	}
	return cmds
}

// cargoTest adds t to its crate's cargo test command when t is an
// integration test target: a .rs file directly in tests/ next to a
// Cargo.toml, or a [[test]] the manifest declares. With autotests = false
// only declared targets count. Helpers in tests/ subfolders, modules of a
// declared target aren't targets of their own, so they're left out. Tests
// inline in a crate's code need the crate's whole cargo test: which of
// --lib and --bins has them isn't known without reading its targets.
func cargoTest(root, t string, cmds []testCmd, index map[string]int) []testCmd {
	if !isTestRel(t) {
		crate := nearestWith(root, path.Dir(t), []string{"Cargo.toml"})
		if crate == "" {
			return cmds
		}
		c, cmds := cargoCmd(cmds, index, crate)
		c.Argv, c.whole = c.Argv[:c.runner], true
		c.files = append(c.files, strings.TrimPrefix(t, crate+"/"))
		return cmds
	}
	testsDir := path.Dir(t)
	if path.Base(testsDir) != "tests" {
		return cmds
	}
	crate := path.Dir(testsDir)
	if nearestWith(root, crate, []string{"Cargo.toml"}) != crate {
		return cmds
	}
	manifest, _ := os.ReadFile(filepath.Join(root, filepath.FromSlash(crate), "Cargo.toml"))
	declared, auto := cargoTestTargets(string(manifest))
	file := path.Join("tests", path.Base(t)) // relative to the crate
	name, ok := declared[file]
	if !ok {
		if !auto {
			return cmds
		}
		name = strings.TrimSuffix(path.Base(t), ".rs")
	}
	c, cmds := cargoCmd(cmds, index, crate)
	if !c.whole {
		c.Argv = append(c.Argv, "--test", name)
	}
	c.files = append(c.files, file)
	return cmds
}

// cargoCmd is crate's cargo test command in cmds, added if it isn't there.
func cargoCmd(cmds []testCmd, index map[string]int, crate string) (*testCmd, []testCmd) {
	k := crate + " cargo test"
	if _, ok := index[k]; !ok {
		index[k] = len(cmds)
		cmds = append(cmds, testCmd{Dir: crate, Argv: []string{"cargo", "test"}, runner: 2, flag: "--test"})
	}
	return &cmds[index[k]], cmds
}

// cargoTestTargets reads a Cargo.toml's [[test]] tables, as path -> name
// (path defaults to tests/<name>.rs), and whether cargo also finds tests/*.rs
// on its own (autotests isn't false). A line scan, not a TOML parser: it
// reads the plain key = "value" lines manifests use for these.
func cargoTestTargets(manifest string) (declared map[string]string, auto bool) {
	declared = map[string]string{}
	auto = true
	section, name, file := "", "", ""
	flush := func() {
		if section == "[[test]]" && name != "" {
			if file == "" {
				file = "tests/" + name + ".rs"
			}
			declared[path.Clean(strings.TrimPrefix(file, "./"))] = name
		}
		name, file = "", ""
	}
	for _, line := range strings.Split(manifest, "\n") {
		line = strings.TrimSpace(line)
		if i := strings.Index(line, "#"); i >= 0 {
			line = strings.TrimSpace(line[:i])
		}
		if strings.HasPrefix(line, "[") {
			flush()
			section = line
			continue
		}
		key, val, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key, val = strings.TrimSpace(key), strings.Trim(strings.TrimSpace(val), `"'`)
		switch {
		case section == "[package]" && key == "autotests":
			auto = val != "false"
		case section == "[[test]]" && key == "name":
			name = val
		case section == "[[test]]" && key == "path":
			file = val
		}
	}
	flush()
	return declared, auto
}

// nearestWith is the closest folder from dir up to the root holding one of
// names, or "" if none does.
func nearestWith(root, dir string, names []string) string {
	for {
		for _, n := range names {
			if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(dir), n)); err == nil {
				return dir
			}
		}
		if dir == "." || dir == "/" || dir == "" {
			return ""
		}
		dir = path.Dir(dir)
	}
}

// testRunner is the test command of the project in dir, or nil: pytest when
// its project files or a conftest.py mention it, vitest or jest when
// package.json depends on them (or ava, or mocha), or the runner built into
// node, tsx or bun when its scripts use it.
func testRunner(root, dir, lang string) []string {
	if dir == "" {
		return nil
	}
	read := func(name string) string {
		data, _ := os.ReadFile(filepath.Join(root, filepath.FromSlash(dir), name))
		return string(data)
	}
	if lang == "py" {
		for _, n := range append([]string{"conftest.py"}, pyProjectFiles...) {
			if text := read(n); n == "conftest.py" && text != "" || strings.Contains(text, "pytest") {
				return []string{"python", "-m", "pytest"}
			}
		}
		return nil
	}
	var pkg struct {
		Dependencies, DevDependencies map[string]any
		Scripts                       map[string]string
	}
	if json.Unmarshal([]byte(read("package.json")), &pkg) != nil {
		return nil
	}
	has := func(name string) bool { return pkg.Dependencies[name] != nil || pkg.DevDependencies[name] != nil }
	switch {
	case has("vitest"):
		return []string{"npx", "vitest", "run"}
	case has("jest"):
		return []string{"npx", "jest"}
	case has("ava"):
		return []string{"npx", "ava"}
	case has("mocha"):
		return []string{"npx", "mocha"}
	}
	return builtinRunner(pkg.Scripts)
}

// builtinRunner is the test runner that comes with node, tsx or bun, which
// only package.json's scripts name: "node --test", with options before
// --test or not. Only the runner is taken from a script, not its options.
func builtinRunner(scripts map[string]string) []string {
	names := make([]string, 0, len(scripts))
	for name := range scripts {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		for _, cmd := range strings.FieldsFunc(scripts[name], func(r rune) bool { return strings.ContainsRune("&|;", r) }) {
			words := strings.Fields(cmd)
			i := slices.IndexFunc(words, func(w string) bool { return w == "node" || w == "tsx" || w == "bun" })
			if i < 0 {
				continue
			}
			runtime, args := words[i], words[i+1:]
			switch {
			case runtime == "bun" && len(args) > 0 && args[0] == "test":
				return []string{"bun", "test"}
			case runtime == "bun" || !slices.Contains(args, "--test"):
				continue
			case runtime == "tsx" || slices.ContainsFunc(args, func(a string) bool { return strings.Contains(a, "tsx") }):
				return []string{"npx", "tsx", "--test"}
			default:
				return []string{"node", "--test"}
			}
		}
	}
	return nil
}

// graphWithGone is projectGraph with deleted files in the graph. It isn't
// kept: the next question is about other files.
func graphWithGone(root string, gone map[string][]byte) (*Graph, error) {
	tree, err := BuildTree(root, Options{MaxDepth: -1, ShowHidden: true, Stat: true})
	if err != nil {
		return nil, err
	}
	return buildGraphWith(root, tree, true, false, gone), nil
}

// projectGraph builds the dependency graph of root, tests included; with
// symbols, each file keeps its declarations' signatures. The last graph of
// each kind is kept, and reused while no file under root was added,
// removed, resized or modified (one with symbols serves either kind): the MCP server answers call after call on
// one project, and walking the tree costs far less than parsing it. Not
// safe for concurrent use; the server answers one call at a time.
func projectGraph(root string, symbols bool) (*Graph, error) {
	tree, err := BuildTree(root, Options{MaxDepth: -1, ShowHidden: true, Stat: true})
	if err != nil {
		return nil, err
	}
	fp := fingerprint(root, tree.Root)
	for _, kind := range []bool{true, symbols} { // the graph with symbols has every edge too
		if c := graphCache[kind]; c.g != nil && c.fp == fp {
			return c.g, nil
		}
	}
	g := buildGraph(root, tree, true, symbols)
	graphCache[symbols] = cachedGraph{fp, g}
	return g, nil
}

type cachedGraph struct {
	fp uint64
	g  *Graph
}

var graphCache = map[bool]cachedGraph{} // by symbols

// fingerprint hashes root and every path below it with its size and
// modification time.
func fingerprint(root string, n *Node) uint64 {
	h := fnv.New64a()
	fmt.Fprintln(h, root)
	var walk func(*Node)
	walk = func(n *Node) {
		fmt.Fprintln(h, n.Rel, n.Size, n.ModTime.UnixNano())
		for _, c := range n.Children {
			walk(c)
		}
	}
	walk(n)
	return h.Sum64()
}

func goTestPackages(tests []string) []string {
	pkgs := map[string]bool{}
	for _, t := range tests {
		if strings.HasSuffix(t, "_test.go") {
			pkgs[goPkg(path.Dir(t))] = true
		}
	}
	return sortedKeys(pkgs)
}

func sortedPaths(m map[string][]byte) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func printImpact(w io.Writer, g *Graph, res impactResult, all bool) {
	n := len(res.Changed) + len(res.gone)
	if n == 0 {
		switch {
		case len(res.Untracked)+len(res.Deleted) > 0:
			fmt.Fprintf(w, "No source files Sprout reads changed (%s): nothing to trace\n", res.Source)
			printTogether(w, res.Together)
		default:
			fmt.Fprintf(w, "Nothing changed (%s)\n", res.Source)
		}
		if res.Source == "uncommitted changes" && res.base != "" {
			fmt.Fprintf(w, "For this branch's changes: sprout impact --diff %s...HEAD. For the last commit: --commit HEAD\n", res.base)
		} else if res.Source == "uncommitted changes" {
			fmt.Fprintln(w, "For the last commit: sprout impact --commit HEAD")
		}
		return
	}
	var code []queryHit
	direct := 0
	for _, h := range res.Affected {
		if h.Test {
			continue
		}
		code = append(code, h)
		if h.Depth == 1 {
			direct++
		}
	}
	if res.Symbol != "" {
		fmt.Fprintf(w, "Impact of %s\n\n", printable(res.Symbol))
	} else if res.Source == "files" {
		fmt.Fprintf(w, "Impact of %s\n\n", plural(n, "file"))
	} else {
		fmt.Fprintf(w, "Impact of %s (%s)\n\n", plural(n, "changed file"), res.Source)
	}
	for _, c := range res.Changed {
		fmt.Fprintf(w, "  %s\n", printable(c))
	}
	for _, c := range res.gone {
		fmt.Fprintf(w, "  %s (deleted or renamed)\n", printable(c))
	}
	printAffected(w, g, code, direct, all)
	printImpactTests(w, res, all)
	printTogether(w, res.Together)
	printBlindSpots(w, res.BlindSpots)
	if len(res.Untracked) > 0 {
		fmt.Fprintf(w, "\nNot traced (not source code Sprout reads): %s\n", printable(strings.Join(capList(res.Untracked, 6), ", ")))
	}
	var deleted []string
	for _, d := range res.Deleted {
		if !slices.Contains(res.gone, d) {
			deleted = append(deleted, d)
		}
	}
	if len(deleted) > 0 {
		fmt.Fprintf(w, "Deleted, not traced: %s\n", printable(strings.Join(capList(deleted, 6), ", ")))
	}
}

// printAffected lists the code a change reaches: the direct dependents with
// why, the rest counted unless all.
func printAffected(w io.Writer, g *Graph, code []queryHit, direct int, all bool) {
	fmt.Fprintf(w, "\nAffected: %s", plural(len(code), "file"))
	if len(code) > 0 {
		fmt.Fprintf(w, ", %d directly", direct)
	}
	fmt.Fprintln(w)
	shown := code
	if !all {
		shown = code[:direct]
	}
	explain(g, shown, true)
	width := 0
	for _, h := range shown {
		width = max(width, len(h.Path))
	}
	width = min(width, 60)
	for _, h := range shown {
		why := h.Reason
		if h.Via != "" {
			why = strings.TrimSuffix("via "+h.Via+" · "+why, " · ")
		}
		fmt.Fprintf(w, "  %-*s  %s\n", width, printable(h.Path), printable(why))
	}
	if rest := len(code) - len(shown); rest > 0 {
		fmt.Fprintf(w, "  … and %s through them (--all lists them)\n", plural(rest, "more file"))
	}
}

// commandLine is c ready to paste, with at most 12 files unless all; any
// note about the rest goes on its own line, so the command stays valid.
// The folder to run it from goes on a line before it: "cd dir &&" isn't
// valid in Windows PowerShell 5.1. ok is false when a path isn't shellSafe;
// the tests are then listed by name, and --json still has the argv.
func commandLine(c testCmd, all bool) (lines []string, ok bool) {
	per := 1 // arguments per test
	if c.flag != "" {
		per = 2
	}
	if !shellSafe(c.Dir) {
		return nil, false
	}
	for i, a := range c.Argv[c.runner:] {
		// c.flag is Sprout's own; everything else came from a path.
		if !(per == 2 && i%2 == 0 && a == c.flag) && !shellSafe(a) {
			return nil, false
		}
	}
	runner, files := c.Argv[:c.runner], c.Argv[c.runner:]
	total := len(files) / per
	if total > 12 && !all {
		files = files[:12*per]
	}
	indent := ""
	if c.Dir != "." {
		lines = append(lines, "in "+c.Dir+"/:")
		indent = "  "
	}
	lines = append(lines, indent+strings.Join(append(append([]string{}, runner...), files...), " "))
	if len(files)/per < total {
		lines = append(lines, fmt.Sprintf("%s(runs %d of %d; --all prints the full command)", indent, len(files)/per, total))
	}
	return lines, true
}

// printCommand writes lines from commandLine, indented under Tests.
func printCommand(w io.Writer, lines []string) {
	for _, l := range lines {
		fmt.Fprintf(w, "  %s\n", l)
	}
}

// printGoTests writes the go test commands: one with -run for each package
// narrowed to some of its tests, one for the packages to test whole. It
// reports whether it wrote any; it doesn't when a path isn't shellSafe.
func printGoTests(w io.Writer, res impactResult, all bool) bool {
	lines, ok := commandLine(testCmd{Dir: ".", Argv: append([]string{"go", "test"}, res.GoPackages...), runner: 2}, all)
	if !ok || len(res.GoPackages) == 0 {
		return false
	}
	var whole []string
	for _, p := range res.GoPackages {
		if tests := res.GoRun[p]; tests != nil {
			// Double quotes keep the | from piping in bash, PowerShell and cmd alike.
			fmt.Fprintf(w, "  go test %s -run \"^(%s)$\"\n", p, strings.Join(tests, "|"))
		} else {
			whole = append(whole, p)
		}
	}
	if len(whole) < len(res.GoPackages) {
		lines, _ = commandLine(testCmd{Dir: ".", Argv: append([]string{"go", "test"}, whole...), runner: 2}, all)
	}
	if len(whole) > 0 {
		printCommand(w, lines)
	}
	// Say why a package isn't narrowed, so the command isn't taken for a guess.
	for _, p := range whole {
		if why, ok := res.goWhole[p]; ok {
			fmt.Fprintf(w, "  (%s: %s, so it runs whole)\n", p, why)
		}
	}
	return true
}

// printImpactTests lists the tests that reach a change: a go test command
// for Go packages, pytest, vitest or jest commands where the project uses
// them, and the other test files by name.
func printImpactTests(w io.Writer, res impactResult, all bool) {
	fmt.Fprintf(w, "\nTests: %s", plural(len(res.Tests), "file"))
	if len(res.GoPackages) > 0 {
		fmt.Fprintf(w, ", %s", plural(len(res.GoPackages), "Go package"))
	}
	fmt.Fprintln(w)
	covered := map[string]bool{}
	if printGoTests(w, res, all) {
		for _, t := range res.Tests {
			covered[t] = strings.HasSuffix(t, "_test.go")
		}
	}
	for _, c := range res.TestCommands {
		if lines, ok := commandLine(c, all); ok {
			printCommand(w, lines)
			for _, f := range c.tests() {
				covered[path.Join(c.Dir, f)] = true
			}
		}
	}
	var other []string
	for _, t := range res.Tests {
		if !covered[t] {
			other = append(other, printable(t))
		}
	}
	if len(other) > 12 && !all {
		other = append(other[:12], fmt.Sprintf("… +%d more (--all)", len(other)-12))
	}
	for _, t := range other {
		fmt.Fprintf(w, "  %s\n", t)
	}
	if len(res.Tests) == 0 {
		fmt.Fprintln(w, "  none found: no test imports the changed files, directly or through others")
	}
}
