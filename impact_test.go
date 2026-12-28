package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// chdir moves the test into dir until it ends.
func chdir(t *testing.T, dir string) {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chdir(wd) })
}

// impactRepo is queryRepo (c -> b -> a, with b_test) as a git repository
// with everything committed.
func impactRepo(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	dir := queryRepo(t)
	os.RemoveAll(filepath.Join(dir, ".git"))
	git(t, dir, "init", "-q")
	write(t, dir, "README.md", "# ex\n")
	git(t, dir, "add", ".")
	git(t, dir, "commit", "-q", "-m", "init")
	return dir
}

func TestImpactOfFiles(t *testing.T) {
	dir := impactRepo(t)
	chdir(t, dir)
	out, errOut, code := runCLI(t, "impact", "a/a.go")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	for _, want := range []string{"Impact of 1 file\n", "Affected: 2 files, 1 directly", "b/b.go  uses a.Hello",
		"… and 1 more file through them", "Tests: 1 file, 1 Go package", "go test ./b"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	out, _, _ = runCLI(t, "impact", "a/a.go", "--all")
	if !strings.Contains(out, "c/c.go  via b/b.go · uses b.B") {
		t.Errorf("--all should list indirect files with their path:\n%s", out)
	}
}

func TestImpactFromGit(t *testing.T) {
	dir := impactRepo(t)
	chdir(t, dir)

	var out string

	write(t, dir, "web/x.ts", "export const x = 2;\n")
	write(t, dir, "README.md", "# changed\n")
	out, _, _ = runCLI(t, "impact")
	for _, want := range []string{"(uncommitted changes)", "web/x.ts", "web/y.ts  imports ./x.js", "Not traced (not source code Sprout reads): README.md"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}

	git(t, dir, "add", "web/x.ts")
	out, _, _ = runCLI(t, "impact", "--staged")
	if !strings.Contains(out, "Impact of 1 changed file (staged changes)") || strings.Contains(out, "README") {
		t.Errorf("--staged:\n%s", out)
	}

	git(t, dir, "commit", "-q", "-m", "x")
	out, _, _ = runCLI(t, "impact", "--commit", "HEAD", "--json")
	var r impactResult
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if r.Source != "commit HEAD" || len(r.Changed) != 1 || r.Changed[0] != "web/x.ts" || len(r.Affected) != 1 || r.Affected[0].Reason != "imports ./x.js" {
		t.Errorf("--commit HEAD --json: %s", out)
	}

	out, _, _ = runCLI(t, "impact", "--diff", "HEAD~1...HEAD")
	if !strings.Contains(out, "(diff HEAD~1...HEAD)") || !strings.Contains(out, "web/y.ts") {
		t.Errorf("--diff:\n%s", out)
	}
}

func TestImpactErrors(t *testing.T) {
	dir := impactRepo(t)
	chdir(t, dir)
	for _, c := range []struct {
		args []string
		code int
		msg  string
	}{
		{[]string{"impact", "--staged", "a/a.go"}, 2, "one at a time"},
		{[]string{"impact", "--commit", "-x"}, 1, `invalid revision "-x"`},
		{[]string{"impact", "missing.go"}, 1, "missing.go: no such file"},
	} {
		_, errOut, code := runCLI(t, c.args...)
		if code != c.code || !strings.Contains(errOut, c.msg) {
			t.Errorf("%v: exit %d, stderr %q; want exit %d containing %q", c.args, code, errOut, c.code, c.msg)
		}
	}
}

func TestImpactNoRepoHint(t *testing.T) {
	dir := t.TempDir() // a new empty temporary folder, no .git
	write(t, dir, "a.go", "package a\n")
	chdir(t, dir) // go inside that folder

	_, errOut, code := runCLI(t, "impact") // run: sprout impact
	if code != 1 {
		t.Errorf("exit %d, want 1", code)
	}
	for _, want := range []string{"not inside a git repository", "name the changed files instead: sprout impact src/a.ts"} {
		if !strings.Contains(errOut, want) {
			t.Errorf("missing %q in stderr: %q", want, errOut)
		}
	}
}

// Python helpers among the tests are followed but not listed as tests to run.
func TestImpactListsRunnableTests(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "app/__init__.py", "")
	write(t, dir, "app/crud.py", "def create(): pass\n")
	write(t, dir, "tests/conftest.py", "from app import crud\n")
	write(t, dir, "tests/utils/user.py", "from app import crud\n")
	write(t, dir, "tests/test_api.py", "from tests.utils import user\n")
	os.Mkdir(filepath.Join(dir, ".git"), 0o750)
	out, _, code := runCLI(t, "impact", filepath.Join(dir, "app/crud.py"), "--json")
	var r impactResult
	if code != 0 || json.Unmarshal([]byte(out), &r) != nil {
		t.Fatalf("exit %d: %s", code, out)
	}
	if strings.Join(r.Tests, ",") != "tests/test_api.py" {
		t.Errorf("tests = %v, want only tests/test_api.py (reached through the helper)", r.Tests)
	}
}

