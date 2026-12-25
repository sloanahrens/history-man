package cli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sloanahrens/history-man/internal/config"
	"github.com/sloanahrens/history-man/internal/eval"
	"github.com/sloanahrens/history-man/internal/query"
)

const ctxPatch = `diff --git a/internal/dolt/server.go b/internal/dolt/server.go
--- a/internal/dolt/server.go
+++ b/internal/dolt/server.go
@@ -1,2 +1,3 @@ func Push() error {
 	lock()
+	retry()
`

// runContext runs hm context --json with stdin as the patch.
func runContext(t *testing.T, patch string, args ...string) (int, query.ContextResult, string) {
	t.Helper()
	old := stdin
	stdin = strings.NewReader(patch)
	t.Cleanup(func() { stdin = old })
	var res query.ContextResult
	code, stderr := runJSON(t, &res, append([]string{"context"}, args...)...)
	return code, res, stderr
}

func TestContextCLIFromStdinPinsTheBranchBead(t *testing.T) {
	seeded(t)
	code, res, stderr := runContext(t, ctxPatch, "--diff", "-", "--branch", "polecat/rust/gt-1+ab12")
	if code != 0 || len(res.Hits) == 0 || res.Hits[0].ID != "gt-1" || res.Hits[0].Via != query.ViaRef {
		t.Fatalf("exit %d %+v %s", code, res, stderr)
	}
	if !res.Hits[0].Synthetic || res.Hits[0].Reranked {
		t.Fatalf("a pinned ref is synthetic, not reranked: %+v", res.Hits[0])
	}
	if res.Query.PatchID == "" || len(res.Query.Paths) != 1 || res.Query.Paths[0] != "internal/dolt/server.go" {
		t.Fatalf("query %+v", res.Query)
	}
}

func TestContextCLIFromFileWithBeadAndCaps(t *testing.T) {
	seeded(t)
	f := filepath.Join(t.TempDir(), "p.diff")
	if err := os.WriteFile(f, []byte(ctxPatch), 0o644); err != nil {
		t.Fatal(err)
	}
	code, res, stderr := runContext(t, "", "--diff", f, "--bead", "gt-3", "--limit", "1", "--max-chars", "5")
	if code != 0 || len(res.Hits) != 1 || res.Hits[0].ID != "gt-3" || len(res.Hits[0].Body) > 5+len("…") {
		t.Fatalf("exit %d %+v %s", code, res, stderr)
	}
}

