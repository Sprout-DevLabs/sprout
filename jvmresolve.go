package main

import (
	"path"
	"regexp"
	"slices"
	"strings"
)

// Java and Kotlin. A file sees its own package's declarations without
// importing them, so links come from the names it uses as well as from its
// imports: what's in its package, what it imports by name, and, under an
// import ending in .*, whichever of that package's names it uses.
//
// ponytail: names are matched as words, with the scoping rules that need no
// types: a name after a dot is an extension or nothing, and one the file
// declares or imports itself isn't the package's. A name only inside a Kotlin
// string template isn't seen.

// jvmFacts is what one Java or Kotlin file declares and refers to. An
// extension is declared as ".name", and a name that can mean one is used as
// ".name" too; an expect declaration is also "expect name", which its actual
// uses.
type jvmFacts struct {
	pkg      string
	declares []string        // top-level names other files can see
	imports  []string        // as written, a trailing .* included
	full     map[string]bool // dotted names in code, which may spell out a package
	uses     map[string]bool // names its code may take from its package or a .* import
}

var (
	jvmPackage = regexp.MustCompile(`(?m)(?:^|;)\s*package\s+([\w.]+)`)
	jvmImport  = regexp.MustCompile(`(?m)(?:^|;)[ \t]*import\s+(?:static\s+)?(\w+(?:\.\w+)*(?:\.\*)?)(?:[ \t]+as[ \t]+(\w+))?`)
	jvmType    = regexp.MustCompile(`\b(?:enum\s+class|class|interface|enum|record|object|typealias)\s+([A-Za-z_]\w*)`)
	// The keyword, a receiver if it's an extension, and the name. Lengths are
	// bounded, or a file of nothing but "val val val" takes minutes.
	ktMember = regexp.MustCompile(`\b(fun|val|var)\s+(?:<[^>]{0,99}>\s*)?((?:[\w<>?, *]{1,99}\.){0,8})([A-Za-z_]\w*)`)
	ktMany   = regexp.MustCompile(`\b(?:val|var|for)\s*\(([^()]*)`) // val (a, b), for (x in xs)
	ktMark   = regexp.MustCompile(`\b(?:private|expect|actual)\b`)
)