// Python and JS/TS tests get their project's runner, run from the project's
// folder; tests with no recognisable runner are just listed.
func TestImpactTestCommands(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "backend/pyproject.toml", "[tool.pytest.ini_options]\ntestpaths = [\"tests\"]\n")
	write(t, dir, "backend/app/crud.py", "def create(): pass\n")
	write(t, dir, "backend/tests/test_crud.py", "from app.crud import create\n")
	write(t, dir, "web/package.json", `{"devDependencies": {"vitest": "^3"}}`)
	write(t, dir, "web/src/util.ts", "export const x = 1;\n")
	write(t, dir, "web/src/util.test.ts", "import { x } from './util';\n")
	write(t, dir, "plain/package.json", `{"name": "plain"}`)
	write(t, dir, "plain/lib.js", "module.exports = 1;\n")
	write(t, dir, "plain/lib.test.js", "require('./lib');\n")
	chdir(t, dir)

	out, errOut, code := runCLI(t, "impact", "backend/app/crud.py", "web/src/util.ts", "plain/lib.js", "--json")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	var res impactResult
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatal(err)
	}
	want := []testCmd{
		{Dir: "backend", Argv: []string{"python", "-m", "pytest", "tests/test_crud.py"}},
		{Dir: "web", Argv: []string{"npx", "vitest", "run", "src/util.test.ts"}},
	}
	if !reflect.DeepEqual(res.TestCommands, want) {
		t.Fatalf("test commands: %+v", res.TestCommands)
	}

	text, _, _ := runCLI(t, "impact", "backend/app/crud.py", "web/src/util.ts", "plain/lib.js")
	for _, line := range []string{
		"  in backend/:\n    python -m pytest tests/test_crud.py",
		"  in web/:\n    npx vitest run src/util.test.ts",
		"  plain/lib.test.js", // no runner: listed, not dropped
	} {
		if !strings.Contains(text, line+"\n") {
			t.Errorf("missing %q in:\n%s", line, text)
		}
	}
}

// Runners built into node, tsx and bun are named only by package.json's
// scripts; nothing else in a script reaches the command.
func TestBuiltinRunner(t *testing.T) {
	for script, want := range map[string]string{
		"node --test scripts/*.test.mjs":                    "node --test",
		"npm run build && NODE_ENV=test node --test; rm -r": "node --test",
		"c8 node --enable-source-maps --test $(evil)":       "node --test",
		"node --import tsx --test test/*.ts":                "npx tsx --test",
		"tsx --test":                                        "npx tsx --test",
		"bun test --coverage":                               "bun test",
		"node test.js":                                      "",
		"bun run test":                                      "",
		"node --test-only x.js":                             "",
		"node build.js && other --test":                     "",
	} {
		if got := strings.Join(builtinRunner(map[string]string{"build": "tsc", "test": script}), " "); got != want {
			t.Errorf("%q: %q, want %q", script, got, want)
		}
	}
}

// A test that reads or runs a source file by its path covers it too.
func TestImpactTestsNamingFiles(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "package.json", `{"scripts": {"test": "node --test"}}`)
	write(t, dir, "src/a.ts", "export const a = 1\n")
	write(t, dir, "src/b.ts", "")
	write(t, dir, "test/a.test.mjs", "const src = readFileSync('src/a.ts', 'utf8'); // not 'src/b.ts'\nrun(\"../src/gone.ts\")\nconst sample = { files: ['src/b.ts'] }\n")
	write(t, dir, "src/config.js", "entry('src/b.ts')\n") // only tests: elsewhere a path may be anything
	chdir(t, dir)
	if out, _, _ := runCLI(t, "impact", "src/a.ts"); !strings.Contains(out, "\n  node --test test/a.test.mjs\n") {
		t.Errorf("impact:\n%s", out)
	}
	if out, _, _ := runCLI(t, "dependents", "src/a.ts"); !strings.Contains(out, "test · names src/a.ts") {
		t.Errorf("dependents:\n%s", out)
	}
	if out, _, _ := runCLI(t, "dependents", "src/b.ts"); !strings.Contains(out, "nothing in the project depends") {
		t.Errorf("dependents of a file only a comment, sample data and a config name:\n%s", out)
	}
}

