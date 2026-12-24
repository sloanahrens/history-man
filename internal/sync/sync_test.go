package sync_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sloanahrens/history-man/internal/chunk"
	"github.com/sloanahrens/history-man/internal/config"
	"github.com/sloanahrens/history-man/internal/gate"
	"github.com/sloanahrens/history-man/internal/model"
	"github.com/sloanahrens/history-man/internal/provider/stub"
	"github.com/sloanahrens/history-man/internal/source"
	"github.com/sloanahrens/history-man/internal/source/beads"
	"github.com/sloanahrens/history-man/internal/source/commits"
	"github.com/sloanahrens/history-man/internal/source/docs"
	"github.com/sloanahrens/history-man/internal/store"
	"github.com/sloanahrens/history-man/internal/store/testdb"
	hmsync "github.com/sloanahrens/history-man/internal/sync"
)

func fakeBD(t *testing.T, dir string) beads.Beads {
	t.Helper()
	wd, _ := os.Getwd()
	t.Setenv("FAKEBD_DIR", dir)
	return beads.Beads{BD: filepath.Join(wd, "..", "source", "beads", "testdata", "fakebd")}
}

func write(t *testing.T, dir, name, content string) {
	t.Helper()
	os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755)
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func show(id, title, desc, updated string) string {
	return `[{"id":"` + id + `","title":"` + title + `","status":"open","issue_type":"bug","priority":1,"description":"` + desc + `","updated_at":"` + updated + `"}]`
}

const t1, t2 = "2026-09-10T10:00:00Z", "2026-09-11T10:00:00Z"

// env is one rig "gt" with a fake bd answering from bdDir and a docs repo.
type env struct {
	s     *store.Store
	bdDir string
	repo  string
	deps  hmsync.Deps
	log   *bytes.Buffer
}

func newEnv(t *testing.T, rigs ...string) *env {
	t.Helper()
	if len(rigs) == 0 {
		rigs = []string{"gt"}
	}
	e := &env{s: testdb.New(t), bdDir: t.TempDir(), log: &bytes.Buffer{}}
	base := t.TempDir()
	var roots []config.Root
	for _, r := range rigs {
		p := filepath.Join(base, r)
		os.MkdirAll(p, 0o755)
		roots = append(roots, config.Root{Name: r, Path: p, IsRig: true})
	}
	e.repo = roots[0].Path
	e.deps = hmsync.Deps{Store: e.s, Embedder: stub.Embedder{Dimension: 8, ModelName: "stub"},
		Sources: []source.Source{fakeBD(t, e.bdDir), docs.Docs{Globs: []string{"docs/**/*.md"}}},
		Roots:   roots, Log: e.log}
	return e
}

func (e *env) run(t *testing.T, o hmsync.Options) (hmsync.Report, error) {
	t.Helper()
	return hmsync.Run(context.Background(), e.deps, o)
}

func live(t *testing.T, s *store.Store, kind model.Kind, rig string) map[string]string {
	t.Helper()
	ids, err := s.SourceIDs(context.Background(), kind, rig)
	if err != nil {
		t.Fatal(err)
	}
	return ids
}

func report(r hmsync.Report, src, rig string) hmsync.RigReport {
	for _, rr := range r.Rigs {
		if rr.Source == src && rr.Rig == rig {
			return rr
		}
	}
	return hmsync.RigReport{Err: "no report for " + src + "/" + rig}
}

