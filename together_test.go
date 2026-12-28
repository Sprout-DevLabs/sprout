package main

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

// TestChangedTogether: impact and context name the files that history says
// change with a file, when there's enough of it, and not the ones already in
// the change, generated, deleted since, or only swept up in the same commit.
func TestChangedTogether(t *testing.T) {
	dir := impactRepo(t)
	chdir(t, dir)
	commit := func(n int, files ...string) {
		t.Helper()
		for _, f := range files {
			write(t, dir, f, fmt.Sprintf("-- %d\n", n))
		}
		git(t, dir, "add", "-A")
		git(t, dir, "commit", "-q", "-m", "change")
	}
	src := func(n int) {
		write(t, dir, "a/a.go", fmt.Sprintf("package a\n\nfunc Hello() string { return \"%d\" }\n", n))
	}
	for i := 0; i < 3; i++ {
		src(i)
		commit(i, "db/schema a.sql", "go.sum", "CHANGES.rst", "old.sql", fmt.Sprintf("once%d.sql", i))
	}
	src(3)
	git(t, dir, "rm", "-q", "old.sql")
	commit(3, "db/schema a.sql")
	many := []string{"twice.sql"}
	for i := 0; i < 20; i++ {
		many = append(many, fmt.Sprintf("many/%d.txt", i))
	}
	for i := 4; i < 9; i++ { // sweeping commits count for nothing
		src(i)
		commit(i, many...)
	}

	want := []togetherHit{{Path: "db/schema a.sql", With: "a/a.go", Commits: 4, Of: 5}} // the first commit too
	for _, cmd := range []string{"impact", "context"} {
		out, _, _ := runCLI(t, cmd, "a/a.go", "--json")
		var res struct{ ChangedTogether []togetherHit }
		if err := json.Unmarshal([]byte(out), &res); err != nil || !reflect.DeepEqual(res.ChangedTogether, want) {
			t.Errorf("%s --json: %+v, want %+v (%v)", cmd, res.ChangedTogether, want, err)
		}
	}
	if out, _, _ := runCLI(t, "impact", "a/a.go"); !strings.Contains(out, "\n  db/schema a.sql  in 4 of 5 commits to a/a.go\n") {
		t.Errorf("impact:\n%s", out)
	}
	if out, _, _ := runCLI(t, "context", "a/a.go"); !strings.Contains(out, "db/schema a.sql — in 4 of its 5 commits\n") {
		t.Errorf("context:\n%s", out)
	}
	// It works from a file that isn't source code, and stops once both changed.
	if out, _, _ := runCLI(t, "impact", "db/schema a.sql"); !strings.Contains(out, "  a/a.go  in 4 of 4 commits to db/schema a.sql\n") {
		t.Errorf("impact of a .sql file:\n%s", out)
	}
	for _, args := range [][]string{{"a/a.go", "db/schema a.sql"}, {"a/a.go", "--symbol", "Hello"}, {"c/c.go"}} {
		if out, _, _ := runCLI(t, append([]string{"impact"}, args...)...); strings.Contains(out, "same commits") {
			t.Errorf("impact %v:\n%s", args, out)
		}
	}
}
