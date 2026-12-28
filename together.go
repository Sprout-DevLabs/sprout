package main

import (
	"fmt"
	"io"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
)

// Files that change together. Imports don't show that a schema and the code
// querying it, or a stylesheet and its markup, belong together; the commits
// that touched both do.

// togetherHit is a file that usually changed in the same commits as another.
type togetherHit struct {
	Path    string `json:"path"`
	With    string `json:"with"`    // the file it changes with
	Commits int    `json:"commits"` // how many commits changed both
	Of      int    `json:"of"`      // out of how many that changed With
}

// tools/history replays real histories to check these limits, and the rule
// that at least half the commits are shared: 69% of the files named were in
// the next commit too. Change one there as well.
const (
	togetherCommits = 1000 // how far back to look
	togetherMin     = 3    // commits two files must share
	togetherMax     = 5    // files to list
	sweepingCommit  = 20   // a commit touching more files says nothing about any two
)

// generatedFiles and changelogs change with everything.
var generatedFiles = map[string]bool{
	"package-lock.json": true, "yarn.lock": true, "pnpm-lock.yaml": true, "bun.lock": true, "bun.lockb": true,
	"go.sum": true, "Cargo.lock": true, "uv.lock": true, "poetry.lock": true, "Gemfile.lock": true, "composer.lock": true,
}

var changelog = regexp.MustCompile(`(?i)^(?:changelog|changes|history|news|releases)(?:\.\w+)?$`)

// changedTogether are the files under root, other than changed, that were in
// at least half the commits that touched one of them. It's empty outside a
// git repository and where history is too short to say.
func changedTogether(root string, changed []string) []togetherHit {
	repo, err := openRepo(root)
	if err != nil || len(changed) == 0 {
		return nil
	}
	out, err := repo.run("log", "-n", fmt.Sprint(togetherCommits), "--no-merges", "--no-renames", "--format=%x1e", "--name-only", "--relative", "-z", "--", ".")
	if err != nil {
		return nil // no commits yet
	}
	asked := map[string]bool{}
	for _, rel := range changed {
		asked[rel] = true
	}
	of, shared := map[string]int{}, map[[2]string]int{} // {changed file, other file}
	for _, commit := range strings.Split(out, "\x1e") {
		files := strings.FieldsFunc(commit, func(r rune) bool { return r == 0 || r == '\n' })
		if len(files) > sweepingCommit {
			continue
		}
		for _, a := range files {
			if !asked[a] {
				continue
			}
			of[a]++
			for _, b := range files {
				if !asked[b] {
					shared[[2]string{a, b}]++
				}
			}
		}
	}
	best := map[string]togetherHit{}
	for pair, n := range shared {
		h := togetherHit{Path: pair[1], With: pair[0], Commits: n, Of: of[pair[0]]}
		if n < togetherMin || n*2 < h.Of || generatedFiles[path.Base(h.Path)] || changelog.MatchString(path.Base(h.Path)) {
			continue
		}
		if old, ok := best[h.Path]; !ok || stronger(h, old) {
			best[h.Path] = h
		}
	}
	hits := make([]togetherHit, 0, len(best))
	for _, h := range best {
		if isFile(root, filepath.FromSlash(h.Path)) { // not deleted or renamed since
			hits = append(hits, h)
		}
	}
	sort.Slice(hits, func(i, j int) bool { return stronger(hits[i], hits[j]) })
	return slices.Clip(hits[:min(len(hits), togetherMax)])
}

// stronger orders hits by the share of commits, then their number, then name.
func stronger(a, b togetherHit) bool {
	if x, y := a.Commits*b.Of, b.Commits*a.Of; x != y {
		return x > y
	}
	if a.Commits != b.Commits {
		return a.Commits > b.Commits
	}
	if a.Path != b.Path {
		return a.Path < b.Path
	}
	return a.With < b.With
}

// printTogether lists hits under what a change could break.
func printTogether(w io.Writer, hits []togetherHit) {
	if len(hits) == 0 {
		return
	}
	fmt.Fprintf(w, "\nUsually changed in the same commits, but not in this change:\n")
	width := 0
	for _, h := range hits {
		width = max(width, len(h.Path))
	}
	for _, h := range hits {
		fmt.Fprintf(w, "  %-*s  in %d of %s to %s\n", min(width, 60), printable(h.Path), h.Commits, plural(h.Of, "commit"), printable(h.With))
	}
}
