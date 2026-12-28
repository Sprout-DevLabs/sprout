package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// mcpSession sends requests to the server and returns responses by id.
func mcpSession(t *testing.T, root string, reqs ...string) map[float64]map[string]any {
	t.Helper()
	var out, errOut bytes.Buffer
	if code := serveMCP([]string{root}, strings.NewReader(strings.Join(reqs, "\n")), &out, &errOut); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	resps := map[float64]map[string]any{}
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		var r map[string]any
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatalf("bad response %q: %v", line, err)
		}
		id, _ := r["id"].(float64)
		resps[id] = r
	}
	return resps
}

func toolText(t *testing.T, r map[string]any) (string, bool) {
	t.Helper()
	res, ok := r["result"].(map[string]any)
	if !ok {
		t.Fatalf("no result in %v", r)
	}
	content := res["content"].([]any)[0].(map[string]any)
	return content["text"].(string), res["isError"].(bool)
}

func TestMCPHandshakeAndTools(t *testing.T) {
	dir := setupTestDir(t)
	resps := mcpSession(t, dir,
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{}}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"project_map","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"tree","arguments":{"path":"src"}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"nope"}`,
	)
	if len(resps) != 5 {
		t.Errorf("notifications must not be answered; got %d responses", len(resps))
	}
	if v := resps[1]["result"].(map[string]any)["protocolVersion"]; v != "2025-06-18" {
		t.Errorf("protocolVersion = %v", v)
	}
	if ins, _ := resps[1]["result"].(map[string]any)["instructions"].(string); !strings.Contains(ins, "impact") {
		t.Errorf("initialize should tell agents when to use the graph tools: %q", ins)
	}
	if n := len(resps[2]["result"].(map[string]any)["tools"].([]any)); n != 8 {
		t.Errorf("tools/list returned %d tools", n)
	}
	if text, isErr := toolText(t, resps[3]); isErr || !strings.Contains(text, "## structure") {
		t.Errorf("project_map failed: %s", text)
	}
	text, isErr := toolText(t, resps[4])
	if isErr || !strings.HasPrefix(text, "src\n") || !strings.Contains(text, "main.go") {
		t.Errorf("tree on subdir: %q", text)
	}
	if strings.Contains(text, dir) {
		t.Errorf("absolute root path leaked into tool output: %q", text)
	}
	if resps[5]["error"].(map[string]any)["code"].(float64) != -32601 {
		t.Errorf("unknown method: %v", resps[5])
	}
}

func TestMCPConfinesPaths(t *testing.T) {
	dir := setupTestDir(t)
	outside := t.TempDir()
	if runtime.GOOS != "windows" {
		if err := os.Symlink(outside, filepath.Join(dir, "escape")); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []string{"..", "../..", "src/../..", outside, "escape", "--all"} {
		if p == "escape" && runtime.GOOS == "windows" {
			continue
		}
		arg, _ := json.Marshal(map[string]string{"path": p})
		resps := mcpSession(t, dir, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"tree","arguments":`+string(arg)+`}}`)
		if text, isErr := toolText(t, resps[1]); !isErr {
			t.Errorf("path %q escaped the root:\n%s", p, text)
		}
	}
}

func TestMCPDiffRejectsInjection(t *testing.T) {
	dir := setupGitRepo(t)
	resps := mcpSession(t, dir, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"diff_tree","arguments":{"rev":"--output=pwned"}}}`)
	if _, isErr := toolText(t, resps[1]); !isErr {
		t.Error("option-like rev must be rejected")
	}
	if _, err := os.Stat(filepath.Join(dir, "pwned")); err == nil {
		t.Error("git wrote a file from an injected option")
	}
}

