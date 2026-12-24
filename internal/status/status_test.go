package status

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sloanahrens/history-man/internal/config"
	"github.com/sloanahrens/history-man/internal/health"
	"github.com/sloanahrens/history-man/internal/model"
	"github.com/sloanahrens/history-man/internal/store"
	"github.com/sloanahrens/history-man/internal/store/testdb"
)

func input(s *store.Store) Input {
	cfg := config.Default()
	cfg.Embed = config.Provider{Provider: "stub", Model: "stub", Dim: 2}
	cfg.Rerank = config.Provider{Provider: "stub"} // both stub: no network in tests
	return Input{Store: s, Config: cfg, Roots: []config.Root{{Name: "gt"}}, Sources: []string{"beads"},
		Model: "stub", Client: &http.Client{Timeout: time.Second}}
}

func seed(t *testing.T, s *store.Store) {
	t.Helper()
	ctx := context.Background()
	d := model.Document{Kind: model.KindBead, Rig: "gt", SourceID: "gt-1", Title: "t", Body: "b", ContentHash: "h"}
	if _, _, err := s.UpsertDocument(ctx, d, []model.Chunk{{Ordinal: 0, Text: "a"}, {Ordinal: 1, Text: "b"}, {Ordinal: 2, Text: "c"}}); err != nil {
		t.Fatal(err)
	}
	rows, err := s.ChunksMissingEmbedding(ctx, "stub", 0, 10)
	if err != nil || len(rows) != 3 {
		t.Fatalf("%v %v", rows, err)
	}
	if err := s.PutEmbeddings(ctx, "stub", 2, []int64{rows[0].ID, rows[1].ID}, [][]float32{{1, 0}, {0, 1}}); err != nil {
		t.Fatal(err)
	}
}

func TestStatusReportsStalenessAndStaleModelChunks(t *testing.T) {
	s := testdb.New(t)
	seed(t, s)
	ctx := context.Background()
	now := time.Now()
	s.PutCursor(ctx, "beads", "gt", store.Cursor{IDs: map[string]time.Time{}, Failed: []string{"gt-2"}, RanAt: now.Add(-time.Hour)})
	r, err := Collect(ctx, input(s), now)
	if err != nil {
		t.Fatal(err)
	}
	if r.DB != DBOK || r.SchemaVersion != r.SchemaLatest || r.Chunks != 3 || r.Embedded["stub"] != 2 || r.StaleModelChunks != 1 || r.IndexPresent {
		t.Fatalf("%+v", r)
	}
	if len(r.Sources) != 1 || !r.Sources[0].Stale || r.Sources[0].FetchFailed != 1 || r.Sources[0].Documents != 1 || r.Healthy {
		t.Fatalf("1h old cursor with 15m interval must be stale: %+v", r.Sources)
	}
	s.PutCursor(ctx, "beads", "gt", store.Cursor{IDs: map[string]time.Time{}, RanAt: now})
	if r, _ = Collect(ctx, input(s), now); !r.Healthy {
		t.Fatalf("fresh cursor, stub runtimes: want healthy, got %+v", r.Problems)
	}
}

// Never tried is not a problem (a fresh install); a latest attempt that
// failed is, even when no sync has ever succeeded.
func TestFailedAttemptIsUnhealthyNeverTriedIsNot(t *testing.T) {
	s := testdb.New(t)
	ctx := context.Background()
	in := input(s)
	in.Roots = []config.Root{{Name: "gt"}, {Name: "om"}}
	r, _ := Collect(ctx, in, time.Now())
	if len(r.Sources) != 2 || r.Sources[1].LastAttempt != nil || !r.Healthy {
		t.Fatalf("fresh install: %+v %v", r.Sources, r.Problems)
	}
	now := time.Now()
	if err := s.RecordAttempt(ctx, "beads", "om", now, "bd list: exit status 1"); err != nil {
		t.Fatal(err)
	}
	r, _ = Collect(ctx, in, now)
	if !r.Sources[1].Failing || r.Sources[1].LastError == "" || r.Healthy {
		t.Fatalf("om failing since install: %+v", r.Sources)
	}
	s.PutCursor(ctx, "beads", "om", store.Cursor{RanAt: now})
	s.RecordAttempt(ctx, "beads", "om", now, "")
	if r, _ = Collect(ctx, in, now); !r.Healthy {
		t.Fatalf("after a successful attempt: %v", r.Problems)
	}
}

