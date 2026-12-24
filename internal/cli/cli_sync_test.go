package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sloanahrens/history-man/internal/store"
	"github.com/sloanahrens/history-man/internal/store/testdb"
	hmsync "github.com/sloanahrens/history-man/internal/sync"
)

// town builds a one-rig town ("gt") with a docs file committed to its
// clone and a fake bd, and a config pointing hm at dsn with stub providers.
// Nothing reads the real town.
func town(t *testing.T, dsn string) (bdDir, rigRoot string) {
	t.Helper()
	dir := t.TempDir()
	rigRoot = filepath.Join(dir, "gt", "mayor", "rig")
	bdDir = t.TempDir()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.MkdirAll(filepath.Join(rigRoot, "docs"), 0o755))
	must(os.WriteFile(filepath.Join(dir, "rigs.json"), []byte(`{"rigs":{"gt":{}}}`), 0o644))
	must(os.WriteFile(filepath.Join(rigRoot, "docs", "a.md"), []byte("# A\n\n## S\n\ntext\n"), 0o644))
	gitCommit(t, rigRoot, "add a (gt-1)")
	must(os.WriteFile(filepath.Join(bdDir, "list.json"), []byte(`[{"id":"gt-1","updated_at":"2026-09-10T10:00:00Z"}]`), 0o644))
	must(os.WriteFile(filepath.Join(bdDir, "show_gt-1.json"), []byte(`[{"id":"gt-1","title":"Dolt hang","status":"open","issue_type":"bug","priority":1,"description":"push hung","updated_at":"2026-09-10T10:00:00Z"}]`), 0o644))
	cfg := map[string]any{
		"database_url": dsn, "town_root": dir, "extra_repos": []string{},
		"embed":  map[string]any{"provider": "stub", "model": "stub", "dim": 8},
		"rerank": map[string]any{"provider": "stub"},
		// Off by default: tests must not contend on a live GPU gate. Tests
		// that exercise the gate set slots themselves.
		"gate": map[string]any{"slots": 0},
	}
	b, _ := json.Marshal(cfg)
	cfgPath := filepath.Join(dir, "config.json")
	must(os.WriteFile(cfgPath, b, 0o644))
	wd, _ := os.Getwd()
	t.Setenv("HM_CONFIG", cfgPath)
	t.Setenv("HM_BD", filepath.Join(wd, "..", "source", "beads", "testdata", "fakebd"))
	t.Setenv("FAKEBD_DIR", bdDir)
	return bdDir, rigRoot
}

// gitCommit makes dir a repository (if it is not one) and commits all of it.
// origin follows each commit, as it would in a clone of the town's remote:
// hm reads a root through its origin refs, so a fixture repo without them is
// a rig hm cannot list.
func gitCommit(t *testing.T, dir, msg string) {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	for _, args := range [][]string{
		{"init", "-q"}, {"add", "-A"},
		{"-c", "user.name=T", "-c", "user.email=t@example.com", "commit", "-q", "-m", msg},
		{"update-ref", "refs/remotes/origin/main", "HEAD"},
		{"symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main"},
	} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
}

type syncOut struct {
	Rigs []struct {
		Rig, Source string
		Changed     int
		Error       string `json:"error"`
	} `json:"rigs"`
	Embedded     int `json:"embedded"`
	Changed      int `json:"changed"`
	EmbedFailed  int `json:"embed_failed"`
	ChunksOld    int `json:"chunks_old"`
	ChunksReused int `json:"chunks_reused"`
}

func runSync(t *testing.T, args ...string) (int, syncOut, string) {
	t.Helper()
	var out, errb bytes.Buffer
	code := Run(append([]string{"sync", "--json"}, args...), &out, &errb)
	var got syncOut
	if out.Len() > 0 {
		if err := json.Unmarshal(out.Bytes(), &got); err != nil {
			t.Fatalf("stdout is not the sync report: %v\n%s", err, out.String())
		}
	}
	return code, got, errb.String()
}

func TestSyncCLIIngestsBeadsDocsAndCommits(t *testing.T) {
	town(t, testdb.DSN(t))
	summary := filepath.Join(t.TempDir(), "summary")
	t.Setenv("HM_SUMMARY_FILE", summary)
	code, got, stderr := runSync(t)
	if code != 0 {
		t.Fatalf("exit %d, stderr %s", code, stderr)
	}
	if len(got.Rigs) != 4 || got.Rigs[0].Changed != 1 || got.Rigs[1].Changed != 1 || got.Rigs[2].Source != "commits" || got.Rigs[2].Changed != 1 || got.Rigs[3].Source != "verdicts" || got.Rigs[3].Error != "" || got.Embedded < 3 {
		t.Fatalf("%+v", got)
	}
	if line := readSummary(t, summary); line != summaryLine(got) {
		t.Fatalf("summary = %q; want %q", line, summaryLine(got))
	}
	if code, got, _ := runSync(t); code != 0 || got.Embedded != 0 {
		t.Fatalf("second sync: exit %d %+v", code, got)
	}
}