func TestMCPGraphTools(t *testing.T) {
	dir := impactRepo(t)
	write(t, dir, "web/x.ts", "export const x = 3;\n")
	resps := mcpSession(t, dir,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"dependents","arguments":{"file":"a/a.go","depth":2}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"deps","arguments":{"file":"web/y.ts"}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"impact","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"impact","arguments":{"files":["a/a.go"]}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"impact","arguments":{"files":["a/a.go"],"symbol":"Hello"}}}`,
		`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"impact","arguments":{"file":"a/a.go","symbol":"Hello"}}}`,
	)
	for id, want := range map[float64][]string{
		1: {"3 files (1 test) depend on a/a.go", "c/c.go       via b/b.go · uses b.B"},
		2: {"web/y.ts depends on 1 file", "web/x.ts  imports ./x.js"},
		3: {"(uncommitted changes)", "web/x.ts", "web/y.ts  imports ./x.js"},
		4: {"Affected: 2 files, 1 directly", "go test ./b"},
		5: {"Affected: 2 files, 1 directly", "b/b.go  uses Hello"},
		6: {"Affected: 2 files, 1 directly", "b/b.go  uses Hello"},
	} {
		text, isErr := toolText(t, resps[id])
		if isErr {
			t.Errorf("call %v failed: %s", id, text)
		}
		for _, w := range want {
			if !strings.Contains(text, w) {
				t.Errorf("call %v: missing %q in:\n%s", id, w, text)
			}
		}
		if strings.Contains(text, dir) {
			t.Errorf("call %v leaked the absolute root: %s", id, text)
		}
	}
}

func TestMCPGraphToolsConfineFiles(t *testing.T) {
	dir := impactRepo(t)
	outside := filepath.Join(t.TempDir(), "x.go")
	os.WriteFile(outside, []byte("package x\n"), 0o644)
	for _, call := range []string{
		`{"name":"dependents","arguments":{"file":"../x.go"}}`,
		`{"name":"deps","arguments":{"file":"` + filepath.ToSlash(outside) + `"}}`,
		`{"name":"deps","arguments":{"file":"--json"}}`,
		`{"name":"deps","arguments":{}}`,
		`{"name":"impact","arguments":{"files":["../../etc/passwd"]}}`,
		`{"name":"impact","arguments":{"file":"../../etc/passwd"}}`,
		`{"name":"impact","arguments":{"rev":"--output=pwned"}}`,
		`{"name":"impact","arguments":{"commit":"-x"}}`,
	} {
		resps := mcpSession(t, dir, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":`+call+`}`)
		if text, isErr := toolText(t, resps[1]); !isErr {
			t.Errorf("%s should fail:\n%s", call, text)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "pwned")); err == nil {
		t.Error("git wrote a file from an injected option")
	}
}

// Agents get errors they can act on: paths relative to the project, the
// tool to call instead, and no server paths, except where a file can't be
// found: then the folder being served, since a wrong root is the usual cause
// and the client named that folder itself.
func TestMCPErrorsForAgents(t *testing.T) {
	dir := impactRepo(t)
	call := func(args string) (string, bool) {
		resps := mcpSession(t, dir, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":`+args+`}`)
		return toolText(t, resps[1])
	}
	resolved, _ := filepath.EvalSymlinks(dir)
	for _, c := range []struct{ args, want string }{
		{`{"name":"deps","arguments":{"file":"a"}}`, "a is a folder; deps needs a file (for where to start in a folder, call reading_order)"},
		{`{"name":"impact","arguments":{"symbol":"Hello"}}`, `symbol needs files with exactly one source file`},
		{`{"name":"context","arguments":{"file":"."}}`, "reading_order"},
		{`{"name":"project_map","arguments":{"budget":0}}`, "budget must be at least 1"},
		{`{"name":"context","arguments":{"file":"a/a.go","budget":-5}}`, "budget must be at least 1"},
	} {
		text, isErr := call(c.args)
		if !isErr || !strings.Contains(text, c.want) || strings.Contains(text, dir) || strings.Contains(text, resolved) || strings.Contains(text, "sprout ") {
			t.Errorf("%s: %q", c.args, text)
		}
	}
	if text, isErr := call(`{"name":"deps","arguments":{"file":"missing.go"}}`); !isErr ||
		!strings.Contains(text, `"missing.go" isn't in `+resolved) || !strings.Contains(text, "pass root") {
		t.Errorf("a missing file should name the folder being served: %q", text)
	}
	if text, isErr := call(`{"name":"project_map","arguments":{"budget":300}}`); isErr {
		t.Errorf("a valid budget failed: %s", text)
	}
}

// mcpRun runs a session started with args (none: "sprout mcp" in the
// current folder) and returns every line it wrote.
func mcpRun(t *testing.T, args []string, reqs ...string) string {
	t.Helper()
	var out, errOut bytes.Buffer
	if code := serveMCP(args, strings.NewReader(strings.Join(reqs, "\n")), &out, &errOut); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	return out.String()
}

// Started without a path, the server asks a client that supports MCP roots
// which folder is open, and serves that.
func TestMCPRootsFromClient(t *testing.T) {
	started, open := t.TempDir(), t.TempDir()
	write(t, open, "only_in_open.txt", "x")
	chdir(t, started)
	uri := "file://" + filepath.ToSlash(open)
	if !strings.HasPrefix(uri, "file:///") {
		uri = "file:///" + filepath.ToSlash(open) // Windows: C:/…
	}
	out := mcpRun(t, nil,
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{"roots":{"listChanged":true}}}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":"roots-1","result":{"roots":[{"uri":"`+uri+`","name":"open"}]}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"tree","arguments":{}}}`,
	)
	if !strings.Contains(out, `"method":"roots/list"`) || !strings.Contains(out, "only_in_open.txt") {
		t.Fatalf("roots not used:\n%s", out)
	}

	// A root given on the command line wins: the client isn't asked.
	if out := mcpRun(t, []string{started},
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"capabilities":{"roots":{}}}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
	); strings.Contains(out, "roots/list") {
		t.Fatalf("asked for roots despite an explicit root:\n%s", out)
	}
}