// --range reads the change's commit messages, so a bead named only in a
// message is found.
func TestContextCLIRangeReadsCommitMessages(t *testing.T) {
	seeded(t)
	repo := t.TempDir()
	if err := os.WriteFile(filepath.Join(repo, "x"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitCommit(t, repo, "base")
	if err := os.WriteFile(filepath.Join(repo, "x"), []byte("y"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitCommit(t, repo, "dolt: retry the push lock\n\nFixes gt-2.")
	code, res, stderr := runContext(t, ctxPatch, "--diff", "-", "-C", repo, "--range", "HEAD~1..HEAD")
	if code != 0 || len(res.Query.Beads) != 1 || res.Query.Beads[0] != "gt-2" || !strings.Contains(res.Query.Text, "retry the push lock") {
		t.Fatalf("exit %d %+v %s", code, res.Query, stderr)
	}
	head := strings.TrimSpace(gitOut(t, repo, "rev-parse", "HEAD"))
	msgs, shas, err := rangeMessages(context.Background(), []string{"-C", repo}, "HEAD~1..HEAD")
	if err != nil || len(msgs) != 1 || len(shas) != 1 || shas[0] != head {
		t.Fatalf("range: messages %q shas %v (want [%s]) %v", msgs, shas, head, err)
	}
}

func TestContextCLIPriorFindingsFeedTheQuery(t *testing.T) {
	seeded(t)
	f := filepath.Join(t.TempDir(), "prior.json")
	if err := os.WriteFile(f, []byte(`[{"id":"abc","severity":"major","path":"x.go","line":3,"title":"orphan databases never cleaned"}]`), 0o644); err != nil {
		t.Fatal(err)
	}
	code, res, stderr := runContext(t, ctxPatch, "--diff", "-", "--prior-findings", f)
	if code != 0 || len(res.Query.FindingTitles) != 1 || !strings.Contains(res.Query.Text, "orphan databases never cleaned") {
		t.Fatalf("exit %d %+v %s", code, res.Query, stderr)
	}
}

func TestContextCLIExit2(t *testing.T) {
	seeded(t)
	bad := filepath.Join(t.TempDir(), "bad.json")
	if err := os.WriteFile(bad, []byte(`{not json`), 0o644); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		patch string
		args  []string
	}{
		"no --diff":            {ctxPatch, nil},
		"stray arg":            {ctxPatch, []string{"--diff", "-", "extra"}},
		"empty patch":          {"   \n", []string{"--diff", "-"}},
		"missing file":         {"", []string{"--diff", "/nonexistent/p.diff"}},
		"bad prior findings":   {ctxPatch, []string{"--diff", "-", "--prior-findings", bad}},
		"range without repo":   {ctxPatch, []string{"--diff", "-", "-C", t.TempDir(), "--range", "HEAD~1..HEAD"}},
		"-C without --range":   {ctxPatch, []string{"--diff", "-", "-C", t.TempDir()}},
		"empty range":          {ctxPatch, []string{"--diff", "-", "--range", "HEAD..HEAD"}},
		"limit below 1":        {ctxPatch, []string{"--diff", "-", "--limit", "0"}},
		"negative --max-chars": {ctxPatch, []string{"--diff", "-", "--max-chars", "-1"}},
	} {
		if code, _, _ := runContext(t, tc.patch, tc.args...); code != 2 {
			t.Fatalf("%s: exit %d, want 2", name, code)
		}
	}
}

func TestContextCLIUnreachableDBIsExit2(t *testing.T) {
	town(t, "postgres://hm:secret@127.0.0.1:1/hm?connect_timeout=2")
	if code, _, stderr := runContext(t, ctxPatch, "--diff", "-"); code != 2 || strings.Contains(stderr, "secret") {
		t.Fatalf("exit %d stderr %q", code, stderr)
	}
}

func TestContextCLITextOutput(t *testing.T) {
	seeded(t)
	old := stdin
	stdin = strings.NewReader(ctxPatch)
	t.Cleanup(func() { stdin = old })
	var out, errb bytes.Buffer
	if code := Run([]string{"context", "--diff", "-", "--bead", "gt-1"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	for _, want := range []string{"query: ", "paths: internal/dolt/server.go", "gt/gt-1", "[ref]"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("text output lacks %q:\n%s", want, out.String())
		}
	}
	// The first hit is a pinned ref, Reranked=false, but the call was not
	// degraded: the marker must not misfire on it.
	if strings.Contains(out.String(), degradedMarker) {
		t.Fatalf("marker on a full-path answer:\n%s", out.String())
	}
}

// The embed runs out context's own deadline: exit 3, like query and related.
func TestContextCLIBusyIsExit3(t *testing.T) {
	seeded(t)
	slowEmbedTown(t)
	if code, _, stderr := runContext(t, ctxPatch, "--diff", "-", "--deadline", "50ms"); code != 3 {
		t.Fatalf("exit %d, want 3; stderr %q", code, stderr)
	}
}

func TestContextCLIRangeMustNotLookLikeAnOption(t *testing.T) {
	seeded(t)
	if code, _, stderr := runContext(t, ctxPatch, "--diff", "-", "--range", "--output=/tmp/x..HEAD"); code != 2 || !strings.Contains(stderr, "not a range") {
		t.Fatalf("exit %d %s", code, stderr)
	}
}

// readChange reads a root's GitDir when set (the rig's bare repository, even
// when Path is a plain directory with no .git, as in the daemon pod), else
// its clone at Path.
func TestReadChangeReadsGitDirOrClone(t *testing.T) {
	work := t.TempDir()
	if err := os.WriteFile(filepath.Join(work, "x"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitCommit(t, work, "base")
	base := strings.TrimSpace(gitOut(t, work, "rev-parse", "HEAD"))
	if err := os.WriteFile(filepath.Join(work, "x"), []byte("y\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitCommit(t, work, "change x")
	head := strings.TrimSpace(gitOut(t, work, "rev-parse", "HEAD"))
	bare := filepath.Join(t.TempDir(), ".repo.git")
	gitOut(t, work, "clone", "--bare", "-q", work, bare)
	// A root without a GitDir reads its clone at Path as before.
	for _, tc := range []struct {
		name string
		root config.Root
	}{
		{"bare GitDir", config.Root{Name: "gt", Path: t.TempDir(), GitDir: bare}},
		{"empty GitDir", config.Root{Name: "gt", Path: work}},
	} {
		patch, msgs, shas, err := readChange([]config.Root{tc.root})(context.Background(), eval.Change{Rig: "gt", Range: base + ".." + head})
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if !strings.Contains(string(patch), "+y") {
			t.Fatalf("%s: patch %q lacks the change", tc.name, patch)
		}
		if len(msgs) != 1 || msgs[0] != "change x" || len(shas) != 1 || shas[0] != head {
			t.Fatalf("%s: messages %q shas %v; want change x [%s]", tc.name, msgs, shas, head)
		}
	}
}

// A root with no repository at its GitDir fails before git runs, naming the
// rig and the path, with none of git's usage text.
func TestReadChangeMissingGitDir(t *testing.T) {
	missing := filepath.Join(t.TempDir(), ".repo.git")
	roots := []config.Root{{Name: "gt", Path: t.TempDir(), GitDir: missing}}
	_, _, _, err := readChange(roots)(context.Background(), eval.Change{Rig: "gt", Range: "HEAD~1..HEAD"})
	if err == nil {
		t.Fatal("want an error")
	}
	if !strings.Contains(err.Error(), "gt") || !strings.Contains(err.Error(), missing) {
		t.Fatalf("error %q does not name the rig and %s", err, missing)
	}
	if strings.Contains(err.Error(), "usage:") {
		t.Fatalf("error carries git usage text: %q", err)
	}
}