func parseJVM(lang, name string, src []byte) *jvmFacts {
	code := stripJVM(src)
	f := &jvmFacts{uses: map[string]bool{}, full: map[string]bool{}}
	body := code
	if m := jvmPackage.FindStringSubmatchIndex(code); m != nil {
		f.pkg, body = code[m[2]:m[3]], code[m[1]:]
	}
	imports := jvmImport.FindAllStringSubmatchIndex(body, -1)
	header := body
	if len(imports) > 0 {
		body = body[imports[len(imports)-1][1]:]
	}
	own := map[string]bool{}  // types, functions and imports: name is the file's, whatever follows
	vars := map[string]bool{} // variables and parameters: name( is still a function
	declared := map[int]bool{}
	for _, m := range jvmType.FindAllStringSubmatchIndex(body, -1) {
		own[body[m[2]:m[3]]], declared[m[2]] = true, true
	}
	if lang == "kt" {
		for _, m := range ktMember.FindAllStringSubmatchIndex(body, -1) {
			declared[m[6]] = true
			name := body[m[6]:m[7]]
			switch isFun := body[m[2]:m[3]] == "fun"; {
			case m[4] != m[5]: // an extension
			case !isFun:
				vars[name] = true
			case name[0] >= 'a': // fun Deflater() is a factory, beside the class
				own[name] = true
			}
		}
		for _, m := range ktMany.FindAllStringSubmatch(body, -1) {
			names, _, _ := strings.Cut(m[1], " in ")
			for _, v := range jvmWords(names) {
				vars[names[v[0]:v[1]]] = true
			}
		}
	}
	for _, m := range imports {
		spec := header[m[2]:m[3]]
		f.imports = append(f.imports, spec)
		if m[4] >= 0 {
			own[header[m[4]:m[5]]] = true
		} else if !strings.HasSuffix(spec, ".*") {
			own[spec[strings.LastIndexByte(spec, '.')+1:]] = true
		}
	}
	words := jvmWords(body)
	next := func(m [2]int) string { return strings.TrimLeft(body[m[1]:min(len(body), m[1]+40)], " \t\r\n") }
	if lang == "kt" { // name: is a parameter, name = one being passed or a variable
		for _, m := range words {
			if after := next(m); strings.HasPrefix(after, ":") && !strings.HasPrefix(after, "::") {
				vars[body[m[0]:m[1]]] = true
			}
		}
	}
	chain := "" // the dotted name so far
	for _, m := range words {
		w := body[m[0]:m[1]]
		before := strings.TrimRight(body[max(0, m[0]-40):m[0]], " \t\r\n")
		after := next(m)
		if chain != "" && len(chain) < 256 && strings.HasSuffix(before, ".") {
			chain += "." + w
		} else {
			chain = w
		}
		if !strings.HasPrefix(after, ".") && chain != w {
			f.full[chain] = true
		}
		switch {
		case declared[m[0]]:
		case strings.HasSuffix(before, ".") && !strings.HasSuffix(before, ".."), // not a range or varargs
			strings.HasSuffix(before, "::") && len(before) > 2 && isWord(before[len(before)-3]):
			f.uses["."+w] = true
		case own[w], vars[w] && !strings.HasPrefix(after, "("):
		case lang == "kt" && strings.HasPrefix(after, "=") && !strings.HasPrefix(after, "==") && !strings.HasSuffix(before, ":"): // write(sink = out)
		default:
			f.uses[w], f.uses["."+w] = true, true
		}
	}
	top := jvmTopLevel(body)
	declare := func(at int, name string) {
		before := top[max(0, at-99):at] // modifiers, on the same line
		marks := ktMark.FindAllString(before[strings.LastIndexByte(before, '\n')+1:], -1)
		if lang == "kt" && slices.Contains(marks, "private") { // to its file
			return
		}
		f.declares = append(f.declares, name)
		if slices.Contains(marks, "expect") {
			f.declares = append(f.declares, "expect "+name)
		}
		if slices.Contains(marks, "actual") {
			f.uses["expect "+name] = true
		}
	}
	for _, m := range jvmType.FindAllStringSubmatchIndex(top, -1) {
		declare(m[0], top[m[2]:m[3]])
	}
	if lang == "kt" {
		members := ktMember.FindAllStringSubmatchIndex(top, -1)
		for _, m := range members {
			dot := ""
			if m[4] != m[5] {
				dot = "."
			}
			declare(m[0], dot+top[m[6]:m[7]])
		}
		// Java calls Util.kt's functions as UtilKt.f().
		if stem := strings.TrimSuffix(name, path.Ext(name)); len(members) > 0 && stem != "" {
			f.declares = append(f.declares, strings.ToUpper(stem[:1])+stem[1:]+"Kt")
		}
	}
	return f
}

// jvmWords is where each identifier in code is.
func jvmWords(code string) [][2]int {
	var words [][2]int
	for i := 0; i < len(code); i++ {
		if !isWord(code[i]) {
			continue
		}
		from := i
		for i < len(code) && isWord(code[i]) {
			i++
		}
		if code[from] > '9' { // not a number
			words = append(words, [2]int{from, i})
		}
	}
	return words
}