// Started in the home folder (as desktop apps may do) with nothing better
// to go on, tools refuse instead of walking the whole home folder.
func TestMCPRefusesHomeFolder(t *testing.T) {
	home := t.TempDir()
	write(t, home, "main.go", "package main\n")
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	chdir(t, home)
	call := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"project_map","arguments":{}}}`
	if out := mcpRun(t, nil, call); !strings.Contains(out, "won't map it") || !strings.Contains(out, `"isError":true`) {
		t.Fatalf("home folder mapped without a word:\n%s", out)
	}
	if strings.Contains(mcpRun(t, nil, call), home) {
		t.Fatal("the refusal reveals the home path")
	}
	// Asked for explicitly, it's served.
	if out := mcpRun(t, []string{home}, call); strings.Contains(out, `"isError":true`) {
		t.Fatalf("explicit home refused:\n%s", out)
	}
}

// A map over its budget says so to the agent, not only to stderr.
func TestMCPBudgetNote(t *testing.T) {
	dir := impactRepo(t)
	resps := mcpSession(t, dir, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"project_map","arguments":{"budget":5}}}`)
	if text, isErr := toolText(t, resps[1]); isErr || !strings.Contains(text, "Note: the smallest map of this project is about") || strings.Contains(text, dir) {
		t.Errorf("budget note missing:\n%s", text)
	}
}

// --print-config prints valid setup for each client, with sprout's path.
func TestMCPPrintConfig(t *testing.T) {
	for client, key := range map[string]string{"cursor": "mcpServers", "vscode": "servers", "claude-desktop": "mcpServers", "windsurf": "mcpServers", "zed": "context_servers"} {
		var out, errOut bytes.Buffer
		if code := serveMCP([]string{"--print-config", client}, strings.NewReader(""), &out, &errOut); code != 0 {
			t.Fatalf("%s: exit %d: %s", client, code, errOut.String())
		}
		var cfg map[string]map[string]struct {
			Command string   `json:"command"`
			Args    []string `json:"args"`
		}
		if err := json.Unmarshal(out.Bytes(), &cfg); err != nil {
			t.Fatalf("%s: not JSON: %v\n%s", client, err, out.String())
		}
		s := cfg[key]["sprout"]
		if s.Command == "" || len(s.Args) != 2 || s.Args[0] != "mcp" || !strings.Contains(errOut.String(), "Put this in") {
			t.Errorf("%s: %+v", client, s)
		}
	}
	var out, errOut bytes.Buffer
	serveMCP([]string{"--print-config", "claude-code"}, strings.NewReader(""), &out, &errOut)
	if !strings.HasPrefix(out.String(), "claude mcp add sprout -- ") {
		t.Errorf("claude-code: %q", out.String())
	}
	if code := serveMCP([]string{"--print-config", "unknown-client"}, strings.NewReader(""), &out, &errOut); code != 2 {
		t.Errorf("unknown client: exit %d", code)
	}
}

