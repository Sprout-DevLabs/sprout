package main

import (
	"slices"
	"testing"
)

func depsOf(g *Graph, rel string) []string {
	id, ok := g.ID(rel)
	if !ok {
		return nil
	}
	var out []string
	for _, d := range g.Deps(id) {
		out = append(out, g.Files[d].Rel)
	}
	slices.Sort(out)
	return out
}

func wantDeps(t *testing.T, g *Graph, rel string, want ...string) {
	t.Helper()
	slices.Sort(want)
	if got := depsOf(g, rel); !slices.Equal(got, want) {
		t.Errorf("deps of %s = %v, want %v", rel, got, want)
	}
}

func TestJSImportsSkipCommentsAndSpanLines(t *testing.T) {
	src := []byte(`// import {gone} from './commented';
/* import x from './block'
   export * from './also-block' */
import {
  a,
  b,
} from './multi';
export {c} from "./reexport";
const s = "// not a comment"; import('./lazy');
const re = require('./cjs');
const fixture = ` + "`" + `
import {gen} from './generated';
` + "`" + `;
`)
	got := jsImports(src)
	slices.Sort(got)
	want := []string{"./cjs", "./lazy", "./multi", "./reexport"}
	if !slices.Equal(got, want) {
		t.Errorf("jsImports = %v, want %v", got, want)
	}
}

// Vue, Svelte and Astro files import from their scripts only: not from
// markup, HTML comments or styles.
func TestComponentImports(t *testing.T) {
	g := graphFor(t, map[string]string{
		"a.ts": "", "b.ts": "", "c.ts": "", "d.ts": "", "e.ts": "", "no.ts": "",
		"App.vue": "<!-- <script>import './no'</script> -->\n<template><p>import x from './no'</p></template>\n" +
			"<script>import './a'</script>\n<script setup lang=\"ts\" generic=\"T extends Map<string, U>\">\nimport B from './Box.svelte'\n// import './no'\n</script>\n" +
			"<script src=\"./b.ts\"></script>\n<style>@import './no';</style>\n",
		"Box.svelte": "<script context=\"module\">import './a'</script>\n<SCRIPT>import './b'</SCRIPT>\n{'import \"./no\"'}\n",
		"Page.astro": "---\nimport App from './App.vue';\nconst s = '<!--';\n---\n<script is:inline set:html={x + \"if (a => b) {\"}></script>\n" +
			"<script src=\"./c.ts\" />\n<p>import './no'</p>\n<script>import './d'</script>\n<!-- unclosed <script>import './no'</script>\n",
		"Bare.astro": "<p>---</p>\n<script>\nimport './e'",
		"use.ts":     "import App from './App.vue'\n",
	})
	wantDeps(t, g, "App.vue", "a.ts", "Box.svelte", "b.ts")
	wantDeps(t, g, "Box.svelte", "a.ts", "b.ts")
	wantDeps(t, g, "Page.astro", "App.vue", "c.ts", "d.ts")
	wantDeps(t, g, "Bare.astro", "e.ts")
	wantDeps(t, g, "use.ts", "App.vue")
	app, _ := g.ID("App.vue")
	b, _ := g.ID("b.ts")
	if got := g.Why(app, b); got != "imports ./b.ts" {
		t.Errorf("Why(App.vue, b.ts) = %q", got)
	}
}

// MDX imports where MDX does: in statements that start a paragraph, not in
// prose or in code blocks. A page isn't code that uses what it shows.
func TestMDXImports(t *testing.T) {
	g := graphFor(t, map[string]string{
		"a.ts": "", "b.ts": "", "c.ts": "", "d.ts": "", "no.ts": "",
		"page.mdx": "---\ntitle: import './no'\n---\nimport A from './a'\nimport {\n  B,\n} from './b'\n\nTo use it,\nimport './no' first.\n\n" +
			"````md\n```ts\nimport './no'\n```\n\nimport './no'\n````\n\n> ~~~\n> x\n> ~~~\n\nexport { c } from './c'\n\n- ```js\n\nimport './no'\n\n  ```\n\nimport './d'\n\n    import './no'\n",
	})
	wantDeps(t, g, "page.mdx", "a.ts", "b.ts", "c.ts", "d.ts")
	if n := usedBy(g, "a.ts"); n != 0 {
		t.Errorf("a.ts is used by %d files, want 0: only a page shows it", n)
	}
}