func TestSyncCLIExit2WhenBDFailsEverywhereButReportsDocs(t *testing.T) {
	bdDir, _ := town(t, testdb.DSN(t))
	summary := filepath.Join(t.TempDir(), "summary")
	t.Setenv("HM_SUMMARY_FILE", summary)
	os.WriteFile(filepath.Join(bdDir, "list.json"), []byte("not json"), 0o644)
	code, got, stderr := runSync(t)
	if code != 2 {
		t.Fatalf("exit %d; want 2 (stderr %s)", code, stderr)
	}
	if len(got.Rigs) != 4 || got.Rigs[0].Error == "" || got.Rigs[1].Changed != 1 || got.Rigs[2].Changed != 1 {
		t.Fatalf("report must still be printed: %+v", got)
	}
	if line := readSummary(t, summary); line != summaryLine(got) {
		t.Fatalf("failed run summary = %q; want %q", line, summaryLine(got))
	}
}

func TestSyncCLIExit2WhenAVanishedRootWouldEraseIt(t *testing.T) {
	_, rigRoot := town(t, testdb.DSN(t))
	if code, _, stderr := runSync(t, "--source", "docs"); code != 0 {
		t.Fatalf("first sync exit %d: %s", code, stderr)
	}
	os.RemoveAll(rigRoot)
	code, got, _ := runSync(t, "--source", "docs")
	if code != 2 || len(got.Rigs) != 1 || got.Rigs[0].Error == "" {
		t.Fatalf("exit %d %+v; want 2 with the rig error", code, got)
	}
}

func TestSyncCLIExit2OnBadFlagsAndUnreachableDB(t *testing.T) {
	town(t, "postgres://hm:secret@127.0.0.1:1/hm?connect_timeout=2")
	for _, args := range [][]string{{"--bogus"}, {"extra"}} {
		if code, _, _ := runSync(t, args...); code != 2 {
			t.Fatalf("%v: exit %d; want 2", args, code)
		}
	}
	code, _, stderr := runSync(t)
	if code != 2 || bytes.Contains([]byte(stderr), []byte("secret")) {
		t.Fatalf("unreachable db: exit %d, stderr %q (must be 2, password redacted)", code, stderr)
	}
}

func TestSyncCLIUnknownRigIsExit2(t *testing.T) {
	town(t, testdb.DSN(t))
	if code, _, stderr := runSync(t, "--rig", "nosuch"); code != 2 || !bytes.Contains([]byte(stderr), []byte(`unknown rig "nosuch"`)) {
		t.Fatalf("exit %d stderr %q", code, stderr)
	}
}

func TestSyncCLIUnknownSourceIsExit2(t *testing.T) {
	town(t, testdb.DSN(t))
	code, _, stderr := runSync(t, "--source", "nope")
	if code != 2 || !strings.Contains(stderr, `unknown source "nope"`) || !strings.Contains(stderr, "beads, docs, commits, verdicts") {
		t.Fatalf("exit %d stderr %q", code, stderr)
	}
}