// What init registers, tests can reach without naming it or the file.
func TestImpactSymbolThroughInit(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "go.mod", "module ex\n")
	write(t, dir, "all.go", "package ex\n\nvar all []func()\n\nfunc Run() { all[0]() }\n")
	write(t, dir, "reg.go", "package ex\n\nfunc handler() {}\n\nfunc init() { all = append(all, handler) }\n")
	write(t, dir, "ex_test.go", "package ex\n\nimport \"testing\"\n\nfunc TestRun(t *testing.T) { Run() }\n")
	chdir(t, dir)
	if out, _, _ := runCLI(t, "impact", "reg.go", "--symbol", "handler"); !strings.Contains(out, "\n  go test .\n") {
		t.Errorf("a test reaching the symbol through init:\n%s", out)
	}
}

// Rust integration tests, the files right in a crate's tests/ folder, are
// cargo test targets: each crate gets its own command, run from the crate.
// Helpers under tests/ aren't targets, and with autotests = false only the
// [[test]] targets Cargo.toml declares are, by their declared names.
func TestImpactCargoTestCommands(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "Cargo.toml", "[workspace]\nmembers = [\"crates/*\"]\n")
	write(t, dir, "crates/demo/Cargo.toml", "[package]\nname = \"demo\"\n")
	write(t, dir, "crates/demo/src/lib.rs", "pub mod parse;\n")
	write(t, dir, "crates/demo/src/parse.rs", "pub fn parse() {}\n")
	write(t, dir, "crates/demo/tests/parse_test.rs", "use demo::parse::parse;\n")
	write(t, dir, "crates/demo/tests/other_test.rs", "mod common;\nuse demo::parse;\n")
	write(t, dir, "crates/demo/tests/common/mod.rs", "use demo::parse::parse;\npub fn setup() {}\n")
	write(t, dir, "crates/cli/Cargo.toml", "[package]\nname = \"cli\"\nautotests = false # like ripgrep\n\n[[test]]\nname = \"integration\"\npath = \"tests/tests.rs\"\n")
	write(t, dir, "crates/cli/src/lib.rs", "pub fn run() { demo::parse::parse(); }\n")
	write(t, dir, "crates/cli/tests/tests.rs", "mod util;\n")
	write(t, dir, "crates/cli/tests/util.rs", "use cli::run;\n")
	chdir(t, dir)

	out, errOut, code := runCLI(t, "impact", "crates/demo/src/parse.rs", "--json")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	var res impactResult
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatal(err)
	}
	want := []testCmd{
		{Dir: "crates/cli", Argv: []string{"cargo", "test", "--test", "integration"}},
		{Dir: "crates/demo", Argv: []string{"cargo", "test", "--test", "other_test", "--test", "parse_test"}},
	}
	if !reflect.DeepEqual(res.TestCommands, want) {
		t.Fatalf("test commands: %+v\ntests: %v", res.TestCommands, res.Tests)
	}

	text, _, _ := runCLI(t, "impact", "crates/demo/src/parse.rs")
	for _, line := range []string{
		"  in crates/demo/:\n    cargo test --test other_test --test parse_test",
		"  in crates/cli/:\n    cargo test --test integration",
	} {
		if !strings.Contains(text, line+"\n") {
			t.Errorf("missing %q in:\n%s", line, text)
		}
	}
	for _, helper := range []string{"crates/demo/tests/common/mod.rs", "crates/cli/tests/util.rs"} {
		if strings.Contains(text, "--test "+strings.TrimSuffix(path.Base(helper), ".rs")) {
			t.Errorf("%s is not a test target:\n%s", helper, text)
		}
	}
}