// Data from a rig no longer configured is shown but never judged, however
// old its cursor.
func TestUnconfiguredRigIsReportedNotJudged(t *testing.T) {
	s := testdb.New(t)
	ctx := context.Background()
	s.PutCursor(ctx, "beads", "gone", store.Cursor{RanAt: time.Now().Add(-48 * time.Hour)})
	s.PutCursor(ctx, "beads", "gt", store.Cursor{RanAt: time.Now()})
	r, _ := Collect(ctx, input(s), time.Now())
	var gone *SourceRow
	for i := range r.Sources {
		if r.Sources[i].Rig == "gone" {
			gone = &r.Sources[i]
		}
	}
	if gone == nil || gone.Configured || gone.Stale || !r.Healthy {
		t.Fatalf("%+v %v", r.Sources, r.Problems)
	}
}

// A rig no longer configured still holding live documents warns with the rig
// and the count summed over its sources; a cursor with no documents does not.
func TestStatusNamesAnUnconfiguredRig(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	doc := func(s *store.Store, kind model.Kind, rig, id string) {
		t.Helper()
		d := model.Document{Kind: kind, Rig: rig, SourceID: id, Title: "t", Body: "b", ContentHash: "h"}
		if _, _, err := s.UpsertDocument(ctx, d, nil); err != nil {
			t.Fatal(err)
		}
	}
	tests := []struct {
		name  string
		setup func(t *testing.T, s *store.Store)
		rig   string
		want  string // warning substring; empty means the rig must not be named
	}{
		{"documents warn with the rig and summed count", func(t *testing.T, s *store.Store) {
			doc(s, model.KindBead, ".claude", "c-1")
			doc(s, model.KindBead, ".claude", "c-2")
			doc(s, model.KindDoc, ".claude", "d-1")
		}, ".claude", ".claude: unconfigured rig still holds 3 documents"},
		{"a cursor with no documents gains no warning", func(t *testing.T, s *store.Store) {
			if err := s.PutCursor(ctx, "beads", "frozen", store.Cursor{RanAt: time.Now()}); err != nil {
				t.Fatal(err)
			}
		}, "frozen", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s := testdb.New(t)
			tt.setup(t, s)
			r, err := Collect(ctx, input(s), time.Now())
			if err != nil {
				t.Fatal(err)
			}
			got := strings.Join(r.Warnings, "|")
			if !r.Healthy || (tt.want != "" && !containsWarning(r.Warnings, tt.want)) ||
				(tt.want == "" && strings.Contains(got, tt.rig)) {
				t.Fatalf("healthy=%v warnings %q problems %q; want %q", r.Healthy, got, r.Problems, tt.want)
			}
		})
	}
}

// A tracker-only root has no git directory: a git-reading source gets no
// configured row there and one warning saying why, while the bead row is
// judged. A stored row for the pair is shown unconfigured, never judged.
func TestStatusNoGitRoot(t *testing.T) {
	s := testdb.New(t)
	ctx := context.Background()
	now := time.Now()
	// Stored before the root lost its git directory: unconfigured, not stale.
	s.PutCursor(ctx, "commits", "tracker", store.Cursor{RanAt: now.Add(-48 * time.Hour)})
	in := input(s)
	in.Roots = []config.Root{{Name: "tracker", NoGit: true}}
	in.Sources = []string{"beads", "commits", "verdicts"}
	in.GitSources = []string{"commits", "verdicts"}
	r, _ := Collect(ctx, in, now)
	if len(r.Sources) != 2 {
		t.Fatalf("rows %+v; want beads/tracker and the stored commits/tracker", r.Sources)
	}
	b, c := r.Sources[0], r.Sources[1]
	if b.Source != "beads" || !b.Configured || b.Stale || b.Failing || c.Source != "commits" || c.Configured || c.Stale || c.Failing {
		t.Fatalf("want beads/tracker judged as today, then the stored commits/tracker unconfigured and unjudged: %+v %+v", b, c)
	}
	want := "commits/tracker: not read: no git directory|verdicts/tracker: not read: no git directory"
	if got := strings.Join(r.Warnings, "|"); got != want {
		t.Fatalf("warnings %q; want one per pair: %q", got, want)
	}
	if !r.Healthy {
		t.Fatalf("a tracker-only root must not make the report unhealthy: %v", r.Problems)
	}
	if err := s.RecordAttempt(ctx, "beads", "tracker", now, "bd list: exit status 1"); err != nil {
		t.Fatal(err)
	}
	if r, _ = Collect(ctx, in, now); r.Healthy {
		t.Fatalf("a failed bead attempt must be judged: %+v", r.Sources)
	}
}

