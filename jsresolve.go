package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path"
	"regexp"
	"slices"
	"sort"
	"strings"
)

// TypeScript and JavaScript resolution beyond relative paths: tsconfig or
// jsconfig "paths" and "baseUrl" (following "extends"), and packages of the
// same repository, found by their package.json "name", "exports" and "main".
// Everything is read once, before parsing, and is read-only after.

// jsImports lists the module specifiers in a JS or TS file. Comments are
// skipped and statements may span lines, so a commented-out import isn't a
// dependency and a multi-line `import {\n a,\n b\n} from './x'` is.
func jsImports(src []byte) []string {
	code := stripJSComments(src)
	var specs []string
	for _, re := range importPatterns["js"] {
		for _, m := range re.FindAllSubmatch(code, -1) {
			specs = append(specs, string(m[1]))
		}
	}
	return specs
}

var (
	jsFrom      = regexp.MustCompile(`(\b(?:import|export)\b[^'";]*?)\bfrom\s*['"]([^'"]+)['"]`)
	jsLoad      = regexp.MustCompile(`(?:\b(?:const|let|var)\s+(\{[^{}]*\}|[\w$]+)\s*=\s*(?:await\s+)?)?\b(?:require|import)\s*\(\s*['"]([^'"]+)['"]\s*\)(\.[\w$]+)?`)
	jsKeyword   = regexp.MustCompile(`\b(?:import|export)\b`)
	jsTypeOnly  = regexp.MustCompile(`^type(?:\s*[{*]|\s+[\w$])`) // not a default import called type
	jsDefault   = regexp.MustCompile(`^[\w$]+`)
	jsPlainName = regexp.MustCompile(`^[\w$]+$`)
)