// Test paths come from the repository. A command line is only offered when
// every path is safe unquoted in any shell; otherwise the tests are listed.
func TestCommandLineSafety(t *testing.T) {
	safe := testCmd{Dir: "backend", Argv: []string{"python", "-m", "pytest", "tests/test_a.py"}, runner: 3}
	if lines, ok := commandLine(safe, false); !ok || !reflect.DeepEqual(lines, []string{"in backend/:", "  python -m pytest tests/test_a.py"}) {
		t.Errorf("safe command: %q %v", lines, ok)
	}
	cargo := testCmd{Dir: "crates/demo", Argv: []string{"cargo", "test", "--test", "parse_test"}, runner: 2, flag: "--test"}
	if lines, ok := commandLine(cargo, false); !ok || !reflect.DeepEqual(lines, []string{"in crates/demo/:", "  cargo test --test parse_test"}) {
		t.Errorf("cargo command: %q %v", lines, ok)
	}
	// Past 12 files the note goes on its own line: the command stays valid.
	many := testCmd{Dir: ".", Argv: []string{"npx", "jest"}, runner: 2}
	for i := 0; i < 15; i++ {
		many.Argv = append(many.Argv, fmt.Sprintf("t%d.test.js", i))
	}
	if lines, _ := commandLine(many, false); len(lines) != 2 || strings.Count(lines[0], ".test.js") != 12 || lines[1] != "(runs 12 of 15; --all prints the full command)" {
		t.Errorf("truncated command: %q", lines)
	}
	if lines, _ := commandLine(many, true); len(lines) != 1 || strings.Count(lines[0], ".test.js") != 15 {
		t.Errorf("--all command: %q", lines)
	}
	for _, bad := range []testCmd{
		{Dir: ".", Argv: []string{"python", "-m", "pytest", "tests/it's $(x).py"}, runner: 3},
		{Dir: ".", Argv: []string{"npx", "jest", "a&calc.test.js"}, runner: 2}, // cmd.exe runs calc
		{Dir: "my app", Argv: []string{"npx", "jest", "a.test.js"}, runner: 2},
		{Dir: ".", Argv: []string{"npx", "jest", "--config=evil.js"}, runner: 2},                  // read as an option
		{Dir: ".", Argv: []string{"cargo", "test", "--test", "-evil"}, runner: 2, flag: "--test"}, // a target read as an option
		{Dir: ".", Argv: []string{"cargo", "test", "--release", "a"}, runner: 2, flag: "--test"},  // only Sprout's own flag is let through
	} {
		if lines, ok := commandLine(bad, false); ok {
			t.Errorf("unsafe command offered: %s", lines)
		}
	}

	dir := t.TempDir()
	write(t, dir, "pyproject.toml", "[tool.pytest.ini_options]\n")
	write(t, dir, "app.py", "def f(): pass\n")
	write(t, dir, "tests/test_a&b.py", "import app\n")
	chdir(t, dir)
	out, _, _ := runCLI(t, "impact", "app.py")
	if strings.Contains(out, "pytest") || !strings.Contains(out, "  tests/test_a&b.py\n") {
		t.Errorf("an unsafe test path should be listed, not put in a command:\n%s", out)
	}
}

// With nothing uncommitted, impact suggests --diff against the branch the
// repository actually uses.
func TestImpactCleanTreeHint(t *testing.T) {
	dir := impactRepo(t)
	chdir(t, dir)
	for _, branch := range []string{"master", "main"} {
		git(t, dir, "branch", "-M", branch)
		out, _, _ := runCLI(t, "impact")
		if !strings.Contains(out, "Nothing changed (uncommitted changes)") || !strings.Contains(out, "sprout impact --diff "+branch+"...HEAD") {
			t.Errorf("clean tree on %s:\n%s", branch, out)
		}
	}
}

// TestProjectGraphCache: the graph is reused while nothing changes, and
// rebuilt once a file is edited or added.
func TestProjectGraphCache(t *testing.T) {
	dir := queryRepo(t)
	g1, _ := projectGraph(dir, false)
	if g2, _ := projectGraph(dir, false); g2 != g1 {
		t.Error("an unchanged project should reuse its graph")
	}
	g3, _ := projectGraph(dir, true)
	if g3 == g1 {
		t.Error("a graph without symbols shouldn't answer for one with them")
	}
	if g, _ := projectGraph(dir, false); g != g3 {
		t.Error("a graph with symbols has every edge: it should answer for one without")
	}
	write(t, dir, "d/d.go", "package d\n\nimport \"ex/c\"\n\nvar D = c.C\n")
	g4, _ := projectGraph(dir, false)
	if g4 == g1 {
		t.Fatal("a new file should rebuild the graph")
	}
	if _, ok := g4.ID("d/d.go"); !ok {
		t.Error("the rebuilt graph is missing the new file")
	}
}