func isWord(c byte) bool {
	return c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

// stripJVM blanks comments and the text of strings and characters.
func stripJVM(src []byte) string {
	out := slices.Clone(src)
	at := func(i int, s string) bool { return strings.HasPrefix(string(out[i:min(len(out), i+len(s))]), s) }
	for i := 0; i < len(out); i++ {
		switch c := out[i]; {
		case c == '/' && at(i, "//"):
			i = blankUntil(out, i, func(j int) bool { return out[j] == '\n' })
		case c == '/' && at(i, "/*"):
			i = blankUntil(out, i, func(j int) bool { return out[j] == '*' && j+1 < len(out) && out[j+1] == '/' })
			if i+1 < len(out) {
				out[i], out[i+1] = ' ', ' '
				i++
			}
		case c == '"' && at(i, `"""`):
			i = blankUntil(out, i+3, func(j int) bool { return at(j, `"""`) }) + 2
		case c == '"' || c == '\'':
			for i++; i < len(out) && out[i] != c && out[i] != '\n'; i++ {
				if out[i] == '\\' && i+1 < len(out) {
					out[i] = ' '
					i++
				}
				if out[i] != '\n' {
					out[i] = ' '
				}
			}
		}
	}
	return string(out)
}

// jvmTopLevel is code outside every brace and parenthesis: where top-level
// declarations are.
func jvmTopLevel(code string) string {
	var b strings.Builder
	depth := 0
	for i := 0; i < len(code); i++ {
		switch c := code[i]; c {
		case '{', '(':
			depth++
			b.WriteByte(' ')
		case '}', ')':
			depth = max(0, depth-1)
			b.WriteByte(' ')
		default:
			if depth == 0 {
				b.WriteByte(c)
			}
		}
	}
	return b.String()
}

// jvmIndex is every Java and Kotlin declaration in the project: package ->
// name -> the files declaring it (one per build variant).
type jvmIndex map[string]map[string][]string

// jvmPkgKey tells apart the packages of files that don't name one: each
// folder is its own.
func jvmPkgKey(pkg, rel string) string {
	if pkg == "" {
		return "/" + path.Dir(rel)
	}
	return pkg
}

// resolve is the files an import means: the longest part of it that's a
// declaration, as com.acme.Foo in com.acme.Foo.Inner or a static import of
// com.acme.Foo.bar. One ending in .* that isn't of a type's members is a
// package's: used narrows it to the names a file uses, nil gives every file.
func (x jvmIndex) resolve(spec string, used map[string]bool) []string {
	base, wild := strings.CutSuffix(spec, ".*")
	if names, ok := x[base]; wild && ok {
		var files []string
		for name, declared := range names {
			if used == nil || used[name] {
				files = append(files, declared...)
			}
		}
		slices.Sort(files)
		return slices.Compact(files)
	}
	for p := base; ; {
		i := strings.LastIndexByte(p, '.')
		if i < 0 {
			return nil
		}
		names, name := x[p[:i]], p[i+1:]
		if files := slices.Concat(names[name], names["."+name]); files != nil {
			slices.Sort(files)
			return slices.Compact(files)
		}
		p = p[:i]
	}
}

// linkJVM adds the Java and Kotlin edges, and returns the index they were
// found in.
func linkJVM(b *graphBuilder, facts []fileFacts) jvmIndex {
	x := jvmIndex{}
	for i, f := range facts {
		if f.jvm == nil {
			continue
		}
		rel := b.files[i].Rel
		k := jvmPkgKey(f.jvm.pkg, rel)
		if x[k] == nil {
			x[k] = map[string][]string{}
		}
		for _, name := range f.jvm.declares {
			if files := x[k][name]; !slices.Contains(files, rel) {
				x[k][name] = append(files, rel)
			}
		}
	}
	for i, f := range facts {
		if f.jvm == nil || b.files[i].Gone {
			continue
		}
		link := func(files []string) {
			for _, rel := range files {
				b.link(FileID(i), b.byRel[rel])
			}
		}
		same := x[jvmPkgKey(f.jvm.pkg, b.files[i].Rel)]
		for name := range f.jvm.uses {
			link(same[name])
		}
		for _, spec := range f.jvm.imports {
			link(x.resolve(spec, f.jvm.uses))
		}
		for name := range f.jvm.full {
			link(x.resolve(name, nil))
		}
	}
	return x
}

// jvmReason is why Java or Kotlin file from depends on to: the import that
// means it, or the names used.
func jvmReason(x jvmIndex, ff, tf *jvmFacts, to string) string {
	for _, spec := range ff.imports {
		if !strings.HasSuffix(spec, ".*") && slices.Contains(x.resolve(spec, ff.uses), to) {
			return "imports " + spec
		}
	}
	full := ""
	for name := range ff.full {
		if (full == "" || name < full) && slices.Contains(x.resolve(name, nil), to) {
			full = name
		}
	}
	if full != "" {
		return "uses " + full
	}
	var names []string
	for _, name := range tf.declares {
		if bare := strings.TrimPrefix(name, "."); ff.uses[name] && !slices.Contains(names, bare) {
			names = append(names, bare)
		}
	}
	return "uses " + someOf(names)
}

// isJVMTest reports a Java or Kotlin test by its name or source set, where
// those say more than a test/ folder: FooTest.kt, src/androidTest/.
func isJVMTest(rel string) bool {
	stem := strings.TrimSuffix(path.Base(rel), path.Ext(rel))
	for _, suffix := range []string{"Test", "Tests", "IT"} {
		if strings.HasSuffix(stem, suffix) && stem != suffix {
			return true
		}
	}
	for _, dir := range strings.Split(path.Dir(rel), "/") {
		if strings.HasSuffix(dir, "Test") {
			return true
		}
	}
	return false
}