func TestWarningsDoNotMakeItUnhealthy(t *testing.T) {
	s := testdb.New(t)
	seed(t, s) // 3 chunks, 2 embedded, no index
	ctx := context.Background()
	s.PutCursor(ctx, "beads", "gt", store.Cursor{RanAt: time.Now(), Failed: []string{"gt-9"}})
	r, _ := Collect(ctx, input(s), time.Now())
	if !r.Healthy || len(r.Warnings) != 3 {
		t.Fatalf("healthy=%v warnings %q problems %q", r.Healthy, r.Warnings, r.Problems)
	}
}

func TestUnreachableDBIsAReportNotAnError(t *testing.T) {
	in := input(nil)
	in.DBErr = errors.New("connection refused")
	r, err := Collect(context.Background(), in, time.Now())
	if err != nil || r.DB != DBUnreachable || r.DBError != "connection refused" || r.Healthy || len(r.Sources) != 1 {
		t.Fatalf("%+v %v", r, err)
	}
}

func TestUnmigratedDBIsUnhealthy(t *testing.T) {
	r, err := Collect(context.Background(), input(testdb.NewEmpty(t)), time.Now())
	if err != nil || r.DB != DBUnmigrated || r.SchemaVersion != 0 || r.Healthy {
		t.Fatalf("%+v %v", r, err)
	}
}