func TestSyncIngestsThenSkipsThenTombstones(t *testing.T) {
	e := newEnv(t)
	write(t, e.bdDir, "list.json", `[{"id":"gt-1","updated_at":"`+t1+`"}]`)
	write(t, e.bdDir, "show_gt-1.json", show("gt-1", "Dolt hang", "push hung", t1))
	write(t, e.repo, "docs/a.md", "# A\n\n## S\n\ntext\n")

	r, err := e.run(t, hmsync.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if report(r, "beads", "gt").Changed != 1 || report(r, "docs", "gt").Changed != 1 || r.Embedded < 2 || r.EmbedFailed != 0 {
		t.Fatalf("%+v", r)
	}

	r, _ = e.run(t, hmsync.Options{})
	if b := report(r, "beads", "gt"); b.Fetched != 0 || b.Changed != 0 || r.Embedded != 0 {
		t.Fatalf("second run must be a no-op: %+v", r)
	}

	write(t, e.bdDir, "list.json", `[{"id":"gt-2","updated_at":"`+t1+`"}]`)
	write(t, e.bdDir, "show_gt-2.json", show("gt-2", "Other", "x", t1))
	write(t, e.repo, "docs/a.md", "# A\n\n## S\n\nchanged\n")
	r, _ = e.run(t, hmsync.Options{})
	if report(r, "beads", "gt").Tombstoned != 1 || report(r, "docs", "gt").Changed != 1 {
		t.Fatalf("%+v", r)
	}
	if ids := live(t, e.s, model.KindBead, "gt"); len(ids) != 1 || ids["gt-2"] == "" {
		t.Fatalf("live beads %v; want only gt-2", ids)
	}
}

// Appending a section rewrites the document; its three old units keep their text, so all three are reused.
func TestSyncReportCountsRewrittenChunks(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repo := t.TempDir()
	write(t, repo, "docs/a.md", "# A\n\n## One\n\nx\n\n## Two\n\ny\n")
	deps := hmsync.Deps{Store: testdb.New(t), Embedder: stub.Embedder{Dimension: 8, ModelName: "stub"},
		Sources: []source.Source{docs.Docs{Globs: []string{"docs/**/*.md"}}},
		Roots:   []config.Root{{Name: "gt", Path: repo, IsRig: true}}, Log: io.Discard}
	first, err := hmsync.Run(ctx, deps, hmsync.Options{Source: "docs"})
	if err != nil || first.Changed != 1 || first.ChunksOld != 0 || first.ChunksReused != 0 {
		t.Fatalf("new document: err %v report %+v; want changed 1, no chunks counted", err, first)
	}
	write(t, repo, "docs/a.md", "# A\n\n## One\n\nx\n\n## Two\n\ny\n\n## Three\n\nz\n")
	second, err := hmsync.Run(ctx, deps, hmsync.Options{Source: "docs"})
	if err != nil || second.Changed != 1 || second.ChunksOld != 3 || second.ChunksReused != 3 {
		t.Fatalf("edited document: err %v report %+v; want changed 1, chunks_old 3, chunks_reused 3", err, second)
	}
}

// A document holding bytes Postgres refuses is cleaned instead of stopping
// its source; the log names the source, rig and id without the document text.
func TestSyncCleansNULAndInvalidUTF8(t *testing.T) {
	e := newEnv(t)
	write(t, e.repo, "docs/bad.md", "# Bad\n\n\x00SECRETBODY\xff\n")
	write(t, e.repo, "docs/good.md", "# Good\n\nclean text\n")
	r, err := e.run(t, hmsync.Options{Source: "docs"})
	if err != nil {
		t.Fatalf("sync: %v; report %+v", err, r)
	}
	ids := live(t, e.s, model.KindDoc, "gt")
	if len(ids) != 2 || ids["docs/bad.md"] == "" || ids["docs/good.md"] == "" {
		t.Fatalf("live docs %v; want both", ids)
	}
	log := e.log.String()
	if !strings.Contains(log, "clean docs/gt/docs/bad.md:") || strings.Count(log, "clean docs/") != 1 {
		t.Fatalf("clean log %q; want one line naming source, rig and id", log)
	}
	if strings.Contains(log, "SECRETBODY") {
		t.Fatalf("log holds document text: %q", log)
	}
}

// A work bead is hooked for the whole life of a polecat session. Sync
// tombstones every stored id a listing omits, so a listing that never held
// hooked beads would delete a bead sitting at the head of a dispatch queue —
// its chunks and its embeddings — and pay to rebuild them once the session
// ended. The bead must survive the status change, which it can only do if the
// listing bd was asked for covers hooked at all.
func TestSyncKeepsLiveBeadThatBecomesHooked(t *testing.T) {
	e := newEnv(t)
	log := filepath.Join(t.TempDir(), "argv.log")
	t.Setenv("FAKEBD_LOG", log)
	write(t, e.bdDir, "list.json", `[{"id":"gt-1","updated_at":"`+t1+`"}]`)
	write(t, e.bdDir, "show_gt-1.json", show("gt-1", "Dolt hang", "push hung", t1))
	if _, err := e.run(t, hmsync.Options{Source: "beads"}); err != nil {
		t.Fatal(err)
	}

	write(t, e.bdDir, "list.json", `[{"id":"gt-1","updated_at":"`+t2+`"}]`)
	write(t, e.bdDir, "show_gt-1.json", `[{"id":"gt-1","title":"Dolt hang","status":"hooked","issue_type":"bug","priority":1,"description":"push hung","updated_at":"`+t2+`"}]`)
	r, err := e.run(t, hmsync.Options{Source: "beads"})
	if err != nil {
		t.Fatal(err)
	}
	if b := report(r, "beads", "gt"); b.Fetched != 1 || b.Tombstoned != 0 {
		t.Fatalf("%+v; want the hooked bead refetched and nothing tombstoned", b)
	}
	if ids := live(t, e.s, model.KindBead, "gt"); ids["gt-1"] == "" {
		t.Fatal("the bead that became hooked was tombstoned")
	}
	argv, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	// The fake lists its fixture whatever it is asked, so the recorded request is
	// what distinguishes the fix: --all and no --status filter.
	fields := strings.Fields(string(argv))
	if !slices.Contains(fields, "--all") || slices.Contains(fields, "--status") {
		t.Fatalf("bd was called as %q; a listing must ask for every status with --all and no --status filter", argv)
	}
}

// A bead whose show fails is still listed: it must stay live, be counted,
// be recorded in the cursor, and be fetched again on the next run.
func TestFetchFailureNeitherTombstonesNorSkipsTheID(t *testing.T) {
	e := newEnv(t)
	write(t, e.bdDir, "list.json", `[{"id":"gt-1","updated_at":"`+t1+`"}]`)
	write(t, e.bdDir, "show_gt-1.json", show("gt-1", "Dolt hang", "push hung", t1))
	if _, err := e.run(t, hmsync.Options{Source: "beads"}); err != nil {
		t.Fatal(err)
	}
	write(t, e.bdDir, "list.json", `[{"id":"gt-1","updated_at":"`+t2+`"}]`)
	os.Remove(filepath.Join(e.bdDir, "show_gt-1.json"))
	r, err := e.run(t, hmsync.Options{Source: "beads"})
	if err != nil {
		t.Fatal(err)
	}
	if b := report(r, "beads", "gt"); b.FetchFailed != 1 || b.Tombstoned != 0 || b.Err != "" {
		t.Fatalf("%+v", b)
	}
	if ids := live(t, e.s, model.KindBead, "gt"); ids["gt-1"] == "" {
		t.Fatal("a bead whose fetch failed was tombstoned")
	}
	c, _ := e.s.GetCursor(context.Background(), "beads", "gt")
	if len(c.Failed) != 1 || c.Failed[0] != "gt-1" {
		t.Fatalf("cursor failed = %v", c.Failed)
	}
	write(t, e.bdDir, "show_gt-1.json", show("gt-1", "Dolt hang", "push hung, fixed", t2))
	r, _ = e.run(t, hmsync.Options{Source: "beads"})
	if b := report(r, "beads", "gt"); b.Fetched != 1 || b.Changed != 1 {
		t.Fatalf("failed id must be retried: %+v", b)
	}
}

func TestEmptyListingOverLiveDocsIsARigErrorNotAMassTombstone(t *testing.T) {
	e := newEnv(t)
	write(t, e.repo, "docs/a.md", "# A\n\ntext\n")
	write(t, e.repo, "docs/b.md", "# B\n\ntext\n")
	if _, err := e.run(t, hmsync.Options{Source: "docs"}); err != nil {
		t.Fatal(err)
	}
	os.RemoveAll(filepath.Join(e.repo, "docs"))
	r, err := e.run(t, hmsync.Options{Source: "docs"})
	if err == nil {
		t.Fatalf("docs failing on its only rig must be an error: %+v", r)
	}
	if d := report(r, "docs", "gt"); d.Err != "empty listing but 2 live documents; refusing to tombstone them all" || d.Tombstoned != 0 {
		t.Fatalf("%+v", d)
	}
	if ids := live(t, e.s, model.KindDoc, "gt"); len(ids) != 2 {
		t.Fatalf("live docs %v; want both kept", ids)
	}
}

// explainingSource is a fixedSource that explains its last listing.
type explainingSource struct {
	*fixedSource
	explain string
}

func (s *explainingSource) Explain(config.Root) string { return s.explain }

// The refusal ends with what an explaining source read; a silent one keeps today's text.
func TestEmptyListingRefusalSaysWhatTheSourceRead(t *testing.T) {
	e := newEnv(t)
	src := &explainingSource{fixedSource: &fixedSource{kind: model.KindBead, items: map[string]string{"b1": "one", "b2": "two"}}}
	e.deps.Sources = []source.Source{src}
	if _, err := e.run(t, hmsync.Options{}); err != nil {
		t.Fatal(err)
	}
	src.items = map[string]string{}
	src.explain = "2 beads listed, 0 with notes, 0 with review blocks, 0 git-note verdicts"
	want := "empty listing but 2 live documents; refusing to tombstone them all: " + src.explain
	r, err := e.run(t, hmsync.Options{})
	if d := report(r, "fixed", "gt"); err == nil || d.Err != want || d.Tombstoned != 0 {
		t.Fatalf("err %v; %+v; want error %q", err, d, want)
	}
	if ids := live(t, e.s, model.KindBead, "gt"); len(ids) != 2 {
		t.Fatalf("live beads %v; want both kept", ids)
	}
	src.explain = ""
	r, err = e.run(t, hmsync.Options{})
	if d := report(r, "fixed", "gt"); err == nil || d.Err != "empty listing but 2 live documents; refusing to tombstone them all" || d.Tombstoned != 0 {
		t.Fatalf("err %v; %+v", err, d)
	}
}

func TestSyncOneRigFailureDoesNotAbortOthers(t *testing.T) {
	e := newEnv(t, "gt", "om")
	write(t, e.bdDir, "gt/list.json", `not json`)
	write(t, e.bdDir, "om/list.json", `[{"id":"om-1","updated_at":"`+t1+`"}]`)
	write(t, e.bdDir, "om/show_om-1.json", show("om-1", "Gate", "x", t1))
	write(t, e.repo, "docs/a.md", "# A\n\ntext\n")
	r, err := e.run(t, hmsync.Options{})
	if err != nil {
		t.Fatalf("partial failure must not be an error: %v", err)
	}
	if report(r, "beads", "gt").Err == "" || report(r, "beads", "om").Changed != 1 || report(r, "docs", "gt").Changed != 1 {
		t.Fatalf("%+v", r)
	}
	if !strings.Contains(e.log.String(), "sync beads/gt") {
		t.Fatalf("rig failure not logged: %q", e.log.String())
	}
}

// Design, CLI contract: a bd failure for every rig is exit 2 — even while
// docs sync fine, which must still happen.
func TestBDFailingOnEveryRigIsAnError(t *testing.T) {
	e := newEnv(t, "gt", "om")
	write(t, e.bdDir, "list.json", `not json`)
	write(t, e.repo, "docs/a.md", "# A\n\ntext\n")
	r, err := e.run(t, hmsync.Options{})
	if err == nil || !strings.Contains(err.Error(), "beads failed on every rig") {
		t.Fatalf("err = %v", err)
	}
	if report(r, "docs", "gt").Changed != 1 {
		t.Fatalf("docs must still sync: %+v", r)
	}
}

func TestUnknownRigOrSourceIsAnError(t *testing.T) {
	e := newEnv(t)
	for _, o := range []hmsync.Options{{Rig: "nosuch"}, {Source: "bead"}} {
		if _, err := e.run(t, o); err == nil {
			t.Fatalf("options %+v: want an error", o)
		}
	}
}

// poisonEmbedder fails any batch holding a text with POISON in it.
type poisonEmbedder struct{ stub.Embedder }

func (p poisonEmbedder) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	for _, s := range texts {
		if strings.Contains(s, "POISON") {
			return nil, errors.New("provider rejects this text")
		}
	}
	return p.Embedder.Embed(ctx, texts)
}