// A tool call that arrives before the client says which folder is open
// waits for the answer, instead of running on the wrong folder.
func TestMCPCallWaitsForRoots(t *testing.T) {
	started, open := t.TempDir(), t.TempDir()
	write(t, open, "only_in_open.txt", "x")
	chdir(t, started)
	uri := "file://" + filepath.ToSlash(open)
	if !strings.HasPrefix(uri, "file:///") {
		uri = "file:///" + filepath.ToSlash(open)
	}
	out := mcpRun(t, nil,
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"capabilities":{"roots":{}}}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"tree","arguments":{}}}`, // before the answer
		`{"jsonrpc":"2.0","id":"roots-1","result":{"roots":[{"uri":"`+uri+`"}]}}`,
	)
	if !strings.Contains(out, "only_in_open.txt") {
		t.Fatalf("the early call didn't wait for the open folder:\n%s", out)
	}
}

// Notes over MCP name the tool's arguments, not the CLI's flags.
func TestMCPArgumentNames(t *testing.T) {
	dir := impactRepo(t)
	resps := mcpSession(t, dir, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"project_map","arguments":{"budget":5}}}`)
	if text, _ := toolText(t, resps[1]); strings.Contains(text, "--budget") || !strings.Contains(text, "over budget 5") {
		t.Errorf("CLI flag names reached the agent:\n%s", text)
	}
}

// --print-config names the sprout that's running, not another one on PATH.
func TestMCPPrintConfigRunningBinary(t *testing.T) {
	var out, errOut bytes.Buffer
	serveMCP([]string{"--print-config", "claude-desktop"}, strings.NewReader(""), &out, &errOut)
	self, _ := os.Executable()
	self, _ = filepath.EvalSymlinks(self)
	if !strings.Contains(out.String(), strings.ReplaceAll(self, `\`, `\\`)) {
		t.Errorf("config doesn't name the running binary %s:\n%s", self, out.String())
	}
}

// fileURI is dir as a file:// URI, as MCP clients send roots.
func fileURI(dir string) string {
	if p := filepath.ToSlash(dir); strings.HasPrefix(p, "/") {
		return "file://" + p
	} else {
		return "file:///" + p // Windows: C:/…
	}
}

// rootsSession starts "sprout mcp" with args, as a client that supports
// roots and is open in the given folders, then sends the calls.
func rootsSession(t *testing.T, args []string, open []string, calls ...string) string {
	t.Helper()
	var roots []string
	for _, dir := range open {
		roots = append(roots, `{"uri":"`+fileURI(dir)+`"}`)
	}
	return mcpRun(t, args, append([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{"roots":{"listChanged":true}}}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":"roots-1","result":{"roots":[` + strings.Join(roots, ",") + `]}}`,
	}, calls...)...)
}