// jsNamesUsed are the names a file uses from what specs import: createUser
// for import { createUser as make } from "./users", "default" for a default
// import, and X for u.X after import * as u. They're the names in the other
// file. It's nil when they can't be told, as when u is passed along whole;
// an import only run for its effects uses none, which is empty, not nil.
// code is src's JavaScript; src may use a namespace in its markup too.
func jsNamesUsed(code, src []byte, specs []string) []string {
	code = stripJSComments(code)
	for _, spec := range specs { // "./users" isn't a use of users
		src = bytes.ReplaceAll(src, []byte(spec), nil)
	}
	names := []string{}
	known := true
	list := func(braces, as string) { // { a, type B, c as d }, or { c: d } from require
		for _, item := range strings.Split(strings.Trim(braces, "{} \t\r\n"), ",") {
			item, _, _ = strings.Cut(strings.TrimPrefix(strings.TrimSpace(item), "type "), as)
			item, _, _ = strings.Cut(item, "=") // a default value
			if item = strings.TrimSpace(item); strings.HasPrefix(item, "...") {
				known = false
			} else if item != "" {
				names = append(names, item)
			}
		}
	}
	namespaces := 0
	namespace := func(name string) {
		// A name in another script, or not one at all; or more of them than
		// real files have, as each means another look through src.
		if namespaces++; namespaces > 20 || !jsPlainName.MatchString(name) {
			known = false
			return
		}
		uses := regexp.MustCompile(`(?:^|[^\w$.])` + regexp.QuoteMeta(name) + `(?:\s*\??\.\s*([A-Za-z_$][\w$]*)|[^\w$]|$)`)
		bare := 0
		for _, m := range uses.FindAllSubmatch(src, -1) {
			if m[1] == nil {
				bare++
			} else {
				names = append(names, string(m[1]))
			}
		}
		known = known && bare <= 1 // the import itself
	}
	for _, m := range jsFrom.FindAllSubmatch(code, -1) {
		if !slices.Contains(specs, string(m[2])) {
			continue
		}
		at := jsKeyword.FindAllIndex(m[1], -1) // the last: an export before it may have no semicolon
		keyword, clause := string(m[1][at[len(at)-1][0]:at[len(at)-1][1]]), strings.TrimSpace(string(m[1][at[len(at)-1][1]:]))
		if jsTypeOnly.MatchString(clause) {
			clause = strings.TrimSpace(clause[len("type"):])
		}
		if d := jsDefault.FindString(clause); d != "" {
			names = append(names, "default")
			clause = strings.TrimLeft(clause[len(d):], ", \t\r\n")
		}
		switch {
		case strings.HasPrefix(clause, "{"):
			list(clause, " as ")
		case strings.HasPrefix(clause, "*"):
			if f := strings.Fields(clause[1:]); keyword == "import" && len(f) == 2 {
				namespace(f[1])
			} else {
				known = false // export * hands on everything
			}
		}
	}
	for _, m := range jsLoad.FindAllSubmatch(code, -1) {
		if !slices.Contains(specs, string(m[2])) {
			continue
		}
		switch to := string(m[1]); {
		case m[3] != nil: // require("./x").name
			names = append(names, string(m[3][1:]))
		case strings.HasPrefix(to, "{"):
			list(to, ":")
		case to != "":
			namespace(to)
		default:
			known = false
		}
	}
	if !known {
		return nil
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// stripJSComments blanks // and /* */ comments, and the text of template
// literals, which can hold code written elsewhere, like a test's fixture,
// but never this file's own imports. Strings stay, and every newline stays in place.
// ponytail: a ${} expression is blanked too; a dynamic import() inside one is lost.
func stripJSComments(src []byte) []byte {
	out := make([]byte, len(src))
	copy(out, src)
	for i := 0; i < len(out); i++ {
		switch c := out[i]; {
		case c == '"' || c == '\'' || c == '`':
			i = skipLiteral(out, i)
		case c == '/' && i+1 < len(out) && out[i+1] == '/':
			i = blankUntil(out, i, func(j int) bool { return out[j] == '\n' })
		case c == '/' && i+1 < len(out) && out[i+1] == '*':
			i = blankUntil(out, i, func(j int) bool { return out[j] == '*' && j+1 < len(out) && out[j+1] == '/' })
			if i+1 < len(out) {
				out[i], out[i+1] = ' ', ' '
				i++
			}
		case c == '/' && regexAt(out, i):
			i = skipRegex(out, i)
		}
	}
	return out
}

// regexAt reports whether the / at i opens a regular expression rather than
// divides or closes a JSX tag, from what comes before it: an operator, an
// arrow, an opening bracket or a keyword.
func regexAt(code []byte, i int) bool {
	before := bytes.TrimRight(code[max(0, i-64):i], " \t\r\n")
	if len(before) == 0 {
		return i < 64 // the file starts with it
	}
	if bytes.IndexByte([]byte("(,=:[!&|?;{+-*%~^"), before[len(before)-1]) >= 0 {
		return true
	}
	return bytes.HasSuffix(before, []byte("=>")) || regexKeyword.Match(before)
}

var regexKeyword = regexp.MustCompile(`(?:^|[^\w$.])(?:return|typeof|case|in|of|do|else|void|await|yield)$`)

// skipRegex moves past the regular expression opening at i, and returns
// where it closes: quotes inside it open no string. If it doesn't close on
// its line it wasn't one, and i is returned.
func skipRegex(code []byte, i int) int {
	class := false // inside [...], a / is itself
	for j := i + 1; j < len(code) && code[j] != '\n'; j++ {
		switch c := code[j]; {
		case c == '\\':
			j++
		case c == '[':
			class = true
		case c == ']':
			class = false
		case c == '/' && !class:
			return j
		}
	}
	return i
}

// skipLiteral moves past the string or template literal opening at i, and
// returns where it closes. A template's text is blanked.
func skipLiteral(out []byte, i int) int {
	c := out[i]
	for i++; i < len(out) && out[i] != c; i++ {
		switch {
		case out[i] == '\\':
			i++
		case out[i] == '\n' && c != '`':
			return i // an unterminated string ends at the line
		case c == '`' && out[i] != '\n':
			out[i] = ' '
		}
	}
	return i
}

// blankUntil blanks from i up to where end holds, newlines kept, and
// returns that index.
func blankUntil(out []byte, i int, end func(int) bool) int {
	for ; i < len(out) && !end(i); i++ {
		if out[i] != '\n' {
			out[i] = ' '
		}
	}
	return i
}

// isComponent reports a file with JavaScript or TypeScript inside it.
func isComponent(name string) bool {
	switch strings.ToLower(path.Ext(name)) {
	case ".vue", ".svelte", ".astro", ".mdx":
		return true
	}
	return false
}

// componentScript is the JavaScript or TypeScript in a Vue, Svelte, Astro or
// MDX file: its <script> blocks, Astro's frontmatter, or MDX's import and
// export statements, with every other byte
// blanked so markup and HTML comments aren't read as code. A script's src is
// added as an import. Other files are returned as they are.
// ponytail: an import() in markup, like Svelte's {#await import("./x")}, is lost.
func componentScript(name string, src []byte) []byte {
	if !isComponent(name) {
		return src
	}
	ext := strings.ToLower(path.Ext(name))
	out := make([]byte, len(src))
	for i, c := range src {
		if out[i] = ' '; c == '\n' {
			out[i] = c
		}
	}
	if ext == ".mdx" {
		mdxStatements(out, src)
		return out
	}
	i := 0
	if m := astroFrontmatter.FindSubmatchIndex(src); m != nil && ext == ".astro" {
		copy(out[m[2]:m[3]], src[m[2]:m[3]])
		i = m[1]
	}
	for i < len(src) {
		m := scriptOrComment.FindIndex(src[i:])
		if m == nil {
			break
		}
		open := i + m[0]
		if src[open+1] == '!' {
			end := bytes.Index(src[open:], []byte("-->"))
			if end < 0 {
				break
			}
			i = open + end + len("-->")
			continue
		}
		body := tagEnd(src, i+m[1]-1)
		tag := src[open:body]
		if s := scriptSrc.FindSubmatch(tag); s != nil {
			out = append(out, "\nimport '"+string(s[1])+"'"...)
		}
		i = body
		if bytes.HasSuffix(tag, []byte("/>")) {
			continue
		}
		end := len(src)
		if m := scriptClose.FindIndex(src[body:]); m != nil {
			end = body + m[0]
		}
		copy(out[body:end], src[body:end])
		i = end
	}
	return out
}

// mdxStatements copies src's import and export statements to out, which is
// src blanked. In MDX they start a paragraph and run to the next blank line;
// in a fenced code block they're an example.
func mdxStatements(out, src []byte) {
	fence, code, after := "", false, true // after: a blank line or the start came before
	for at := 0; at < len(src); {
		end := len(src)
		if i := bytes.IndexByte(src[at:], '\n'); i >= 0 {
			end = at + i + 1
		}
		line := string(src[at:end])
		text := strings.TrimSpace(line)
		switch m := mdFence.FindStringSubmatch(line); {
		case fence != "":
			if m != nil && strings.HasPrefix(m[1], fence) && m[2] == "" {
				fence = ""
			}
		case m != nil && !code:
			fence = m[1]
		case text == "":
			code = false
		case code || after && mdxStatement.MatchString(line):
			code = true
			copy(out[at:end], src[at:end])
		}
		// Frontmatter's closing --- ends a block as a blank line does.
		after = text == "" || text == "---"
		at = end
	}
}

var (
	mdFence      = regexp.MustCompile("^[ \\t>]*(?:[-*+] +|\\d+[.)] +)?(`{3,}|~{3,})[ \\t]*([^\\n]*?)\\s*$")
	mdxStatement = regexp.MustCompile(`^(?:import|export)\b`)
)

var (
	astroFrontmatter = regexp.MustCompile(`(?s)\A\s*---(.*?\n)---`)
	scriptOrComment  = regexp.MustCompile(`(?i)<!--|<script[\s/>]`)
	scriptClose      = regexp.MustCompile(`(?i)</script\s*>`)
	scriptSrc        = regexp.MustCompile(`(?i)\ssrc\s*=\s*["']([^"'\s]+)["']`)
)

// tagEnd returns where the tag whose attributes start at i ends, past its >.
// A > inside quotes or an Astro {expression} doesn't end it.
func tagEnd(src []byte, i int) int {
	depth := 0
	for ; i < len(src); i++ {
		switch c := src[i]; {
		case c == '"' || c == '\'' || c == '`':
			for i++; i < len(src) && src[i] != c; i++ {
				if src[i] == '\\' && depth > 0 { // HTML attributes have no escapes
					i++
				}
			}
		case c == '{':
			depth++
		case c == '}':
			depth--
		case c == '>' && depth <= 0:
			return i + 1
		}
	}
	return len(src)
}

type jsProject struct {
	configs  map[string]*jsConfig  // directory -> the tsconfig or jsconfig there, extends applied
	packages map[string]*jsPackage // package name -> package
	pkgNames []string              // longest first, so @acme/ui-kit isn't matched as @acme/ui
	imports  map[string]any        // directory of every package.json -> its "imports" (nil if none)
}

type jsConfig struct {
	baseURL  string // directory, relative to the root; "" when unset
	hasBase  bool
	paths    []jsPath
	pathsDir string // where paths resolve from when there's no baseUrl
}

type jsPath struct {
	pattern string
	targets []string
}

type jsPackage struct {
	dir     string
	exports any
	entry   []string // main, module, source and types, as written
}

type rawTSConfig struct {
	Extends         any `json:"extends"`
	CompilerOptions struct {
		BaseURL *string             `json:"baseUrl"`
		Paths   map[string][]string `json:"paths"`
	} `json:"compilerOptions"`
}

var trailingComma = regexp.MustCompile(`,(\s*[}\]])`)

// readJSONC reads JSON that may have comments and trailing commas, as
// tsconfig files do.
func readJSONC(file string, v any) bool {
	data, err := os.ReadFile(file)
	if err != nil {
		return false
	}
	data = trailingComma.ReplaceAll(stripJSComments(data), []byte("$1"))
	return json.Unmarshal(data, v) == nil
}

// loadJSProject reads every tsconfig.json, jsconfig.json and package.json
// in the tree. fsPath maps a relative path to its filesystem path.
func loadJSProject(configs, manifests []string, fsPath func(rel string) string) *jsProject {
	p := &jsProject{configs: map[string]*jsConfig{}, packages: map[string]*jsPackage{}, imports: map[string]any{}}
	for _, rel := range manifests {
		var m struct {
			Name    string `json:"name"`
			Imports any    `json:"imports"`
			Exports any    `json:"exports"`
			Main    string `json:"main"`
			Module  string `json:"module"`
			Source  string `json:"source"`
			Types   string `json:"types"`
		}
		if !readJSONC(fsPath(rel), &m) {
			continue
		}
		p.imports[path.Dir(rel)] = m.Imports
		if m.Name == "" {
			continue
		}
		pkg := &jsPackage{dir: path.Dir(rel), exports: m.Exports}
		for _, e := range []string{m.Source, m.Module, m.Main, m.Types} {
			if e != "" {
				pkg.entry = append(pkg.entry, e)
			}
		}
		if _, dup := p.packages[m.Name]; !dup {
			p.packages[m.Name] = pkg
			p.pkgNames = append(p.pkgNames, m.Name)
		}
	}
	sort.Slice(p.pkgNames, func(i, j int) bool { return len(p.pkgNames[i]) > len(p.pkgNames[j]) })

	raw := map[string]*rawTSConfig{} // relative path -> parsed, for extends
	read := func(rel string) *rawTSConfig {
		if c, ok := raw[rel]; ok {
			return c
		}
		var c rawTSConfig
		if !readJSONC(fsPath(rel), &c) {
			raw[rel] = nil
			return nil
		}
		raw[rel] = &c
		return &c
	}
	for _, rel := range configs {
		if c := p.effective(rel, read, map[string]bool{}); c != nil {
			// A jsconfig.json only counts where there's no tsconfig.json.
			if _, taken := p.configs[path.Dir(rel)]; !taken || path.Base(rel) == "tsconfig.json" {
				p.configs[path.Dir(rel)] = c
			}
		}
	}
	return p
}

// effective applies a config's extends chain: what it sets overrides what it
// inherits, and inherited settings stay relative to the file that set them.
func (p *jsProject) effective(rel string, read func(string) *rawTSConfig, seen map[string]bool) *jsConfig {
	if seen[rel] {
		return nil
	}
	seen[rel] = true
	c := read(rel)
	if c == nil {
		return nil
	}
	out := &jsConfig{}
	var parents []string
	switch e := c.Extends.(type) {
	case string:
		parents = []string{e}
	case []any:
		for _, x := range e {
			if s, ok := x.(string); ok {
				parents = append(parents, s)
			}
		}
	}
	for _, e := range parents {
		if base := p.configFile(path.Dir(rel), e); base != "" {
			if pc := p.effective(base, read, seen); pc != nil {
				*out = *pc
			}
		}
	}
	dir := path.Dir(rel)
	if b := c.CompilerOptions.BaseURL; b != nil {
		out.baseURL, out.hasBase = path.Join(dir, *b), true
	}
	if c.CompilerOptions.Paths != nil {
		out.paths, out.pathsDir = nil, dir
		for pat, targets := range c.CompilerOptions.Paths {
			out.paths = append(out.paths, jsPath{pat, targets})
		}
		// The longest prefix before the * wins, as in TypeScript.
		sort.Slice(out.paths, func(i, j int) bool {
			a, b := strings.Index(out.paths[i].pattern+"*", "*"), strings.Index(out.paths[j].pattern+"*", "*")
			if a != b {
				return a > b
			}
			return out.paths[i].pattern < out.paths[j].pattern
		})
	}
	return out
}

// configFile finds the file an "extends" names: a path, or a file in a
// package of this repository.
func (p *jsProject) configFile(dir, ext string) string {
	withJSON := func(f string) string {
		if !strings.HasSuffix(f, ".json") {
			f += ".json"
		}
		return f
	}
	if strings.HasPrefix(ext, ".") {
		return withJSON(path.Join(dir, ext))
	}
	for _, name := range p.pkgNames {
		if ext == name {
			return path.Join(p.packages[name].dir, "tsconfig.json")
		}
		if rest, ok := strings.CutPrefix(ext, name+"/"); ok {
			return withJSON(path.Join(p.packages[name].dir, rest))
		}
	}
	return "" // a package from node_modules, which isn't part of the project
}

// configFor is the tsconfig or jsconfig nearest above dir.
func (p *jsProject) configFor(dir string) *jsConfig {
	for {
		if c, ok := p.configs[dir]; ok {
			return c
		}
		if dir == "." || dir == "/" || dir == "" {
			return nil
		}
		dir = path.Dir(dir)
	}
}

// resolveBare resolves a specifier that isn't a relative path: through the
// nearest config's paths, then a package of this repository, then baseUrl.
func (r resolver) resolveBare(from, spec string) []string {
	p := r.js
	if p == nil {
		return nil
	}
	if c := p.configFor(path.Dir(from)); c != nil {
		base := c.pathsDir
		if c.hasBase {
			base = c.baseURL
		}
		for _, m := range c.paths {
			star, ok := matchPattern(m.pattern, spec)
			if !ok {
				continue
			}
			for _, t := range m.targets {
				if f, ok := r.probeJS(path.Join(base, strings.Replace(t, "*", star, 1))); ok {
					return []string{f}
				}
			}
			break // TypeScript tries only the best-matching pattern
		}
	}
	for _, name := range p.pkgNames {
		if spec == name || strings.HasPrefix(spec, name+"/") {
			if f, ok := r.packageFile(p.packages[name], "."+strings.TrimPrefix(spec, name)); ok {
				return []string{f}
			}
			break
		}
	}
	if c := p.configFor(path.Dir(from)); c != nil && c.hasBase {
		if f, ok := r.probeJS(path.Join(c.baseURL, spec)); ok {
			return []string{f}
		}
	}
	return r.frameworkAlias(from, spec)
}

// frameworkAlias resolves the aliases SvelteKit, Nuxt and Vite projects use
// without a tsconfig in the repository saying so: SvelteKit and Nuxt
// generate one, Vite has its own config. None can be a package's name, so a
// file found this way is the one meant.
func (r resolver) frameworkAlias(from, spec string) []string {
	var dirs []string
	alias, rest, _ := strings.Cut(spec, "/")
	switch alias {
	case "$lib":
		dirs = []string{"src/lib"}
	case "@", "~":
		dirs = []string{"src", "app", "."}
	default:
		return nil
	}
	dir := path.Dir(from)
	for {
		if _, ok := r.js.imports[dir]; ok { // the nearest package.json
			for _, d := range dirs {
				if f, ok := r.probeJS(path.Join(dir, d, rest)); ok {
					return []string{f}
				}
			}
			return nil
		}
		if dir == "." || dir == "/" || dir == "" {
			return nil
		}
		dir = path.Dir(dir)
	}
}

// subpathImport resolves "#name" through the "imports" of the nearest
// package.json above from, as Node does: a "./" target is a file of that
// package, anything else a package, which may be one of this repository.
func (r resolver) subpathImport(from, spec string) []string {
	if r.js == nil {
		return nil
	}
	dir := path.Dir(from)
	for {
		if imports, ok := r.js.imports[dir]; ok {
			m, _ := imports.(map[string]any)
			for _, t := range subpathTargets(m, spec) {
				if strings.HasPrefix(t, "./") {
					if f, ok := r.probeJS(path.Join(dir, t)); ok {
						return []string{f}
					}
				} else if !strings.HasPrefix(t, "#") && !strings.HasPrefix(t, "/") && !strings.HasPrefix(t, "../") {
					if f := r.resolveBare(from, t); f != nil {
						return f
					}
				}
			}
			return nil
		}
		if dir == "." || dir == "/" || dir == "" {
			return nil
		}
		dir = path.Dir(dir)
	}
}

// subpathTargets are the paths m maps sub to, in order: its own key, else
// the matching pattern with the longest prefix, as Node picks.
func subpathTargets(m map[string]any, sub string) []string {
	if v, ok := m[sub]; ok {
		return leaves(v, "")
	}
	best, star := "", ""
	for k := range m {
		if s, ok := matchPattern(k, sub); ok && strings.Contains(k, "*") && strings.Index(k, "*") > strings.Index(best, "*") {
			best, star = k, s
		}
	}
	if best == "" {
		return nil
	}
	return leaves(m[best], star)
}

// matchPattern matches spec against a paths pattern with at most one *,
// returning what the * stood for.
func matchPattern(pattern, spec string) (string, bool) {
	pre, post, wild := strings.Cut(pattern, "*")
	if !wild {
		return "", spec == pattern
	}
	if len(spec) >= len(pre)+len(post) && strings.HasPrefix(spec, pre) && strings.HasSuffix(spec, post) {
		return spec[len(pre) : len(spec)-len(post)], true
	}
	return "", false
}

// packageFile resolves a subpath ("." or "./button") of a package in the
// repository: its exports map if it has one, else its entry fields and
// the usual index files.
func (r resolver) packageFile(pkg *jsPackage, sub string) (string, bool) {
	try := func(targets []string) (string, bool) {
		for _, t := range targets {
			if f, ok := r.probeJS(path.Join(pkg.dir, t)); ok {
				return f, true
			}
		}
		return "", false
	}
	if pkg.exports != nil {
		exp := pkg.exports
		m, isMap := exp.(map[string]any)
		if !isMap || !hasSubpathKeys(m) {
			exp = map[string]any{".": exp} // a string, an array, or conditions for "."
			m = exp.(map[string]any)
		}
		return try(subpathTargets(m, sub))
	}
	if sub == "." {
		return try(append(append([]string{}, pkg.entry...), "index", "src/index"))
	}
	return try([]string{sub, path.Join("src", sub)})
}

func hasSubpathKeys(m map[string]any) bool {
	for k := range m {
		return strings.HasPrefix(k, ".")
	}
	return false
}

// leaves lists the paths in an exports value, in order: a string, an array,
// or a map of conditions, with * replaced.
func leaves(v any, star string) []string {
	switch x := v.(type) {
	case string:
		return []string{strings.ReplaceAll(x, "*", star)}
	case []any:
		var out []string
		for _, e := range x {
			out = append(out, leaves(e, star)...)
		}
		return out
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		// Source-like conditions first; "types" often points at built output.
		rank := map[string]int{"source": 0, "development": 1, "import": 2, "default": 3, "require": 4, "node": 5, "types": 9}
		sort.Slice(keys, func(i, j int) bool {
			ri, oki := rank[keys[i]]
			rj, okj := rank[keys[j]]
			if !oki {
				ri = 6
			}
			if !okj {
				rj = 6
			}
			if ri != rj {
				return ri < rj
			}
			return keys[i] < keys[j]
		})
		var out []string
		for _, k := range keys {
			out = append(out, leaves(x[k], star)...)
		}
		return out
	}
	return nil
}

var jsExts = []string{".ts", ".tsx", ".js", ".jsx", ".mjs", ".cjs", ".mts", ".cts", ".d.ts"}

// probeJS finds the source file a module path means: the path itself, with
// an extension added, as a directory's index, or a .js written for a .ts.
func (r resolver) probeJS(base string) (string, bool) {
	base = path.Clean(base)
	if r.exists[base] {
		return base, true
	}
	for _, ext := range jsExts {
		if r.exists[base+ext] {
			return base + ext, true
		}
	}
	for _, ext := range jsExts {
		if r.exists[base+"/index"+ext] {
			return base + "/index" + ext, true
		}
	}
	if trimmed := strings.TrimSuffix(base, path.Ext(base)); trimmed != base {
		for _, ext := range jsExts[:2] {
			if r.exists[trimmed+ext] {
				return trimmed + ext, true
			}
		}
		if path.Ext(base) == ".mjs" && r.exists[trimmed+".mts"] {
			return trimmed + ".mts", true
		}
	}
	return "", false
}
