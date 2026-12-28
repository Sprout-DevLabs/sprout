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
// ponytail: names are matched as words, so a local that shares a top-level
// function's name counts as a use, and a name only inside a Kotlin string
// template or written out in full (com.acme.Foo) isn't seen.

// jvmFacts is what one Java or Kotlin file declares and refers to.
type jvmFacts struct {
	pkg      string
	declares []string        // top-level names
	imports  []string        // as written, a trailing .* included
	uses     map[string]bool // every identifier in its code
}

var (
	jvmPackage = regexp.MustCompile(`(?m)(?:^|;)\s*package\s+([\w.]+)`)
	jvmImport  = regexp.MustCompile(`(?m)(?:^|;)[ \t]*import\s+(?:static\s+)?(\w+(?:\.\w+)*(?:\.\*)?)`)
	jvmWord    = regexp.MustCompile(`[A-Za-z_]\w*`)
	jvmType    = regexp.MustCompile(`\b(?:class|interface|enum|record|object|typealias)\s+([A-Za-z_]\w*)`)
	ktMember   = regexp.MustCompile(`\b(?:fun|val|var)\s+(?:<[^>]*>\s*)?(?:[\w<>?, *]+\.)*([A-Za-z_]\w*)`)
)

func parseJVM(lang, name string, src []byte) *jvmFacts {
	code := stripJVM(src)
	f := &jvmFacts{uses: map[string]bool{}}
	if m := jvmPackage.FindStringSubmatch(code); m != nil {
		f.pkg = m[1]
	}
	for _, m := range jvmImport.FindAllStringSubmatch(code, -1) {
		f.imports = append(f.imports, m[1])
	}
	body := jvmImport.ReplaceAllString(jvmPackage.ReplaceAllString(code, ""), "")
	for _, w := range jvmWord.FindAllString(body, -1) {
		f.uses[w] = true
	}
	top := jvmTopLevel(body)
	for _, m := range jvmType.FindAllStringSubmatch(top, -1) {
		f.declares = append(f.declares, m[1])
	}
	if lang == "kt" {
		members := ktMember.FindAllStringSubmatch(top, -1)
		for _, m := range members {
			f.declares = append(f.declares, m[1])
		}
		// Java calls Util.kt's functions as UtilKt.f().
		if stem := strings.TrimSuffix(name, path.Ext(name)); len(members) > 0 && stem != "" {
			f.declares = append(f.declares, strings.ToUpper(stem[:1])+stem[1:]+"Kt")
		}
	}
	return f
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
		if files := x[p[:i]][p[i+1:]]; files != nil {
			return files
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
	var names []string
	for _, name := range tf.declares {
		if ff.uses[name] && !slices.Contains(names, name) {
			names = append(names, name)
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