// SvelteKit, Nuxt and Vite aliases work without a tsconfig, from the
// nearest package.json, and only for files that exist.
func TestFrameworkAliases(t *testing.T) {
	g := graphFor(t, map[string]string{
		"kit/package.json":            "{}",
		"kit/src/lib/index.ts":        "",
		"kit/src/lib/a.ts":            "",
		"kit/src/routes/+page.svelte": "<script>import '$lib'; import '$lib/a'; import '$libs/a'; import '$app/a'</script>",
		"vite/package.json":           "{}",
		"vite/src/a.js":               "",
		"vite/src/main.js":            "import '@/a'; import '@/gone'; import '@scope/a'",
		"nuxt/package.json":           "{}",
		"nuxt/utils/a.ts":             "",
		"nuxt/pages/index.vue":        "<script setup>import '~/utils/a'</script>",
	})
	wantDeps(t, g, "kit/src/routes/+page.svelte", "kit/src/lib/a.ts", "kit/src/lib/index.ts")
	wantDeps(t, g, "vite/src/main.js", "vite/src/a.js")
	wantDeps(t, g, "nuxt/pages/index.vue", "nuxt/utils/a.ts")
}

func TestJSNamesUsed(t *testing.T) {
	for src, want := range map[string][]string{
		`import { a, type B, c as d } from "./x"`:                                {"B", "a", "c"},
		"import {\n  a, // import { gone } from './x'\n  b,\n} from './x'":       {"a", "b"},
		`import type { A } from "./x"; import { b } from './x'`:                  {"A", "b"},
		`import D, { a } from "./x"`:                                             {"a", "default"},
		`import type D from "./x"`:                                               {"default"},
		`import type from "./x"`:                                                 {"default"},
		"export const one = 1\nimport { a } from './x'\nimport { b } from './y'": {"a"},
		`export { a as b, default as c } from "./x"`:                             {"a", "default"},
		"import * as u from './x'\nu.make(); <u.Button />; other.u.no; u?.maybe": {"Button", "make", "maybe"},
		"import * as u from './x'\nu.make(); pass(u)":                            nil,
		"import * as \xbd from './x'":                                            nil,
		`export * from "./x"`:                                                    nil,
		`export * as u from "./x"`:                                               nil,
		`import "./x"`:                                                           {},
		`const { a, b: c, d = 1 } = require("./x")`:                              {"a", "b", "d"},
		`const { a, ...rest } = require("./x")`:                                  nil,
		"const u = require('./x')\nu.make()":                                     {"make"},
		`const a = require("./x").a`:                                             {"a"},
		`const { a } = await import("./x")`:                                      {"a"},
		`load(() => import("./x"))`:                                              nil,
	} {
		if got := jsNamesUsed([]byte(src), []byte(src), []string{"./x"}); !slices.Equal(got, want) || (got == nil) != (want == nil) {
			t.Errorf("%s\n  got %#v, want %#v", src, got, want)
		}
	}
}

func TestTSConfigPaths(t *testing.T) {
	g := graphFor(t, map[string]string{
		// Comments and trailing commas are allowed in tsconfig files.
		"tsconfig.base.json":            `{ "compilerOptions": { /* aliases */ "baseUrl": ".", "paths": { "@lib/*": ["lib/*"], }, }, }`,
		"app/tsconfig.json":             `{ "extends": "../tsconfig.base.json" }`,
		"app/page.tsx":                  "import {u} from '@lib/util';\nimport {T} from 'types';\nimport React from 'react';\n",
		"lib/util.ts":                   "export const u = 1;\n",
		"types/index.d.ts":              "export type T = string;\n",
		"web/tsconfig.json":             `{ "compilerOptions": { "paths": { "@/*": ["./src/*"] } } }`,
		"web/src/main.ts":               "import {b} from '@/components/button';\n",
		"web/src/components/button.tsx": "export const b = 1;\n",
	})
	wantDeps(t, g, "app/page.tsx", "lib/util.ts", "types/index.d.ts")
	wantDeps(t, g, "web/src/main.ts", "web/src/components/button.tsx")
}

