# Graph accuracy

Scores Sprout's dependency graph, the one behind `--entry` and `--ai`, against
each language's own tooling on real repositories. When Sprout says file A
depends on file B, is it right, and which real dependencies does it miss?

```sh
python3 tools/accuracy/run.py            # every repository in repos.json
python3 tools/accuracy/run.py ky click   # just these
```

CI runs it with `--check` on pull requests that touch Go files, and fails if
a score drops below `baseline.json`. When a change is meant to move the
scores, `--update` rewrites that file; commit it with the change.

Needs Go, Node, Python 3.11+ and a JDK (17 or later). Repositories are fetched at the commits
pinned in `repos.json` into `tools/accuracy/.cache`, and every missed or wrong
link is written to `.cache/out/<repo>-<language>.txt`. Nothing here ships in
the `sprout` binary; the graph comes from `TestDumpGraph` in
`graphdump_test.go`, which is skipped in normal test runs.

## What the numbers mean

A link is one file depending on another file in the same repository. Imports
of outside packages (npm, PyPI, crates.io, Go modules) aren't part of Sprout's
graph and aren't counted.

- **In-repo imports found**: of the import statements that point at a file in
  the repository, how many Sprout's scanner reads. This isolates scanning.
- **False imports**: things Sprout read as imports that aren't, such as
  examples inside comments.
- **Links found**: of the real links, how many Sprout draws (recall). This is
  scanning and resolution together.
- **Links correct**: of the links Sprout draws, how many are real (precision).

Both link numbers matter: a missed link makes `impact` say nothing is affected,
and a wrong one adds noise.

## Where the right answers come from