func TestOneRejectedChunkDoesNotBlockTheRest(t *testing.T) {
	e := newEnv(t)
	e.deps.Embedder = poisonEmbedder{stub.Embedder{Dimension: 8, ModelName: "stub"}}
	write(t, e.repo, "docs/a.md", "# A\n\n## One\n\nfine\n\n## Two\n\nPOISON\n\n## Three\n\nfine too\n")
	r, err := e.run(t, hmsync.Options{Source: "docs"})
	if err != nil {
		t.Fatalf("an embed failure must not fail the sync: %v", err)
	}
	if r.EmbedFailed != 1 || r.Embedded < 2 {
		t.Fatalf("%+v", r)
	}
	r, _ = e.run(t, hmsync.Options{Source: "docs"})
	if r.EmbedFailed != 1 || r.Embedded != 0 {
		t.Fatalf("second run retries only the rejected chunk: %+v", r)
	}
}

// Every child is embedded with its document title as context, and a
// title-only bead still gets a chunk and an embedding.
func TestTitleOnlyBeadIsEmbeddedWithItsTitle(t *testing.T) {
	e := newEnv(t)
	rec := &recordingEmbedder{Embedder: stub.Embedder{Dimension: 8, ModelName: "stub"}}
	e.deps.Embedder = rec
	write(t, e.bdDir, "list.json", `[{"id":"gt-7","updated_at":"`+t1+`"}]`)
	write(t, e.bdDir, "show_gt-7.json", show("gt-7", "Refinery drops MRs", "", t1))
	r, err := e.run(t, hmsync.Options{Source: "beads"})
	if err != nil || r.Embedded != 1 {
		t.Fatalf("%+v %v", r, err)
	}
	if len(rec.texts) != 1 || !strings.HasPrefix(rec.texts[0], "Refinery drops MRs\n\n") {
		t.Fatalf("embedded %q", rec.texts)
	}
}