// A client open in the home folder or the filesystem root names no project:
// tools refuse it, as they would if the server had started there, rather
// than map it or fall back to the folder the server started in. A project
// folder listed next to it wins.
func TestMCPRefusesHomeFolderFromClient(t *testing.T) {
	home, started, project := t.TempDir(), t.TempDir(), t.TempDir()
	write(t, home, "secret.txt", "x")
	write(t, started, "started.txt", "x")
	write(t, project, "in_project.txt", "x")
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	chdir(t, started)
	tree := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"tree","arguments":{}}}`
	for _, open := range []string{home, string(filepath.Separator)} {
		out := rootsSession(t, nil, []string{open}, tree)
		if !strings.Contains(out, "won't map it") || !strings.Contains(out, `"isError":true`) ||
			strings.Contains(out, "secret.txt") || strings.Contains(out, "started.txt") {
			t.Errorf("client open in %s: not refused:\n%s", open, out)
		}
	}
	if out := rootsSession(t, nil, []string{home, project}, tree); !strings.Contains(out, "in_project.txt") {
		t.Errorf("the project folder after the home folder wasn't used:\n%s", out)
	}
	// Given on the command line, the home folder is served whatever the client says.
	if out := rootsSession(t, []string{home}, []string{home}, tree); !strings.Contains(out, "secret.txt") {
		t.Errorf("explicit home refused:\n%s", out)
	}
}

// A call can name its own project with root, whatever folder the server is
// on, including when that folder is refused. Bad roots are refused.
func TestMCPRootArgument(t *testing.T) {
	project := impactRepo(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	chdir(t, home)
	call := func(args string) (string, bool) {
		out := mcpRun(t, nil, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"dependents","arguments":`+args+`}}`)
		var r map[string]any
		if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &r); err != nil {
			t.Fatalf("bad response %q: %v", out, err)
		}
		return toolText(t, r)
	}
	rootJSON, _ := json.Marshal(project)
	if text, isErr := call(`{"file":"a/a.go","root":` + string(rootJSON) + `}`); isErr || !strings.Contains(text, "b/b.go") {
		t.Errorf("root argument not used: %q", text)
	}
	if text, isErr := call(`{"file":"a/a.go"}`); !isErr || !strings.Contains(text, "won't map it") {
		t.Errorf("without root, the home folder should be refused: %q", text)
	}
	// root is untrusted input: only project folders, never hidden ones.
	notProject := t.TempDir()
	write(t, notProject, "a/a.go", "package a\n")
	hidden := filepath.Join(t.TempDir(), ".secrets")
	write(t, hidden, "go.mod", "module x\n")
	write(t, hidden, "a/a.go", "package a\n")
	quote := func(p string) string { b, _ := json.Marshal(p); return string(b) }
	for _, bad := range []string{quote(home), `"~"`, `"/"`, `"relative/dir"`, `"/no/such/folder/anywhere"`, quote(notProject), quote(hidden)} {
		if text, isErr := call(`{"file":"a/a.go","root":` + bad + `}`); !isErr || !strings.Contains(text, "root") {
			t.Errorf("root %s should be refused: %q", bad, text)
		}
	}
	// A root given on the command line bounds root: inside it, fine; outside, refused.
	outer := t.TempDir()
	inner := filepath.Join(outer, "inner")
	write(t, inner, "go.mod", "module inner\n")
	write(t, inner, "x.txt", "x")
	tree := func(serverRoot, root string) (string, bool) {
		resps := mcpSession(t, serverRoot, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"tree","arguments":{"root":`+quote(root)+`}}}`)
		return toolText(t, resps[1])
	}
	if text, isErr := tree(outer, inner); isErr || !strings.Contains(text, "x.txt") {
		t.Errorf("root inside the command-line root refused: %q", text)
	}
	if text, isErr := tree(inner, project); !isErr || !strings.Contains(text, "outside") {
		t.Errorf("root outside the command-line root allowed: %q", text)
	}
	// Every tool says it takes root.
	resps := mcpSession(t, project, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	for _, tool := range resps[1]["result"].(map[string]any)["tools"].([]any) {
		props := tool.(map[string]any)["inputSchema"].(map[string]any)["properties"].(map[string]any)
		if _, ok := props["root"]; !ok {
			t.Errorf("%s has no root argument", tool.(map[string]any)["name"])
		}
	}
}

// When the client's open folder changes, the server follows it; a root
// given on the command line stays put.
func TestMCPFollowsRootChange(t *testing.T) {
	first, second := t.TempDir(), t.TempDir()
	write(t, first, "in_first.txt", "x")
	write(t, second, "in_second.txt", "x")
	chdir(t, t.TempDir())
	changed := []string{
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"tree","arguments":{}}}`,
		`{"jsonrpc":"2.0","method":"notifications/roots/list_changed"}`,
		`{"jsonrpc":"2.0","id":"roots-2","result":{"roots":[{"uri":"` + fileURI(second) + `"}]}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"tree","arguments":{}}}`,
	}
	out := rootsSession(t, nil, []string{first}, changed...)
	lines := strings.Split(strings.TrimSpace(out), "\n")
	var two, three string
	for _, l := range lines {
		switch {
		case strings.Contains(l, `"id":2,`):
			two = l
		case strings.Contains(l, `"id":3,`):
			three = l
		}
	}
	if !strings.Contains(two, "in_first.txt") || !strings.Contains(three, "in_second.txt") {
		t.Errorf("didn't follow the change:\n%s", out)
	}
	if out := rootsSession(t, []string{first}, []string{second}, changed...); strings.Contains(out, "in_second.txt") || strings.Contains(out, "roots/list") {
		t.Errorf("a command-line root moved:\n%s", out)
	}
}