// TestImpactNarrowsGoTests: within one package, only the tests that reach
// the change, function by function, and with --symbol only what uses it.
func TestImpactNarrowsGoTests(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "go.mod", "module ex\n\ngo 1.22\n")
	write(t, dir, "a.go", "package ex\n\nfunc A() int { return 1 }\n\nfunc helper() int { return A() }\n\nfunc B() int { return 2 }\n")
	write(t, dir, "c.go", "package ex\n\nfunc C() int { return B() }\n")
	write(t, dir, "a_test.go", "package ex\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) { helper() }\n\n"+
		"func TestShadow(t *testing.T) { A := 3; _ = A; B() }\n\nfunc TestC(t *testing.T) { C() }\n\nfunc TestD(t *testing.T) {}\n")
	chdir(t, dir)

	out, errOut, code := runCLI(t, "impact", "a.go", "--symbol", "A")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	if !strings.Contains(out, `go test . -run "^(TestA)$"`) || strings.Contains(out, "c.go") {
		t.Errorf("--symbol A should run TestA alone and leave c.go out:\n%s", out)
	}
	out, _, _ = runCLI(t, "impact", "c.go")
	if !strings.Contains(out, `go test . -run "^(TestC)$"`) {
		t.Errorf("c.go should narrow to TestC:\n%s", out)
	}
	out, _, _ = runCLI(t, "impact", "a.go", "--symbol", "B")
	if !strings.Contains(out, "c.go  in C") {
		t.Errorf("--symbol B should list c.go with the function using it:\n%s", out)
	}
	if _, errOut, code := runCLI(t, "impact", "a.go", "--symbol", "Nope"); code != 2 || !strings.Contains(errOut, "a.go doesn't declare Nope") {
		t.Errorf("unknown symbol: exit %d, %s", code, errOut)
	}
}

// TestImpactPytestFixturesAndSymbol: tests reach code through conftest.py's
// fixtures without importing it, and --symbol works outside Go by mention.
func TestImpactPytestFixturesAndSymbol(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "pyproject.toml", "[tool.pytest.ini_options]\n")
	write(t, dir, "app/__init__.py", "")
	write(t, dir, "app/crud.py", "def authenticate():\n    return 1\n\ndef create_user():\n    return 2\n")
	write(t, dir, "app/routes.py", "from app import crud\n\ndef login():\n    return crud.authenticate()\n")
	write(t, dir, "app/main.py", "from app import routes\n")
	write(t, dir, "tests/conftest.py", "from app.main import routes\n")
	write(t, dir, "tests/test_login.py", "def test_login(client):\n    pass\n")
	write(t, dir, "tests/test_crud.py", "from app.crud import create_user\n\ndef test_create():\n    create_user()\n")
	chdir(t, dir)

	out, _, _ := runCLI(t, "impact", "app/routes.py")
	if !strings.Contains(out, "tests/test_login.py") {
		t.Errorf("a test using conftest.py's fixtures should reach the route:\n%s", out)
	}
	out, errOut, code := runCLI(t, "impact", "app/crud.py", "--symbol", "create_user")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	if !strings.Contains(out, "python -m pytest tests/test_crud.py\n") || strings.Contains(out, "routes.py") {
		t.Errorf("--symbol create_user should reach test_crud.py alone:\n%s", out)
	}
	if _, errOut, code := runCLI(t, "impact", "app/crud.py", "--symbol", "nope"); code != 2 || !strings.Contains(errOut, "doesn't declare nope") {
		t.Errorf("unknown symbol: exit %d, %s", code, errOut)
	}
}

// TestImpactSymbolAcrossPackages: --symbol reaches other packages through
// method calls too, which name no package, and narrows their tests.
func TestImpactSymbolAcrossPackages(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "go.mod", "module ex\n\ngo 1.22\n")
	write(t, dir, "a/a.go", "package a\n\ntype T struct{}\n\nfunc (T) Name() string { return \"t\" }\n\nfunc (T) Other() int { return 1 }\n")
	write(t, dir, "b/b.go", "package b\n\nimport \"ex/a\"\n\nfunc Use(t a.T) string { return t.Name() }\n\nfunc Count(t a.T) int { return t.Other() }\n")
	write(t, dir, "b/b_test.go", "package b\n\nimport (\n\t\"testing\"\n\n\t\"ex/a\"\n)\n\n"+
		"func TestUse(t *testing.T) { Use(a.T{}) }\n\nfunc TestCount(t *testing.T) { Count(a.T{}) }\n\nfunc TestNone(t *testing.T) {}\n")
	chdir(t, dir)

	out, errOut, code := runCLI(t, "impact", "a/a.go", "--symbol", "Name")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	for _, want := range []string{"b/b.go  uses Name", "go test ./b -run ", "^(TestUse)$"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}