type recordingEmbedder struct {
	stub.Embedder
	texts []string
}

func (r *recordingEmbedder) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	r.texts = append(r.texts, texts...)
	return r.Embedder.Embed(ctx, texts)
}

type downEmbedder struct{ stub.Embedder }

func (downEmbedder) Embed(context.Context, []string) ([][]float32, error) {
	return nil, errors.New("connection refused")
}

// A provider that rejects everything is down, not stale: exit 2.
func TestEmbedderDownIsAnError(t *testing.T) {
	e := newEnv(t)
	e.deps.Embedder = downEmbedder{stub.Embedder{Dimension: 8, ModelName: "stub"}}
	write(t, e.repo, "docs/a.md", "# A\n\n## One\n\nx\n\n## Two\n\ny\n")
	r, err := e.run(t, hmsync.Options{Source: "docs"})
	if err == nil || r.EmbedFailed < 2 {
		t.Fatalf("err %v report %+v", err, r)
	}
	if report(r, "docs", "gt").Changed != 1 {
		t.Fatalf("documents must still be stored: %+v", r)
	}
}

// A source may fail for one rig and the run carries on; the database is
// shared, so a database failure on any rig fails the run.
func TestDatabaseErrorOnAnyRigIsAnError(t *testing.T) {
	e := newEnv(t, "gt", "om")
	write(t, e.bdDir, "list.json", `[]`)
	if _, err := e.s.Pool().Exec(context.Background(), `drop table sync_cursors`); err != nil {
		t.Fatal(err)
	}
	r, err := e.run(t, hmsync.Options{Source: "beads"})
	if err == nil || !strings.Contains(err.Error(), "database") {
		t.Fatalf("err %v report %+v", err, r)
	}
}