// hm never fetches, so a rig clone nobody has fetched lately means commit
// history (and verdict reachability) lags origin: a warning, not a problem.
func TestUnfetchedCloneIsAWarning(t *testing.T) {
	now := time.Date(2026, 9, 30, 12, 0, 0, 0, time.UTC)
	root := func(name string, fetched time.Time) config.Root {
		p := t.TempDir()
		if err := os.MkdirAll(filepath.Join(p, ".git"), 0o755); err != nil {
			t.Fatal(err)
		}
		if !fetched.IsZero() {
			f := filepath.Join(p, ".git", "FETCH_HEAD")
			if err := os.WriteFile(f, nil, 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(f, fetched, fetched); err != nil {
				t.Fatal(err)
			}
		}
		return config.Root{Name: name, Path: p, IsRig: true}
	}
	roots := []config.Root{
		root("fresh", now.Add(-2*time.Hour)),
		root("old", now.Add(-72*time.Hour)),
		root("never", time.Time{}),
	}
	w := fetchWarnings(roots, now)
	if len(w) != 1 || !strings.Contains(w[0], "old") || !strings.Contains(w[0], "72h") {
		t.Fatalf("warnings %q", w)
	}
	in := input(nil)
	in.DBErr, in.Roots, in.Sources = errors.New("down"), roots, []string{"commits"}
	r, err := Collect(context.Background(), in, now)
	if err != nil || !containsWarning(r.Warnings, "old") {
		t.Fatalf("%+v %v", r.Warnings, err)
	}
	in.Sources = []string{"beads"}
	if r, _ = Collect(context.Background(), in, now); containsWarning(r.Warnings, "old") {
		t.Fatal("no commits source, no fetch warning")
	}
}

// writeFetchHead puts a FETCH_HEAD in dir last modified at mod; a zero mod
// leaves dir without one, as a repository nobody has fetched.
func writeFetchHead(t *testing.T, dir string, mod time.Time) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if mod.IsZero() {
		return
	}
	f := filepath.Join(dir, "FETCH_HEAD")
	if err := os.WriteFile(f, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(f, mod, mod); err != nil {
		t.Fatal(err)
	}
}

// The commits source reads root.GitDir — the rig's bare .repo.git when it
// exists — so freshness is measured there. The mayor/rig clone is fetched
// by other things (and was left months ago), so its FETCH_HEAD says nothing
// about the history hm reads.
func TestFetchWarningsReadTheGitDirTheCommitsSourceReads(t *testing.T) {
	now := time.Date(2026, 10, 31, 18, 44, 0, 0, time.UTC)
	root := config.Root{Name: "mango", Path: t.TempDir(), IsRig: true,
		GitDir: filepath.Join(t.TempDir(), ".repo.git")}
	writeFetchHead(t, filepath.Join(root.Path, ".git"), now.Add(-240*time.Hour))
	writeFetchHead(t, root.GitDir, now.Add(-5*time.Minute))
	if w := fetchWarnings([]config.Root{root}, now); len(w) != 0 {
		t.Fatalf("warnings %q; %s was fetched 5m ago", w, root.GitDir)
	}
}

// A bare repo nobody has fetched lately is the case the warning exists for.
func TestFetchWarningsFlagAStaleGitDir(t *testing.T) {
	now := time.Date(2026, 10, 31, 18, 44, 0, 0, time.UTC)
	root := config.Root{Name: "mango", Path: t.TempDir(), IsRig: true,
		GitDir: filepath.Join(t.TempDir(), ".repo.git")}
	writeFetchHead(t, filepath.Join(root.Path, ".git"), now.Add(-time.Minute))
	writeFetchHead(t, root.GitDir, now.Add(-30*time.Hour))
	w := fetchWarnings([]config.Root{root}, now)
	if len(w) != 1 || !strings.Contains(w[0], "mango") || !strings.Contains(w[0], "30h0m0s") ||
		!strings.Contains(w[0], ".repo.git") || strings.Contains(w[0], "clone") {
		t.Fatalf("warnings %q; want one naming mango, 30h0m0s and .repo.git", w)
	}
}

// A FETCH_HEAD that exists but cannot be read is still a warning, and it
// names the repository whose freshness is unknown.
func TestFetchWarningsCannotStatTheGitDir(t *testing.T) {
	now := time.Date(2026, 10, 31, 18, 44, 0, 0, time.UTC)
	root := config.Root{Name: "hm", Path: t.TempDir(), IsRig: true,
		GitDir: filepath.Join(t.TempDir(), ".repo.git")}
	if err := os.MkdirAll(root.GitDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// A symlink to itself: stat fails with ELOOP, which is not "no such file".
	if err := os.Symlink("FETCH_HEAD", filepath.Join(root.GitDir, "FETCH_HEAD")); err != nil {
		t.Fatal(err)
	}
	w := fetchWarnings([]config.Root{root}, now)
	if len(w) != 1 || !strings.Contains(w[0], "cannot tell") || !strings.Contains(w[0], ".repo.git") {
		t.Fatalf("warnings %q; want one naming .repo.git and the failure", w)
	}
}

// A root without a GitDir is read from its clone at Path, and a GitDir
// without a FETCH_HEAD is never judged from the clone behind it.
func TestFetchWarningsKeepTheOldRuleWithoutAGitDir(t *testing.T) {
	now := time.Date(2026, 10, 31, 18, 44, 0, 0, time.UTC)
	stale := config.Root{Name: "stale", Path: t.TempDir(), IsRig: true}
	writeFetchHead(t, filepath.Join(stale.Path, ".git"), now.Add(-30*time.Hour))
	fresh := config.Root{Name: "fresh", Path: t.TempDir(), IsRig: true}
	writeFetchHead(t, filepath.Join(fresh.Path, ".git"), now.Add(-time.Minute))
	never := config.Root{Name: "never", Path: t.TempDir(), IsRig: true}
	writeFetchHead(t, filepath.Join(never.Path, ".git"), time.Time{})
	unbare := config.Root{Name: "unbare", Path: t.TempDir(), IsRig: true,
		GitDir: filepath.Join(t.TempDir(), ".repo.git")}
	writeFetchHead(t, filepath.Join(unbare.Path, ".git"), now.Add(-30*time.Hour))
	writeFetchHead(t, unbare.GitDir, time.Time{})

	w := fetchWarnings([]config.Root{stale, fresh, never, unbare}, now)
	if len(w) != 1 || !strings.Contains(w[0], "stale") || !strings.Contains(w[0], "30h0m0s") {
		t.Fatalf("warnings %q; want only stale", w)
	}
}

// The last hour's interactive calls are reported, so "why is the GPU busy"
// has an answer inside hm status.
func TestStatusReportsRecentQueries(t *testing.T) {
	s := testdb.New(t)
	ctx := context.Background()
	for _, r := range []store.QueryLogRow{
		{Command: "query", Caller: "om", Query: "a", Outcome: "full", Total: time.Second, Hits: 6},
		{Command: "context", Caller: "polecat", Query: "b", Outcome: "degraded", Total: time.Second, Hits: 6},
	} {
		if err := s.LogQuery(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	r, err := Collect(ctx, input(s), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if r.Queries == nil || r.Queries.N != 2 || r.Queries.ByCaller["om"] != 1 || r.Queries.ByCaller["polecat"] != 1 {
		t.Fatalf("%+v %v", r.Queries, err)
	}
}

// A chunk left without a vector for longer than PendingMaxAge is a problem,
// not a warning: the embedder is down, or sync is starved by queries.
func TestOldPendingChunksAreAProblem(t *testing.T) {
	s := testdb.New(t)
	seed(t, s) // 3 chunks, 2 embedded: 1 pending
	in := input(s)
	if _, err := s.Pool().Exec(context.Background(),
		`update chunks set created_at = now() - interval '45 minutes'`); err != nil {
		t.Fatal(err)
	}
	r, err := Collect(context.Background(), in, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if r.Healthy || !strings.Contains(strings.Join(r.Problems, ";"), "unembedded") || r.OldestUnembeddedAge == "" {
		t.Fatalf("%+v", r)
	}
}

// The pending limit follows sync_interval: a run leaves the chunks it could
// not embed within its budget, and the next run, a sync interval later,
// embeds them. Ages come from Collect's now, not from sleeping.
func TestPendingAgeFollowsSyncInterval(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	tests := []struct {
		name        string
		pending     time.Duration // how long the chunk has waited at now
		wantProblem bool
	}{
		{"90 minutes is a warning under two sync intervals", 90 * time.Minute, false},
		{"more than two sync intervals is a problem", 2*time.Hour + time.Minute, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s := testdb.New(t)
			base := time.Now() // read before the insert, so the chunk's age is at most pending
			seed(t, s)         // 3 chunks, 2 embedded: 1 pending
			in := input(s)
			in.Config.SyncInterval = config.Duration{Duration: time.Hour}
			r, err := Collect(ctx, in, base.Add(tt.pending))
			if err != nil {
				t.Fatal(err)
			}
			if r.Healthy == tt.wantProblem {
				t.Fatalf("healthy=%v problems %q warnings %q; want problem=%v", r.Healthy, r.Problems, r.Warnings, tt.wantProblem)
			}
			if containsWarning(r.Problems, "unembedded") != tt.wantProblem {
				t.Fatalf("problems %q; want an unembedded problem=%v", r.Problems, tt.wantProblem)
			}
			if containsWarning(r.Warnings, "lack a stub vector") == tt.wantProblem {
				t.Fatalf("warnings %q; want the pending warning=%v", r.Warnings, !tt.wantProblem)
			}
		})
	}
}

func containsWarning(ws []string, s string) bool {
	for _, w := range ws {
		if strings.Contains(w, s) {
			return true
		}
	}
	return false
}

func compositeInput(t *testing.T, withKey bool, llamaUp bool) Input {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	if withKey {
		os.MkdirAll(filepath.Join(dir, "gt"), 0o700)
		if err := os.WriteFile(filepath.Join(dir, "gt", "jev.env"), []byte("JEV_API_KEY=sk-secret-1234\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	if !llamaUp {
		srv.Close()
	} else {
		t.Cleanup(srv.Close)
	}
	in := input(nil)
	in.Config.Rerank = config.Provider{Provider: config.JevLlamacpp, Model: "jev-1.13.0",
		RerankFallback: &config.Provider{Provider: "llamacpp", Model: "m", URL: srv.URL}}
	return in
}

func hasPrefix(list []string, prefix string) bool {
	for _, s := range list {
		if strings.HasPrefix(s, prefix) {
			return true
		}
	}
	return false
}

func TestMissingJevKeyBehindAFallbackIsAWarningNotAProblem(t *testing.T) {
	r, err := Collect(context.Background(), compositeInput(t, false, true), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if r.Rerank.Status != health.KeyMissing || r.RerankFallback == nil || r.RerankFallback.Status != health.OK {
		t.Fatalf("rows: primary %+v fallback %+v", r.Rerank, r.RerankFallback)
	}
	if !hasPrefix(r.Warnings, "rerank jev has no usable key") || hasPrefix(r.Problems, "rerank") {
		t.Fatalf("warnings %q problems %q", r.Warnings, r.Problems)
	}
	if strings.Contains(strings.Join(r.Warnings, "\n"), "sk-secret") {
		t.Fatal("key in warnings")
	}
}

func TestFallbackDownIsAProblemOnlyWhenThePrimaryCannotAnswer(t *testing.T) {
	r, _ := Collect(context.Background(), compositeInput(t, true, false), time.Now())
	if hasPrefix(r.Problems, "rerank") || !hasPrefix(r.Warnings, "rerank fallback llamacpp unreachable") {
		t.Fatalf("primary ok, fallback down: warnings %q problems %q", r.Warnings, r.Problems)
	}
	r, _ = Collect(context.Background(), compositeInput(t, false, false), time.Now())
	if !hasPrefix(r.Problems, "rerank fallback llamacpp unreachable") {
		t.Fatalf("nothing can rerank: problems %q", r.Problems)
	}
}