// TestImpactCommitEdges: a first commit has changes too, an unknown commit
// is named as typed, and a shallow clone missing the parent is an error
// rather than "nothing changed".
func TestImpactCommitEdges(t *testing.T) {
	dir := impactRepo(t) // one commit
	chdir(t, dir)
	if out, _, _ := runCLI(t, "impact", "--commit", "HEAD"); !strings.Contains(out, "a/a.go") {
		t.Errorf("a first commit should list its files:\n%s", out)
	}
	if _, errOut, _ := runCLI(t, "impact", "--commit", "HEAD~5"); !strings.Contains(errOut, `no commit "HEAD~5"`) {
		t.Errorf("unknown commit: %s", errOut)
	}

	write(t, dir, "a/a.go", "package a\n\nfunc Hello() string { return \"hi\" }\n")
	git(t, dir, "commit", "-qam", "two")
	shallow := filepath.Join(t.TempDir(), "shallow")
	u := filepath.ToSlash(dir)
	if !strings.HasPrefix(u, "/") {
		u = "/" + u // Windows: file:///C:/...
	}
	git(t, dir, "clone", "-q", "--depth", "1", "file://"+u, shallow)
	chdir(t, shallow)
	if _, errOut, code := runCLI(t, "impact", "--commit", "HEAD"); code != 1 || !strings.Contains(errOut, "shallow clone") {
		t.Errorf("shallow clone: exit %d, %s", code, errOut)
	}
}

// TestImpactSymbolMethodsByType: a method call on a receiver, parameter or
// local of a known type reaches only that type's method; an untyped one
// still reaches any method of that name. Callers in the symbol's own file
// count, and a package left whole says how many of its tests reach.
func TestImpactSymbolMethodsByType(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "go.mod", "module ex\n\ngo 1.22\n")
	write(t, dir, "target.go", "package ex\n\nfunc Target() {}\n\nfunc caller() { Target() }\n")
	write(t, dir, "conn.go", "package ex\n\ntype Conn struct{}\n\nfunc (c *Conn) run() { Target() }\n")
	write(t, dir, "repo.go", "package ex\n\ntype Repo struct{}\n\nfunc (r *Repo) run() {}\n\n"+
		"func (r *Repo) Branch() { r.run() }\n\nfunc newRepo() (*Repo, error) { return &Repo{}, nil }\n\n"+
		"func made() { x, _ := newRepo(); x.run() }\n\nfunc literal() { y := &Repo{}; y.run() }\n")
	write(t, dir, "any.go", "package ex\n\nfunc untyped(x interface{ run() }) { x.run() }\n")
	write(t, dir, "ex_test.go", "package ex\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) { caller() }\n\n"+
		"func TestB(t *testing.T) { untyped(&Conn{}) }\n\nfunc TestC(t *testing.T) { made() }\n")
	chdir(t, dir)

	out, errOut, code := runCLI(t, "impact", "target.go", "--symbol", "Target", "--all")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	for _, want := range []string{"target.go  in caller", "conn.go    in Conn.run", "any.go     in untyped",
		"(.: 2 of its 3 tests reach the change, so it runs whole)"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "repo.go") {
		t.Errorf("Repo's run isn't Conn's, however it's reached:\n%s", out)
	}
}