// retiredRoot syncs "claude" and "gt" (gt-1 and claude-9 open, a doc under
// claude), then "claude" leaves the config and gt lists only gt-1, closed.
func retiredRoot(t *testing.T) *env {
	t.Helper()
	e := newEnv(t, "claude", "gt")
	write(t, e.bdDir, "list.json", `[{"id":"gt-1","updated_at":"`+t1+`"},{"id":"claude-9","updated_at":"`+t1+`"}]`)
	write(t, e.bdDir, "show_gt-1.json", show("gt-1", "Dolt hang", "push hung", t1))
	write(t, e.bdDir, "show_claude-9.json", show("claude-9", "Other", "x", t1))
	write(t, e.repo, "docs/a.md", "# A\n\ntext\n")
	if _, err := e.run(t, hmsync.Options{}); err != nil {
		t.Fatal(err)
	}
	e.deps.Roots = e.deps.Roots[1:]
	write(t, e.bdDir, "gt/list.json", `[{"id":"gt-1","updated_at":"`+t2+`"}]`)
	write(t, e.bdDir, "gt/show_gt-1.json", strings.Replace(show("gt-1", "Dolt hang", "push hung", t2), `"status":"open"`, `"status":"closed"`, 1))
	return e
}

func TestSyncDropsARetiredRootsBeadHeldElsewhere(t *testing.T) {
	e := retiredRoot(t)
	if r, err := e.run(t, hmsync.Options{}); err != nil || r.RetiredTombstoned != 1 {
		t.Fatalf("err %v; retired tombstoned %d, want 1", err, r.RetiredTombstoned)
	}
	if ids := live(t, e.s, model.KindBead, "claude"); len(ids) != 1 || ids["claude-9"] == "" {
		t.Fatalf("live beads under claude %v; want only claude-9", ids)
	}
}

func TestSyncKeepsWhatOnlyARetiredRootHolds(t *testing.T) {
	e := retiredRoot(t)
	if _, err := e.run(t, hmsync.Options{}); err != nil {
		t.Fatal(err)
	}
	if ids := live(t, e.s, model.KindBead, "claude"); ids["claude-9"] == "" {
		t.Fatalf("claude-9 held only by claude is not live: %v", ids)
	}
	if ids := live(t, e.s, model.KindDoc, "claude"); len(ids) != 1 {
		t.Fatalf("docs under claude %v; want the one doc kept", ids)
	}
}

func TestNarrowedSyncLeavesRetiredRootsAlone(t *testing.T) {
	for _, o := range []hmsync.Options{{Rig: "gt"}, {Source: "beads"}} {
		e := retiredRoot(t)
		if _, err := e.run(t, o); err != nil || len(live(t, e.s, model.KindBead, "claude")) != 2 {
			t.Fatalf("%+v: err %v; want both claude beads kept", o, err)
		}
	}
}

// Each step of the retire pass that the database can refuse fails the run.
func TestRetiredRootDatabaseFailuresFailTheRun(t *testing.T) {
	for _, row := range []struct{ name, sql, step string }{
		{"rig query", `alter table documents rename column deleted_at to gone_at`, "list bead rigs"},
		{"listing", `alter table documents rename column content_hash to hash_x`, "list bead ids"},
		{"tombstone", `alter table documents add constraint no_tombstone check (deleted_at is null)`, "under retired rig claude"},
	} {
		t.Run(row.name, func(t *testing.T) {
			e := retiredRoot(t)
			if _, err := e.s.Pool().Exec(context.Background(), row.sql); err != nil {
				t.Fatal(err)
			}
			e.deps.Sources = nil // only the retire pass touches documents
			if _, err := e.run(t, hmsync.Options{}); err == nil || !strings.Contains(err.Error(), "database") || !strings.Contains(err.Error(), row.step) {
				t.Fatalf("err %v; want a database error naming %q", err, row.step)
			}
		})
	}
}

// Bumping PipelineVersion re-processes documents whose source did not
// change; otherwise the second sync is a no-op.
func TestPipelineVersionBumpReprocessesUnchangedSources(t *testing.T) {
	e := newEnv(t)
	write(t, e.repo, "docs/a.md", "# A\n\n## S\n\ntext\n")
	if _, err := e.run(t, hmsync.Options{Source: "docs"}); err != nil {
		t.Fatal(err)
	}
	r, err := e.run(t, hmsync.Options{Source: "docs"})
	if d := report(r, "docs", "gt"); err != nil || d.Fetched != 0 || d.Changed != 0 {
		t.Fatalf("same pipeline, same content: %+v", r)
	}
	old := hmsync.PipelineVersion
	hmsync.PipelineVersion = old + "-bumped"
	t.Cleanup(func() { hmsync.PipelineVersion = old })
	r, err = e.run(t, hmsync.Options{Source: "docs"})
	if d := report(r, "docs", "gt"); err != nil || d.Fetched != 1 || d.Changed != 1 {
		t.Fatalf("bumped pipeline must re-fetch and re-process: %+v", r)
	}
	r, err = e.run(t, hmsync.Options{Source: "docs"})
	if d := report(r, "docs", "gt"); err != nil || d.Fetched != 0 {
		t.Fatalf("after the bump settles, back to a no-op: %+v", r)
	}
}

// fixedSource is a source of any kind answering from a map of id → title.
type fixedSource struct {
	kind  model.Kind
	items map[string]string
}

func (f *fixedSource) Name() string     { return "fixed" }
func (f *fixedSource) Kind() model.Kind { return f.kind }
func (f *fixedSource) List(context.Context, config.Root) ([]source.Listing, error) {
	var out []source.Listing
	for id := range f.items {
		out = append(out, source.Listing{ID: id, UpdatedAt: time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)})
	}
	return out, nil
}
func (f *fixedSource) Fetch(_ context.Context, root config.Root, id string) (model.Document, error) {
	return model.Document{Kind: f.kind, Rig: root.Name, SourceID: id, Title: f.items[id], ContentHash: f.items[id],
		Units: []model.Unit{{Text: f.items[id] + " body"}}}, nil
}