// New clients use a fixed project, including paths that need escaping.
func TestMCPPrintConfigProjects(t *testing.T) {
	for _, project := range []string{".", filepath.Join("project with spaces", `quoted"name`, `back\slash`, "café")} {
		root, err := filepath.Abs(project)
		if err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct{ client, key, where string }{
			{"windsurf", "mcpServers", "~/.codeium/windsurf/mcp_config.json"},
			{"zed", "context_servers", "settings.json"},
			{"codex", "", "~/.codex/config.toml"},
		} {
			t.Run(tc.client+"/"+project, func(t *testing.T) {
				var out, errOut bytes.Buffer
				args := []string{"--print-config", tc.client}
				if project != "." {
					args = append(args, project)
				}
				if code := serveMCP(args, strings.NewReader(""), &out, &errOut); code != 0 {
					t.Fatalf("exit %d: %s", code, errOut.String())
				}
				var command string
				var mcpArgs []string
				if tc.client == "codex" {
					lines := strings.Split(strings.TrimSpace(out.String()), "\n")
					if len(lines) != 3 || lines[0] != "[mcp_servers.sprout]" || !strings.HasPrefix(lines[1], "command = ") || !strings.HasPrefix(lines[2], "args = ") {
						t.Fatalf("not the expected TOML table:\n%s", out.String())
					}
					// These TOML basic strings and arrays are also valid JSON.
					if err := json.Unmarshal([]byte(strings.TrimPrefix(lines[1], "command = ")), &command); err != nil {
						t.Fatal(err)
					}
					if err := json.Unmarshal([]byte(strings.TrimPrefix(lines[2], "args = ")), &mcpArgs); err != nil {
						t.Fatal(err)
					}
				} else {
					var cfg map[string]map[string]struct {
						Command string   `json:"command"`
						Args    []string `json:"args"`
					}
					if err := json.Unmarshal(out.Bytes(), &cfg); err != nil {
						t.Fatal(err)
					}
					command, mcpArgs = cfg[tc.key]["sprout"].Command, cfg[tc.key]["sprout"].Args
				}
				if command != runningSprout() || !filepath.IsAbs(command) || len(mcpArgs) != 2 || mcpArgs[0] != "mcp" || mcpArgs[1] != root {
					t.Errorf("command %q, args %q; want %q mcp %q", command, mcpArgs, runningSprout(), root)
				}
				if !strings.Contains(errOut.String(), tc.where) {
					t.Errorf("missing config location %q: %s", tc.where, errOut.String())
				}
			})
		}
	}
}

func TestMCPPrintConfigClientList(t *testing.T) {
	for _, args := range [][]string{{"--help"}, {"--print-config"}, {"--print-config", "unknown-client"}} {
		var out, errOut bytes.Buffer
		code := serveMCP(args, strings.NewReader(""), &out, &errOut)
		wantCode, text := 2, errOut.String()
		if args[0] == "--help" {
			wantCode, text = 0, out.String()
		}
		if code != wantCode {
			t.Errorf("%v: exit %d, want %d", args, code, wantCode)
		}
		for _, client := range []string{"windsurf", "zed", "codex"} {
			if !strings.Contains(text, client) {
				t.Errorf("%v: missing %s in %q", args, client, text)
			}
		}
	}
}