// TestImpactNarrowingIsSafe: go test -run never leaves out a test that can
// reach the change without naming it: an external test package's, one that
// calls a method through an interface, or one relying on init.
func TestImpactNarrowingIsSafe(t *testing.T) {
	const idle = "func TestX(t *testing.T) {}\n\nfunc TestY(t *testing.T) {}\n\nfunc TestZ(t *testing.T) {}\n"
	for name, c := range map[string]struct {
		files  map[string]string
		args   []string
		want   string // the go test line
		absent string
	}{
		"external test package": {
			map[string]string{
				"p.go":        "package p\n\nfunc New() int { return 1 }\n",
				"p_test.go":   "package p\n\nimport \"testing\"\n\nfunc TestIn(t *testing.T) { New() }\n\n" + idle,
				"ext_test.go": "package p_test\n\nimport (\n\t\"ex\"\n\t\"testing\"\n)\n\nfunc TestOut(t *testing.T) { p.New() }\n",
			}, []string{"p.go"}, `go test . -run "^(TestIn|TestOut)$"`, "",
		},
		"standard library interface": {
			map[string]string{
				"p.go":      "package p\n\ntype T struct{}\n\nfunc (T) MarshalJSON() ([]byte, error) { return nil, nil }\n",
				"p_test.go": "package p\n\nimport (\n\t\"encoding/json\"\n\t\"testing\"\n)\n\nfunc TestIn(t *testing.T) { T{}.MarshalJSON() }\n\nfunc TestJSON(t *testing.T) { json.Marshal(T{}) }\n\n" + idle,
			}, []string{"p.go", "--symbol", "MarshalJSON"}, `go test . -run "^(TestIn|TestJSON)$"`, "",
		},
		"another package's interface": {
			map[string]string{
				"run/run.go": "package run\n\ntype Doer interface{ Do() }\n\nfunc Run(d Doer) { d.Do() }\n",
				"p/p.go":     "package p\n\ntype T struct{}\n\nfunc (T) Do() {}\n",
				"p/p_test.go": "package p\n\nimport (\n\t\"ex/run\"\n\t\"testing\"\n)\n\nfunc TestIn(t *testing.T) { T{}.Do() }\n\n" +
					"func TestRun(t *testing.T) { run.Run(T{}) }\n\n" + idle,
			}, []string{"p/p.go", "--symbol", "Do"}, `go test ./p -run "^(TestIn|TestRun)$"`, "",
		},
		"another module's suite": {
			map[string]string{
				"p.go": "package p\n\nfunc New() int { return 1 }\n",
				"p_test.go": "package p\n\nimport (\n\t\"github.com/x/suite\"\n\t\"testing\"\n)\n\ntype S struct{ suite.Suite }\n\nfunc (s *S) TestNew() { New() }\n\n" +
					"func TestSuite(t *testing.T) { suite.Run(t, new(S)) }\n\nfunc TestIn(t *testing.T) { New() }\n\n" + idle,
			}, []string{"p.go"}, "(.: another module may call the changed methods, so it runs whole)", "-run",
		},
		"init": {
			map[string]string{
				"p.go":      "package p\n\nfunc handler() {}\n",
				"reg.go":    "package p\n\nvar all []func()\n\nfunc init() { all = append(all, handler) }\n",
				"p_test.go": "package p\n\nimport \"testing\"\n\nfunc TestIn(t *testing.T) { handler() }\n\nfunc TestAll(t *testing.T) { all[0]() }\n\n" + idle,
			}, []string{"p.go"}, "go test .\n", "-run",
		},
	} {
		dir := t.TempDir()
		write(t, dir, "go.mod", "module ex\n\ngo 1.22\n")
		for rel, src := range c.files {
			write(t, dir, rel, src)
		}
		chdir(t, dir)
		out, errOut, code := runCLI(t, append([]string{"impact"}, c.args...)...)
		if code != 0 || !strings.Contains(out, c.want) || c.absent != "" && strings.Contains(out, c.absent) {
			t.Errorf("%s: exit %d %s, want %q in:\n%s", name, code, errOut, c.want, out)
		}
	}
}