// gitSource is a fixedSource that reads git; fail errors List, lists counts calls.
type gitSource struct {
	*fixedSource
	name  string
	fail  bool
	lists int
}

func (g *gitSource) Name() string   { return g.name }
func (g *gitSource) ReadsGit() bool { return true }
func (g *gitSource) List(ctx context.Context, root config.Root) ([]source.Listing, error) {
	g.lists++
	if g.fail {
		return nil, errors.New("git: not a git directory")
	}
	return g.fixedSource.List(ctx, root)
}

// A git-reading source on a tracker-only root is not listed or fetched there,
// records no attempt, and says why; non-git sources and git roots still run.
func TestSyncSkipsGitSourcesOnNoGitRoot(t *testing.T) {
	e := newEnv(t, "repo", "tracker")
	e.deps.Roots[1].NoGit = true
	g := &gitSource{fixedSource: &fixedSource{kind: model.KindCommit, items: map[string]string{"c1": "one"}}, name: "gitx"}
	e.deps.Sources = []source.Source{g,
		&fixedSource{kind: model.KindBead, items: map[string]string{"b1": "one"}}}
	r, err := e.run(t, hmsync.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if s := report(r, "gitx", "tracker"); s.Skipped != "no git directory" || s.Listed != 0 || s.Fetched != 0 || s.Err != "" {
		t.Fatalf("git source on a NoGit root: %+v", s)
	}
	for _, p := range []struct{ src, rig string }{{"gitx", "repo"}, {"fixed", "tracker"}} {
		if s := report(r, p.src, p.rig); s.Skipped != "" || s.Listed != 1 || s.Fetched != 1 || s.Err != "" {
			t.Fatalf("%s/%s must run: %+v", p.src, p.rig, s)
		}
	}
	if g.lists != 1 {
		t.Fatalf("git source listed %d roots; want only the git root", g.lists)
	}
	stats, err := e.s.SourceStats(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if s := stats["gitx/tracker"]; s != nil && s.AttemptedAt != nil {
		t.Fatalf("a skipped pair recorded an attempt: %+v", s)
	}
	if s := stats["fixed/tracker"]; s == nil || s.AttemptedAt == nil {
		t.Fatalf("a pair that ran must record an attempt: %+v", s)
	}
}

// A skipped tracker-only root does not excuse a source that failed on every
// root it actually ran on.
func TestSyncSkipsGitSourcesOnNoGitRootStillFailsWhenOthersFail(t *testing.T) {
	e := newEnv(t, "repo", "tracker")
	e.deps.Roots[1].NoGit = true
	e.deps.Sources = []source.Source{&gitSource{fixedSource: &fixedSource{kind: model.KindCommit}, name: "gitx", fail: true}}
	_, err := e.run(t, hmsync.Options{})
	if err == nil || !strings.Contains(err.Error(), "gitx failed on every rig (1)") {
		t.Fatalf("err = %v; a skip must not count as a run for the failing source", err)
	}
}

// A source's Kind, not its name, decides which documents its listing is
// diffed against and tombstoned under.
func TestSourceKindScopesListingAndTombstones(t *testing.T) {
	e := newEnv(t)
	write(t, e.bdDir, "list.json", `[{"id":"c1","updated_at":"`+t1+`"}]`)
	write(t, e.bdDir, "show_c1.json", show("c1", "A bead sharing a commit's id", "x", t1))
	src := &fixedSource{kind: model.KindCommit, items: map[string]string{"c1": "first", "c2": "second"}}
	e.deps.Sources = append(e.deps.Sources, src)
	if _, err := e.run(t, hmsync.Options{}); err != nil {
		t.Fatal(err)
	}
	if ids := live(t, e.s, model.KindCommit, "gt"); len(ids) != 2 {
		t.Fatalf("commits %v", ids)
	}
	delete(src.items, "c1")
	if _, err := e.run(t, hmsync.Options{Source: "fixed"}); err != nil {
		t.Fatal(err)
	}
	if ids := live(t, e.s, model.KindCommit, "gt"); len(ids) != 1 || ids["c2"] == "" {
		t.Fatalf("after drop: %v", ids)
	}
	if ids := live(t, e.s, model.KindBead, "gt"); len(ids) != 1 || ids["c1"] == "" {
		t.Fatalf("the bead c1 must survive the commit c1's tombstone: %v", ids)
	}
}

func TestUnknownSourceNamesTheKnownOnes(t *testing.T) {
	e := newEnv(t)
	_, err := e.run(t, hmsync.Options{Source: "nope"})
	if err == nil || !strings.Contains(err.Error(), "beads") || !strings.Contains(err.Error(), "docs") {
		t.Fatalf("err = %v", err)
	}
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=T", "-c", "user.email=t@example.com"}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// Commits are listed in full every run; the cursor alone keeps a second
// sync from re-fetching them, and a rewrite tombstones the dropped sha.
func TestCommitSourceSecondSyncFetchesNothingAndRewriteTombstones(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	e := newEnv(t)
	e.deps.Sources = []source.Source{&commits.Commits{Prefixes: []string{"gt"}}}
	git(t, e.repo, "init", "-q")
	git(t, e.repo, "commit", "-q", "--allow-empty", "-m", "first (gt-abc)")
	git(t, e.repo, "commit", "-q", "--allow-empty", "-m", "second")
	old := git(t, e.repo, "rev-parse", "HEAD")

	r, err := e.run(t, hmsync.Options{})
	if c := report(r, "commits", "gt"); err != nil || c.Listed != 2 || c.Fetched != 2 || c.Changed != 2 {
		t.Fatalf("%+v %v", r, err)
	}
	r, err = e.run(t, hmsync.Options{})
	if c := report(r, "commits", "gt"); err != nil || c.Listed != 2 || c.Fetched != 0 {
		t.Fatalf("second sync must fetch nothing: %+v %v", c, err)
	}

	git(t, e.repo, "reset", "-q", "--hard", "HEAD~1")
	git(t, e.repo, "commit", "-q", "--allow-empty", "-m", "second, rewritten")
	r, err = e.run(t, hmsync.Options{})
	if c := report(r, "commits", "gt"); err != nil || c.Fetched != 1 || c.Tombstoned != 1 {
		t.Fatalf("after rewrite: %+v %v", c, err)
	}
	if ids := live(t, e.s, model.KindCommit, "gt"); len(ids) != 2 || ids[old] != "" {
		t.Fatalf("live commits %v; %s must be gone", ids, old)
	}

	// A commit that reaches the clone after the last sync but carries an
	// older committer date (made offline, cherry-picked, rebased) is still
	// fetched: the cursor diffs per id, it is not a time high-water mark.
	cmd := exec.Command("git", "-C", e.repo, "-c", "user.name=T", "-c", "user.email=t@example.com",
		"commit", "-q", "--allow-empty", "-m", "backdated")
	cmd.Env = append(os.Environ(), "GIT_COMMITTER_DATE=2001-01-01T00:00:00Z", "GIT_AUTHOR_DATE=2001-01-01T00:00:00Z")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	r, err = e.run(t, hmsync.Options{})
	if c := report(r, "commits", "gt"); err != nil || c.Fetched != 1 || c.Changed != 1 {
		t.Fatalf("a backdated late commit must be fetched: %+v %v", c, err)
	}
}

// versionedSource is a fixedSource whose renderer has its own version.
type versionedSource struct {
	*fixedSource
	version string
}

func (v versionedSource) Version() string { return v.version }

// Bumping one source's Version re-fetches and re-renders that source's
// documents only; others keep their cursor.
func TestSourceVersionRefetchesOnlyThatSource(t *testing.T) {
	e := newEnv(t)
	write(t, e.bdDir, "list.json", `[{"id":"gt-1","updated_at":"`+t1+`"}]`)
	write(t, e.bdDir, "show_gt-1.json", show("gt-1", "Dolt hang", "push hung", t1))
	src := versionedSource{&fixedSource{kind: model.KindVerdict, items: map[string]string{"v1": "one", "v2": "two"}}, "1"}
	e.deps.Sources = append(e.deps.Sources, src)
	if _, err := e.run(t, hmsync.Options{}); err != nil {
		t.Fatal(err)
	}
	r, _ := e.run(t, hmsync.Options{})
	if report(r, "fixed", "gt").Fetched != 0 {
		t.Fatalf("unchanged version must not refetch: %+v", r)
	}
	src.version = "2"
	e.deps.Sources[len(e.deps.Sources)-1] = src
	r, err := e.run(t, hmsync.Options{})
	if err != nil {
		t.Fatal(err)
	}
	// Re-fetched, but the render did not change, so nothing is re-chunked:
	// the version forces a fetch; the content hash alone decides a change.
	if f := report(r, "fixed", "gt"); f.Fetched != 2 || f.Changed != 0 {
		t.Fatalf("a new source version re-fetches every document, re-chunking only changed ones: %+v", f)
	}
	if b := report(r, "beads", "gt"); b.Fetched != 0 {
		t.Fatalf("other sources keep their cursor: %+v", b)
	}

	// A bump whose render really changed re-chunks what changed.
	src.items["v1"] = "one, rendered anew"
	src.version = "3"
	e.deps.Sources[len(e.deps.Sources)-1] = src
	if r, err = e.run(t, hmsync.Options{}); err != nil {
		t.Fatal(err)
	}
	if f := report(r, "fixed", "gt"); f.Fetched != 2 || f.Changed != 1 {
		t.Fatalf("only the document whose render changed is re-chunked: %+v", f)
	}
}

// A run past its deadline fetches and embeds nothing more, says so, and
// leaves the cursor so the next run does the work.
func TestDeadlineStopsTheRunCleanly(t *testing.T) {
	e := newEnv(t)
	write(t, e.bdDir, "list.json", `[{"id":"gt-1","updated_at":"`+t1+`"}]`)
	write(t, e.bdDir, "show_gt-1.json", show("gt-1", "Dolt hang", "push hung", t1))
	e.deps.Deadline = time.Now().Add(-time.Second)
	r, err := e.run(t, hmsync.Options{})
	if err != nil || !r.BudgetReached || r.Embedded != 0 {
		t.Fatalf("past deadline: %+v %v", r, err)
	}
	if b := report(r, "beads", "gt"); b.Fetched != 0 {
		t.Fatalf("nothing fetched past the deadline: %+v", r)
	}
	e.deps.Deadline = time.Time{}
	r, err = e.run(t, hmsync.Options{})
	if err != nil || r.BudgetReached || report(r, "beads", "gt").Fetched != 1 || r.Embedded == 0 {
		t.Fatalf("the next run does the work: %+v %v", r, err)
	}
}

// The deadline passing partway through one rig's listing: what was fetched
// is recorded, what was skipped is fetched by the next run, and the rig's
// last-synced time does not move for the unfinished run.
func TestDeadlineMidListing(t *testing.T) {
	e := newEnv(t)
	write(t, e.bdDir, "list.json", `[{"id":"gt-1","updated_at":"`+t1+`"},{"id":"gt-2","updated_at":"`+t1+`"}]`)
	write(t, e.bdDir, "show_gt-1.json", show("gt-1", "One", "a", t1))
	write(t, e.bdDir, "show_gt-2.json", show("gt-2", "Two", "b", t1))
	e.deps.Sources = e.deps.Sources[:1] // beads only
	deadline := time.Now()
	calls := 0
	e.deps.Deadline = deadline
	e.deps.Now = func() time.Time { // before the deadline for the rig check and the first fetch, after it from then on
		calls++
		if calls <= 2 {
			return deadline.Add(-time.Minute)
		}
		return deadline.Add(time.Minute)
	}
	r, err := e.run(t, hmsync.Options{})
	if err != nil || !r.BudgetReached || report(r, "beads", "gt").Fetched != 1 {
		t.Fatalf("stopped mid-listing: %+v %v", r, err)
	}
	cur, err := e.s.GetCursor(context.Background(), "beads", "gt")
	if err != nil || !cur.RanAt.IsZero() {
		t.Fatalf("an unfinished run must not count as a sync: %+v %v", cur, err)
	}
	e.deps.Deadline, e.deps.Now = time.Time{}, nil
	r, err = e.run(t, hmsync.Options{})
	if err != nil || report(r, "beads", "gt").Fetched != 1 || r.BudgetReached {
		t.Fatalf("the next run fetches only the skipped one: %+v %v", r, err)
	}
	if ids := live(t, e.s, model.KindBead, "gt"); len(ids) != 2 {
		t.Fatalf("both stored: %v", ids)
	}
}

// pendingDeps is a Deps over a store holding one document whose twenty units
// become twenty chunks with no vectors yet.
func pendingDeps(t *testing.T) hmsync.Deps {
	t.Helper()
	s := testdb.New(t)
	units := make([]model.Unit, 20)
	for i := range units {
		units[i] = model.Unit{Text: strings.Repeat("word ", 60)} // 300 chars: one chunk each
	}
	doc := model.Document{Kind: model.KindBead, Rig: "gt", SourceID: "gt-pending", Title: "Pending", ContentHash: "pending", Units: units}
	if _, _, err := s.UpsertDocument(context.Background(), doc, chunk.Split(doc.Units)); err != nil {
		t.Fatal(err)
	}
	return hmsync.Deps{Store: s, Embedder: stub.Embedder{Dimension: 8, ModelName: "stub"}, Log: io.Discard}
}

type closedGate struct{ asked int }

func (g *closedGate) Acquire(context.Context, gate.Kind, time.Time) (func(), bool, error) {
	g.asked++
	return nil, false, nil
}

type kindGate struct{ kinds []gate.Kind }

func (g *kindGate) Acquire(_ context.Context, k gate.Kind, _ time.Time) (func(), bool, error) {
	g.kinds = append(g.kinds, k)
	return func() {}, true, nil
}

func TestEmbedPendingStopsCleanlyWhenTheGateNeverOpens(t *testing.T) {
	d := pendingDeps(t)
	g := &closedGate{}
	d.Gate, d.Deadline = g, time.Now().Add(500*time.Millisecond)
	done, failed, err := hmsync.EmbedPending(context.Background(), d)
	if err != nil || done != 0 || failed != 0 || g.asked == 0 {
		t.Fatalf("done %d failed %d err %v asked %d", done, failed, err, g.asked)
	}
	n, _ := d.Store.StaleChunks(context.Background(), d.Embedder.Model())
	if n == 0 {
		t.Fatal("chunks must stay pending for the next run")
	}
}

func TestEmbedPendingBatchesOfSixteenAsBatchKind(t *testing.T) {
	d := pendingDeps(t)
	g := &kindGate{}
	d.Gate = g
	done, _, err := hmsync.EmbedPending(context.Background(), d)
	if err != nil || done != 20 {
		t.Fatalf("embedded %d chunks: %v (the fixture holds twenty)", done, err)
	}
	if want := (done + 15) / 16; len(g.kinds) != want {
		t.Fatalf("%d gate acquisitions for %d chunks, want %d (batches of 16)", len(g.kinds), done, want)
	}
	for _, k := range g.kinds {
		if k != gate.Batch {
			t.Fatal("sync embeds must ask as Batch")
		}
	}
}