func TestJSWorkspacePackages(t *testing.T) {
	g := graphFor(t, map[string]string{
		"packages/ui/package.json":     `{"name": "@acme/ui", "exports": {".": "./src/index.ts", "./button": "./src/button.tsx", "./icons/*": "./src/icons/*.tsx"}}`,
		"packages/ui/src/index.ts":     "export * from './button';\n",
		"packages/ui/src/button.tsx":   "export const Button = 1;\n",
		"packages/ui/src/icons/x.tsx":  "export const X = 1;\n",
		"packages/api/package.json":    `{"name": "@acme/api", "exports": {".": {"types": "./dist/index.d.ts", "default": "./src/index.ts"}}}`,
		"packages/api/src/index.ts":    "export const api = 1;\n",
		"packages/util/package.json":   `{"name": "@acme/util", "main": "lib/main.js"}`,
		"packages/util/lib/main.js":    "module.exports = {};\n",
		"packages/ui-kit/package.json": `{"name": "@acme/ui-kit"}`,
		"packages/ui-kit/index.ts":     "export const kit = 1;\n",
		"apps/web/app.tsx": `import {Button} from '@acme/ui/button';
import * as ui from '@acme/ui';
import {X} from '@acme/ui/icons/x';
import {api} from '@acme/api';
import util from '@acme/util';
import {kit} from '@acme/ui-kit';
`,
	})
	wantDeps(t, g, "apps/web/app.tsx",
		"packages/ui/src/button.tsx", "packages/ui/src/index.ts", "packages/ui/src/icons/x.tsx",
		"packages/api/src/index.ts", "packages/util/lib/main.js", "packages/ui-kit/index.ts")
}

// TestJSSubpathImports: #specifiers resolve through the "imports" of the
// nearest package.json, named or not: exact keys, the longest pattern, and
// targets that are packages of the repository.
func TestJSSubpathImports(t *testing.T) {
	g := graphFor(t, map[string]string{
		"package.json": `{"imports": {"#db": "./src/db/index.ts", "#utils/*": "./src/utils/*.ts",
			"#utils/special/*": {"types": "./types/*.d.ts", "default": "./src/special/*.ts"}, "#ui": "@acme/ui"}}`,
		"src/db/index.ts":          "export const db = 1;\n",
		"src/utils/fmt.ts":         "export const fmt = 1;\n",
		"src/special/x.ts":         "export const x = 1;\n",
		"packages/ui/package.json": `{"name": "@acme/ui", "exports": "./index.ts"}`,
		"packages/ui/index.ts":     "export const ui = 1;\n",
		"packages/ui/lib/inner.ts": "import {db} from '#db';\n", // @acme/ui has no #db: not the root's
		"src/app.ts": `import {db} from '#db';
import {fmt} from '#utils/fmt';
import {x} from '#utils/special/x';
import {ui} from '#ui';
import {gone} from '#missing';
`,
	})
	wantDeps(t, g, "src/app.ts", "src/db/index.ts", "src/utils/fmt.ts", "src/special/x.ts", "packages/ui/index.ts")
	wantDeps(t, g, "packages/ui/lib/inner.ts")
}

// TestJSImportsAfterRegex: a quote or backtick in a regular expression
// opens no string, so it doesn't hide the imports after it; a / that
// divides or closes a JSX tag opens no regular expression.
func TestJSImportsAfterRegex(t *testing.T) {
	for _, before := range []string{
		"const r = /`/;",
		"s.split(/[/`]/g);",
		"f(x => /\\/`/.test(x));",
		"function f() { return /`/ }",
		"/`/.test(s);",
		"const r = [\n  /`/,\n];",
		"const half = a / b; const c = d / `x`.length;",
		"const el = <div>{x}</div>; const y = <br />; const z = `a`;",
		"const el = <p>a: / b</p>;",
	} {
		got := jsImports([]byte(before + "\nimport { x } from './x';\nconst t = `import './fixture'`;\n"))
		if !slices.Equal(got, []string{"./x"}) {
			t.Errorf("after %q: %v, want [./x]", before, got)
		}
	}
}