// TestImpactDeletedFiles: deleting or renaming a file affects what still
// depends on it, however git is asked what changed.
func TestImpactDeletedFiles(t *testing.T) {
	dir := setupGitRepo(t)
	write(t, dir, "package.json", `{"devDependencies": {"vitest": "^3"}}`)
	write(t, dir, "web/a.ts", "export const a = 1\n")
	write(t, dir, "web/b.ts", "import { a } from './a'\nexport const b = a\n")
	write(t, dir, "web/b.test.ts", "import { b } from './b'\n")
	write(t, dir, "go.mod", "module ex\n\ngo 1.22\n")
	write(t, dir, "p/gone.go", "package p\n\nfunc Gone() int { return 1 }\n")
	write(t, dir, "p/stay.go", "package p\n\nfunc Stay() int { return Gone() }\n\nfunc Two() {}\n")
	write(t, dir, "p/p_test.go", "package p\n\nimport \"testing\"\n\nfunc TestStay(t *testing.T) { Stay() }\n\nfunc TestTwo(t *testing.T) { Two() }\n\nfunc TestX(t *testing.T) {}\n")
	write(t, dir, "old.md", "x\n")
	git(t, dir, "add", ".")
	git(t, dir, "commit", "-q", "-m", "one")
	chdir(t, dir)
	want := func(when string, args []string, parts ...string) {
		t.Helper()
		out, errOut, code := runCLI(t, append([]string{"impact"}, args...)...)
		for _, p := range parts {
			if code != 0 || !strings.Contains(out, p) {
				t.Errorf("%s: exit %d %s, missing %q in:\n%s", when, code, errOut, p, out)
			}
		}
	}
	js := []string{"web/a.ts (deleted or renamed)", "web/b.ts  imports ./a", "npx vitest run web/b.test.ts"}

	os.Remove(filepath.Join(dir, "web/a.ts"))
	want("deleted on disk", nil, js...)
	git(t, dir, "add", "-A")
	want("staged", []string{"--staged"}, js...)
	git(t, dir, "commit", "-q", "-m", "two")
	want("commit", []string{"--commit", "HEAD"}, js...)
	want("range", []string{"--diff", "HEAD~1...HEAD"}, js...)
	git(t, dir, "reset", "-q", "--hard", "HEAD~1")

	git(t, dir, "mv", "web/a.ts", "web/c.ts")
	want("renamed", nil, append(js, "  web/c.ts\n")...)
	git(t, dir, "reset", "-q", "--hard")

	// Go links through names, so what the file declared comes from git. A
	// package that lost a file is tested whole, even where only Two changed.
	os.Remove(filepath.Join(dir, "p/gone.go"))
	os.Remove(filepath.Join(dir, "old.md"))
	want("Go", nil, "p/gone.go (deleted or renamed)", "p/stay.go  uses Gone", "  go test ./p\n", "Deleted, not traced: old.md")

	// A file that's back isn't gone.
	write(t, dir, "p/gone.go", "package p\n\nfunc Gone() int { return 2 }\n")
	if out, _, _ := runCLI(t, "impact"); strings.Contains(out, "gone.go (deleted") {
		t.Errorf("gone.go is on disk:\n%s", out)
	}
}

// TestImpactRustInlineTests: tests inside a crate's own files count, the
// changed file's and those of the files it affects, and run with the
// crate's whole cargo test.
func TestImpactRustInlineTests(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "Cargo.toml", "[workspace]\nmembers = [\"crates/*\"]\n")
	write(t, dir, "crates/demo/Cargo.toml", "[package]\nname = \"demo\"\n")
	write(t, dir, "crates/demo/src/lib.rs", "pub mod parse;\npub mod user;\npub mod plain;\n")
	write(t, dir, "crates/demo/src/parse.rs", "pub fn parse() {}\n\n#[cfg(test)]\nmod tests {\n    #[test]\n    fn works() { super::parse(); }\n}\n")
	write(t, dir, "crates/demo/src/user.rs", "use crate::parse::parse;\n\n#[cfg(test)]\nmod tests { #[tokio::test]\n    async fn works() {}\n}\n")
	write(t, dir, "crates/demo/src/plain.rs", "use crate::parse::parse;\n// #[test]\n")
	write(t, dir, "crates/demo/tests/whole.rs", "use demo::parse::parse;\n")
	chdir(t, dir)

	out, errOut, code := runCLI(t, "impact", "crates/demo/src/parse.rs", "--json")
	var res impactResult
	if code != 0 || json.Unmarshal([]byte(out), &res) != nil {
		t.Fatalf("exit %d: %s %s", code, errOut, out)
	}
	if want := []string{"crates/demo/src/parse.rs", "crates/demo/src/user.rs", "crates/demo/tests/whole.rs"}; !reflect.DeepEqual(res.Tests, want) {
		t.Errorf("tests: %v, want %v", res.Tests, want)
	}
	if want := []testCmd{{Dir: "crates/demo", Argv: []string{"cargo", "test"}}}; !reflect.DeepEqual(res.TestCommands, want) {
		t.Errorf("test commands: %+v", res.TestCommands)
	}
	text, _, _ := runCLI(t, "impact", "crates/demo/src/parse.rs")
	if !strings.HasSuffix(text, "Tests: 3 files\n  in crates/demo/:\n    cargo test\n") {
		t.Errorf("the command covers every test, so none should be listed:\n%s", text)
	}
}