// Agents name files by their full path: fine inside the project, refused
// outside it, with the same answer whether or not the file exists.
func TestMCPAbsolutePaths(t *testing.T) {
	dir, outside := impactRepo(t), t.TempDir()
	write(t, outside, "real.go", "package x\n")
	os.Symlink(outside, filepath.Join(dir, "out"))
	call := func(tool, key, p string) (string, bool) {
		val, _ := json.Marshal(p)
		args := string(val)
		if key == "files" {
			args = "[" + args + "]"
		}
		resps := mcpSession(t, dir, fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":%q,"arguments":{%q:%s}}}`, tool, key, args))
		return toolText(t, resps[1])
	}
	a := filepath.Join(dir, "a", "a.go")
	for tool, key := range map[string]string{"dependents": "file", "impact": "files"} {
		if text, isErr := call(tool, key, a); isErr || !strings.Contains(text, "b/b.go") {
			t.Errorf("%s of an absolute path: %q", tool, text)
		}
	}
	if text, isErr := call("tree", "path", filepath.Join(dir, "a")); isErr || !strings.HasPrefix(text, "a") || strings.Contains(text, filepath.Base(dir)) {
		t.Errorf("tree of an absolute path: %q", text)
	}
	for _, p := range []string{filepath.Join(outside, "real.go"), filepath.Join(outside, "no.go"), filepath.Join(dir, "out", "real.go")} {
		if text, isErr := call("dependents", "file", p); !isErr || !strings.Contains(text, "isn't in the project folder being served") {
			t.Errorf("%s should be refused: %q", p, text)
		}
	}
}

// A git worktree in a hidden folder, where Claude Code keeps its own, is
// the project it was made from. One only claiming to be is still hidden.
func TestMCPWorktreeRoot(t *testing.T) {
	dir := impactRepo(t)
	dir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	wt := filepath.Join(dir, ".claude", "worktrees", "one")
	git(t, dir, "worktree", "add", "-q", wt)
	if err := projectDirCheck(wt, wt); err != nil {
		t.Errorf("a worktree should be served: %v", err)
	}
	elsewhere := filepath.Join(t.TempDir(), ".agent", "two")
	git(t, dir, "worktree", "add", "-q", elsewhere)
	if elsewhere, err = filepath.EvalSymlinks(elsewhere); err != nil {
		t.Fatal(err)
	}
	if err := projectDirCheck(elsewhere, elsewhere); err != nil {
		t.Errorf("a worktree outside its repository should be served: %v", err)
	}

	data, _ := os.ReadFile(filepath.Join(wt, ".git"))
	fake := filepath.Join(dir, ".secrets")
	write(t, fake, ".git", string(data))
	clone := filepath.Join(dir, ".cache", "clone")
	git(t, dir, "clone", "-q", dir, clone)
	inClone := filepath.Join(dir, ".cache", "wt")
	git(t, clone, "worktree", "add", "-q", inClone)
	for _, bad := range []string{fake, clone, inClone} {
		if err := projectDirCheck(bad, bad); err == nil || !strings.Contains(err.Error(), "hidden") {
			t.Errorf("%s should be refused as hidden: %v", bad, err)
		}
	}
}

// Looking at a network path signs in to its host, so agents can't name one.
func TestMCPNetworkPaths(t *testing.T) {
	for _, c := range []struct {
		volume, root string
		want         bool
	}{
		{`\\evil\share`, `C:`, true}, {`//evil/share`, `C:`, true}, {`\\?\UNC\evil\share`, `C:`, true},
		{`\\work\src`, `\\WORK\src`, false}, {`D:`, `C:`, false}, {``, ``, false},
	} {
		if got := otherHost(c.volume, c.root); got != c.want {
			t.Errorf("otherHost(%q, %q) = %v", c.volume, c.root, got)
		}
	}
	if runtime.GOOS == "windows" {
		s := &mcpConn{root: `C:\project`}
		if _, err := s.callRootDir(`\\evil.invalid\share`); err == nil || !strings.Contains(err.Error(), "network share") {
			t.Errorf("a network root should be refused: %v", err)
		}
	}
}

// Agents have arguments, not flags: what a tool suggests has to be a call
// they can make.
func TestMCPSuggestsCalls(t *testing.T) {
	dir := impactRepo(t)
	git(t, dir, "branch", "-M", "main")
	dir, err := resolveRoot(dir) // as serveMCP does: a temp folder can be a link
	if err != nil {
		t.Fatal(err)
	}
	tool := func(name string) mcpTool {
		return mcpTools[slices.IndexFunc(mcpTools, func(m mcpTool) bool { return m.Name == name })]
	}
	text, err := callTool(dir, tool("impact"), nil)
	if err != nil || strings.Contains(text, "--") || !strings.Contains(text, "impact with rev main...HEAD") || !strings.Contains(text, "impact with commit HEAD") {
		t.Errorf("impact with nothing changed: %v\n%s", err, text)
	}
	if _, err = callTool(dir, tool("deps"), json.RawMessage(`{"file": "README.md"}`)); err == nil || !strings.Contains(err.Error(), "call project_map") {
		t.Errorf("deps of a README: %v", err)
	}
}