func TestSyncCLITextOutput(t *testing.T) {
	town(t, testdb.DSN(t))
	var out, errb bytes.Buffer
	if code := Run([]string{"sync"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	for _, want := range []string{"beads  gt", "docs   gt", "commits gt", "changed=1", "embedded="} {
		if !bytes.Contains(out.Bytes(), []byte(want)) {
			t.Fatalf("text output lacks %q:\n%s", want, out.String())
		}
	}
}

// A sync that finds another running skips at once, exit 0, and says so:
// overlapping runs only duplicate each other's fetching and embedding.
func TestSyncCLISkipsWhileAnotherRuns(t *testing.T) {
	dsn := testdb.DSN(t)
	town(t, dsn)
	summary := filepath.Join(t.TempDir(), "summary")
	t.Setenv("HM_SUMMARY_FILE", summary)
	s, err := store.Open(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	release, ok, err := s.TryLock(context.Background(), store.SyncLock)
	if err != nil || !ok {
		t.Fatalf("%v %v", ok, err)
	}
	code, got, stderr := runSync(t)
	if code != 0 || got.Rigs == nil || len(got.Rigs) != 0 {
		t.Fatalf("a skipped sync keeps the report shape: exit %d %+v %s", code, got, stderr)
	}
	if line := readSummary(t, summary); line != "hm-sync summary: skipped\n" {
		t.Fatalf("locked run summary = %q; want the skipped line", line)
	}
	var out, errb bytes.Buffer
	if code := Run([]string{"sync", "--json"}, &out, &errb); !strings.Contains(out.String(), `"skipped": "another hm sync or reindex is running"`) {
		t.Fatalf("exit %d stdout %s", code, out.String())
	}
	if code := Run([]string{"reindex"}, &out, &errb); code != 2 || !strings.Contains(errb.String(), "retry") {
		t.Fatalf("reindex while held: exit %d stderr %s", code, errb.String())
	}
	release()
	if code, got, stderr := runSync(t); code != 0 || len(got.Rigs) == 0 {
		t.Fatalf("after release: exit %d %+v %s", code, got, stderr)
	}
}

func TestSyncCLIBudget(t *testing.T) {
	town(t, testdb.DSN(t))
	for _, bad := range []string{"0s", "-1m", "soon"} {
		if code, _, _ := runSync(t, "--budget", bad); code != 2 {
			t.Fatalf("--budget %s: exit %d, want 2", bad, code)
		}
	}
	var out, errb bytes.Buffer
	if code := Run([]string{"sync", "--json", "--budget", "1ns"}, &out, &errb); code != 0 || !strings.Contains(out.String(), `"budget_reached": true`) {
		t.Fatalf("exit %d %s %s", code, out.String(), errb.String())
	}
}

func summaryLine(got syncOut) string {
	return fmt.Sprintf("hm-sync summary: changed=%d embedded=%d embed_failed=%d old=%d reused=%d pending=0\n",
		got.Changed, got.Embedded, got.EmbedFailed, got.ChunksOld, got.ChunksReused)
}

func readSummary(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestSyncSummaryUnwritablePathLogsToWriter(t *testing.T) {
	t.Parallel()
	var logw bytes.Buffer
	writeSyncSummary(&logw, filepath.Join(t.TempDir(), "missing", "summary"), "hm-sync summary: skipped")
	if !strings.Contains(logw.String(), "hm sync: write summary") {
		t.Fatalf("log %q; want a write-summary log", logw.String())
	}
}

func TestSyncCLISummaryUnwritablePathSucceeds(t *testing.T) {
	town(t, testdb.DSN(t))
	t.Setenv("HM_SUMMARY_FILE", filepath.Join(t.TempDir(), "missing", "summary"))
	code, _, stderr := runSync(t)
	if code != 0 {
		t.Fatalf("exit %d stderr %q; want 0", code, stderr)
	}
}

func TestSyncCLISummaryFailedBeforeSync(t *testing.T) {
	const failed = "hm-sync summary: failed changed=unknown embedded=unknown embed_failed=unknown old=unknown reused=unknown pending=unknown\n"
	// A usage error fails before any config or database is read.
	usageSummary := filepath.Join(t.TempDir(), "summary")
	t.Setenv("HM_SUMMARY_FILE", usageSummary)
	t.Setenv("HM_CONFIG", filepath.Join(t.TempDir(), "absent.json"))
	var out, errb bytes.Buffer
	if code := Run([]string{"sync", "extra"}, &out, &errb); code != 2 || !strings.Contains(errb.String(), "unexpected arguments") {
		t.Fatalf("usage error: exit %d stderr %q; want 2", code, errb.String())
	}
	if got := readSummary(t, usageSummary); got != failed {
		t.Fatalf("usage error summary = %q; want %q", got, failed)
	}
	// An unreachable database fails in loadDeps and keeps exit 2.
	town(t, "postgres://hm:secret@127.0.0.1:1/hm?connect_timeout=2")
	dbSummary := filepath.Join(t.TempDir(), "summary")
	t.Setenv("HM_SUMMARY_FILE", dbSummary)
	code, _, stderr := runSync(t)
	if code != 2 {
		t.Fatalf("unreachable db: exit %d stderr %q; want 2", code, stderr)
	}
	if got := readSummary(t, dbSummary); got != failed {
		t.Fatalf("unreachable db summary = %q; want %q", got, failed)
	}
}

func TestSyncRunSummaryPendingErrorWritesUnknown(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "summary")
	var logw bytes.Buffer
	count := func(context.Context) (int, error) { return 3, errors.New("pending read failed") }
	if !writeSyncRunSummary(context.Background(), &logw, path, hmsync.Report{Changed: 2}, count) {
		t.Fatal("a summary path was given; want it written")
	}
	if got := readSummary(t, path); !strings.HasSuffix(strings.TrimSpace(got), "pending=unknown") {
		t.Fatalf("summary file = %q; want it to end pending=unknown", got)
	}
}

func TestSyncSummaryLine(t *testing.T) {
	t.Parallel()
	rep := hmsync.Report{Changed: 2, Embedded: 3, EmbedFailed: 1, ChunksOld: 9, ChunksReused: 4}
	base := "hm-sync summary: changed=2 embedded=3 embed_failed=1 old=9 reused=4 pending="
	if got, want := syncSummaryLine(rep, 0, errors.New("db down")), base+"unknown"; got != want {
		t.Fatalf("pending error: got %q; want %q", got, want)
	}
	rep.BudgetReached = true
	if got, want := syncSummaryLine(rep, 5, nil), base+"5 budget_reached"; got != want {
		t.Fatalf("budget: got %q; want %q", got, want)
	}
}

// A skipped (source, rig) row reads skipped with its reason, never ok.
func TestPrintSyncSkipped(t *testing.T) {
	var out bytes.Buffer
	rep := hmsync.Report{Rigs: []hmsync.RigReport{{Source: "commits", Rig: "tracker", Skipped: "no git directory"}}}
	if err := printSync(&Output{W: &out}, rep); err != nil {
		t.Fatal(err)
	}
	if s := out.String(); !strings.Contains(s, "skipped: no git directory") || strings.Contains(s, "ok") {
		t.Fatalf("a skipped row must read skipped with its reason, never ok: %q", s)
	}
}