| Language | Ground truth | Strength |
|---|---|---|
| TS/JS | The TypeScript compiler: `preProcessFile` for imports, `resolveModuleName` with the nearest `tsconfig.json`/`jsconfig.json`. Workspace packages are linked into `node_modules` first, as a package manager would. Scripts in Vue, Svelte, Astro and MDX files are found by each one's own compiler. | Exact. Aliases defined only by a framework or bundler (SvelteKit, Vite) are given in `repos.json`, since the compiler can't see them. Without a configured strategy, resolution follows `bundler` rules. |
| Python | Python's `ast` for imports; a written rule for which file an import means (below): source roots are the repository root, every folder with a `pyproject.toml`/`setup.py`/`setup.cfg`, and their `src/`. | Imports are exact. Python has no static resolver, so the file mapping is the best static answer, not a compiler's. Code is never run. |
| Go | `go/parser` for imports; import paths map to the repository module with the longest matching path. | Checked per package: a link must land in the imported package's folder. Checking the exact file within the package would need a type checker. |
| Rust | Rust's module rules (below): `mod` declarations from each crate root in `Cargo.toml`, expanded `use` trees, `self`/`super`/`crate`, workspace crates, and qualified paths in code. | Follows the compiler's rules without macros or `cfg`. |
| Java | `javac`, through its compiler API (see `truth/Jvm.java`): every type a file names, in an import or in code, and the file it's declared in. | Exact for types. Constants and methods named only by a static import count as their class. Links from Java to Kotlin files aren't judged: `javac` can't see them. |
| Kotlin | Files are parsed with the tree-sitter grammar and names resolved by Kotlin's scoping rules (see `truth/kt.mjs`). | Kotlin's compiler can't analyze a project without its dependencies. A name that needs types to resolve, such as an extension after a dot, is accepted but not required. Files the grammar can't parse (5 of okio's 313) aren't scored. |

### The Python rule

- Source roots are the repository root, every folder with a `pyproject.toml`,
  `setup.py` or `setup.cfg`, and the `src/` of each.
- `import a.b` means `a/b.py` or `a/b/__init__.py` under the first root that
  has it. Relative imports start from the importing file's package.
- `from a import b` means `a/b.py` (or `a/b/__init__.py`) when `b` is a
  submodule, and `a` itself otherwise. When `a/__init__.py` re-exports `b` from
  one of its own modules, it also means that module.
- Importing a module runs its parent packages' `__init__.py`: a link to one is
  accepted but not required.

### The Rust rule

- Every crate root starts a module tree: `src/lib.rs`, `src/main.rs`, paths set
  in `Cargo.toml` and, unless `autobins`, `autotests` and so on are false,
  `src/bin/*`, `tests/*`, `benches/*` and `examples/*`.
- `mod x;` means `x.rs` or `x/mod.rs` next to `lib.rs`, `main.rs` or `mod.rs`,
  and in a folder named after any other file. `#[path]` overrides that. Inline
  `mod x { ... }` blocks nest modules inside a file.
- `use` trees are expanded. A path means the file of its longest prefix that is
  a module, and one starting with a workspace crate's name goes to its library.
- Qualified paths in code (`crate::x::y`, `super::z`) count as uses too.

### What Kotlin accepts but doesn't require

- After a dot, `x.second()` is a member of `x` or an extension in scope.
- A function or property named on its own may belong to an implicit receiver.
- When a file declares a function itself, another file's may be an overload.

## Current

After #34–#37 (TS/JS, Python, Rust and Go resolution), and Python re-exports
through `__init__.py`, which the Python rule also follows since then (click
was 97%, 151/155, before Sprout did):

| Repository | Language | Files | In-repo imports found | False imports | Links found | Links correct |
|---|---|---:|---:|---:|---:|---:|
| taxonomy | TS/JS | 146 | 100% (270/270) | 0 | 100% (270/270) | 100% (270/270) |
| koel | TS/JS, Vue | 1,065 | 100% (4224/4224) | 3 | 100% (4163/4163) | 100% (4163/4163) |
| open-webui | TS/JS, Svelte | 1,183 | 100% (6517/6517) | 35 | 100% (6426/6426) | 100% (6426/6431) |
| starlight | TS/JS, Astro, MDX | 649 | 100% (1207/1207) | 8 | 100% (1160/1160) | 100% (1160/1161) |
| ky | TS/JS | 87 | 100% (164/164) | 0 | 100% (157/157) | 100% (157/157) |
| release-drafter | TS/JS | 225 | 100% (486/486) | 0 | 100% (465/465) | 100% (465/465) |
| create-t3-turbo | TS/JS | 77 | 100% (117/117) | 4 | 100% (113/113) | 99% (113/114) |
| click | Python | 77 | 100% (319/319) | 3 | 100% (155/155) | 99% (159/160) |
| fastapi-template | TS/JS | 109 | 100% (293/293) | 0 | 100% (292/292) | 100% (292/292) |
| fastapi-template | Python | 43 | 100% (75/75) | 0 | 100% (79/79) | 100% (90/90) |
| kubernetes | Go | 13,002 | n/a (go/parser) | – | 100% (56018/56137) | 100% (56018/56018) |
| anyhow | Rust | 29 | 100% (99/99) | 4 | 100% (53/53) | 100% (53/53) |
| ripgrep | Rust | 106 | 100% (683/686) | 7 | 99% (270/274) | 100% (270/271) |
| gson | Java | 244 | 100% (1098/1098) | 0 | 100% (1314/1314) | 100% (1314/1314) |
| jsoup | Java | 204 | 100% (943/943) | 0 | 100% (1406/1406) | 100% (1406/1407) |
| okio | Java | 28 | – | 0 | 100% (1/1) | 100% (1/1) |
| okio | Kotlin | 308 | 100% (789/789) | 0 | 100% (2416/2419) | 100% (3172/3184) |
| nowinandroid | Kotlin | 310 | 100% (940/940) | 0 | 100% (959/959) | 100% (981/985) |

Scoring Kotlin found a real bug: `enum class Theme` was read as a type named
`class`, so files linked to every enum in their package and nothing linked to
`Theme`. With names after a dot and a file's own declarations also counted as
uses of its package, only 55% (3286/5932) of okio's links were right, and 92%
(952/1039) of nowinandroid's.

Sprout is wrong about 13 of these links, in jsoup and okio: a constant or an
enum entry has the name of a class in its package. It misses 3 in okio: a name
used only inside a string template, and imports of files whose names start
with a dash.

Every other "wrong" link was checked by hand, and in each case Sprout is
right and the ground truth is too narrow:

- create-t3-turbo: `next.config.js` loads `./src/env` with `jiti.import(...)`,
  a real build-time dependency the TypeScript compiler doesn't count.
- open-webui: `preProcessFile` loses its place partway through
  `RichTextInput.svelte` and misses the imports after that point.
- starlight: `packages/markdoc/components.ts` re-exports an Astro component
  from the neighbouring package by its path.
- click: `tests/test_arguments.py` does `from test_options import ...`; pytest
  puts the tests folder on the path. The Python rule only uses manifest roots.
- ripgrep: `crates/core/main.rs` calls `flags::parse()`, a function defined in
  `flags/parse.rs` and re-exported by `flags`; the module rules stop at `flags`.
- nowinandroid: the grammar doesn't see `annotation class ApplicationScope`,
  which three files import, and `InterestsScreenTest.kt` declares a private
  `InterestsScreen` that calls the real one.

open-webui's Python isn't scored: its app runs from `backend/`, which has no
manifest, so the Python rule finds almost none of its imports.

Kubernetes' few Python scripts aren't shown: they have one link
(`hack/boilerplate/boilerplate_test.py` imports its neighbour, which is right).

## Baseline (before #34–#37)

Sprout `636d292`, 29 September 2026:

| Repository | Language | Files | In-repo imports found | False imports | Links found | Links correct |
|---|---|---:|---:|---:|---:|---:|
| taxonomy | TS/JS | 131 | 97% (262/270) | 3 | 0% (1/270) | 100% (1/1) |
| ky | TS/JS | 87 | 91% (150/164) | 48 | 92% (145/157) | 99% (145/146) |
| create-t3-turbo | TS/JS | 77 | 97% (113/117) | 8 | 21% (24/113) | 96% (24/25) |
| click | Python | 77 | 100% (319/319) | 2 | 100% (151/151) | 100% (155/155) |
| fastapi-template | TS/JS | 109 | 87% (254/293) | 0 | 29% (86/292) | 100% (86/86) |
| fastapi-template | Python | 43 | 100% (75/75) | 0 | 0% (0/79) | – |
| kubernetes | Go | 13,002 | n/a (go/parser) | – | 93% (52,443/56,137) | 100% (52,443/52,443) |
| anyhow | Rust | 29 | 43% (43/99) | 0 | 42% (22/53) | 100% (22/22) |
| ripgrep | Rust | 106 | 20% (136/686) | 0 | 26% (68/261) | 100% (68/68) |

When Sprout draws a link it's almost always right. The problem is the links it
doesn't draw:

- **TS/JS path aliases are dropped.** `@/lib/utils` is treated as an npm
  package, so an app using `tsconfig` `paths` gets almost no graph (taxonomy 0%).
- **TS/JS workspace packages aren't resolved** (create-t3-turbo 21%).
- **Python only looks in the repository root and `src/`.** An app rooted in
  `backend/` gets no links (fastapi-template 0%).
- **Rust resolves `crate::` from the repository's `src/`**, not the crate's own
  folder, so workspace crates don't resolve. Grouped `use crate::{a, b}`,
  `super::`, `self::` and cross-crate paths are missed too (ripgrep 26%).
- **The TS/JS scanner reads imports inside comments** (ky: 48) **and misses
  multi-line `import { … } from` and `export { … } from`.**
- **Go misses links to shared test helpers.** 96% of Go's misses point at
  packages under `test/` (`test/utils/ktesting`); files there, and Go files
  named `test_*.go`, are treated as tests, and nothing links to a test.
