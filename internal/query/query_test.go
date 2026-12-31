package query

import (
	"context"
	"errors"
	"math"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/sloanahrens/history-man/internal/gate"
	"github.com/sloanahrens/history-man/internal/model"
	"github.com/sloanahrens/history-man/internal/provider/jev"
	"github.com/sloanahrens/history-man/internal/provider/stub"
	"github.com/sloanahrens/history-man/internal/store"
	"github.com/sloanahrens/history-man/internal/store/testdb"
	hmsync "github.com/sloanahrens/history-man/internal/sync"
)

func deps(t *testing.T) Deps {
	t.Helper()
	s := testdb.New(t)
	testdb.Seed(t, s)
	return Deps{Store: s, Embedder: testdb.SeedEmbedder(), Reranker: stub.Reranker{}, MinScore: 0.05}
}

func TestQueryReturnsRerankedParentsWithProvenance(t *testing.T) {
	d := deps(t)
	ctx := context.Background()
	hits, err := Query(ctx, d, "dolt server hang", model.Filter{}, 6)
	if err != nil || len(hits) == 0 {
		t.Fatalf("%v %v", hits, err)
	}
	h := hits[0]
	if h.ID != "gt-1" || h.Rank != 1 || h.Provenance.Rig != "gt" || h.ChildProvenance.Field != "description" || !strings.Contains(h.Body, "lock file") {
		t.Fatalf("%+v", h)
	}
	if hits, _ = Query(ctx, d, "dolt", model.Filter{Statuses: []string{"open"}}, 6); len(hits) != 1 || hits[0].ID != "gt-3" {
		t.Fatalf("filtered: %+v", hits)
	}
	hits, err = Query(ctx, d, "zzz nothing", model.Filter{}, 6)
	if err != nil || hits == nil || len(hits) != 0 {
		t.Fatalf("an unrelated query is an empty, non-nil result: %#v %v", hits, err)
	}
	if hits, _ = Query(ctx, d, "dolt", model.Filter{}, 1); len(hits) != 1 {
		t.Fatalf("limit: %+v", hits)
	}
}

// The reranker reads the matched passage with its title, never a whole
// parent, so a cross-encoder with a small window never sees 8000 bytes.
func TestRerankerReadsTitledPassages(t *testing.T) {
	d := deps(t)
	rec := &recordingReranker{}
	d.Reranker = rec
	if _, err := Query(context.Background(), d, "dolt server hang", model.Filter{}, 6); err != nil {
		t.Fatal(err)
	}
	if len(rec.docs) == 0 {
		t.Fatal("reranker not called")
	}
	for _, p := range rec.docs {
		if !strings.HasPrefix(p, "Dolt ") && !strings.HasPrefix(p, "Witness ") || strings.Contains(p, "# ") {
			t.Fatalf("passage %q is not title + child", p)
		}
	}
}

type recordingReranker struct {
	docs  []string
	query string
}

func (r *recordingReranker) Model() string { return "rec" }
func (r *recordingReranker) Rerank(ctx context.Context, q string, docs []string) ([]float64, error) {
	r.docs, r.query = append(r.docs, docs...), q
	return stub.Reranker{}.Rerank(ctx, q, docs)
}

type failingReranker struct{ scores int }

func (failingReranker) Model() string { return "fail" }
func (f failingReranker) Rerank(_ context.Context, _ string, docs []string) ([]float64, error) {
	if f.scores < 0 {
		return nil, errors.New("rerank runtime down")
	}
	return make([]float64, f.scores), nil
}

type failingEmbedder struct{ stub.Embedder }

func (failingEmbedder) Embed(context.Context, []string) ([][]float32, error) {
	return nil, errors.New("embed runtime down")
}

// A provider failure is an error, never an empty successful result.
func TestProviderFailuresAreErrors(t *testing.T) {
	d := deps(t)
	ctx := context.Background()
	bad := d
	bad.Reranker = failingReranker{scores: -1}
	if _, err := Query(ctx, bad, "dolt", model.Filter{}, 6); err == nil {
		t.Fatal("reranker failure must be an error")
	}
	bad.Reranker = failingReranker{scores: 0}
	if _, err := Query(ctx, bad, "dolt", model.Filter{}, 6); err == nil {
		t.Fatal("wrong score count must be an error")
	}
	bad = d
	bad.Embedder = failingEmbedder{testdb.SeedEmbedder()}
	if _, err := Query(ctx, bad, "dolt", model.Filter{}, 6); err == nil {
		t.Fatal("embedder failure must be an error")
	}
}

func TestCapBytesNeverSplitsARune(t *testing.T) {
	s := strings.Repeat("é", 10) // 2 bytes each
	if got := capBytes(s, 5); !utf8.ValidString(got) || len(got) != 4 {
		t.Fatalf("%q", got)
	}
	if got := capBytes("short", 100); got != "short" {
		t.Fatalf("%q", got)
	}
}

// Candidates found by search but gone by load time (a sync replaced them)
// are an error, not an empty answer, and the reranker is not called with
// nothing; a partial loss just shrinks the answer.
func TestCandidatesVanishingBeforeLoad(t *testing.T) {
	rec := &recordingReranker{}
	d := Deps{Reranker: rec, MinScore: 0}
	fused := []store.Scored{{ChunkID: 1, DocID: 10}, {ChunkID: 2, DocID: 20}}
	if _, err := rerankAndCut(context.Background(), d, "q", fused, map[int64]model.Hit{}, 6); err == nil || len(rec.docs) != 0 {
		t.Fatalf("all vanished: err %v, reranker saw %d", err, len(rec.docs))
	}
	h := model.Hit{ID: "x", Title: "T"}
	h.SetIDs(20, 2, "q text")
	hits, err := rerankAndCut(context.Background(), d, "q", fused, map[int64]model.Hit{2: h}, 6)
	if err != nil || len(hits) != 1 || hits[0].ID != "x" || hits[0].Rank != 1 {
		t.Fatalf("one vanished: %+v %v", hits, err)
	}
}

// A model with no vectors over existing chunks is an error, not a quietly
// full-text-only answer; an empty store is just an empty answer.
func TestQueryRefusesAModelWithNoVectors(t *testing.T) {
	d := deps(t)
	d.Embedder = stub.Embedder{Dimension: testdb.SeedDim, ModelName: "other-model"}
	if _, err := Query(context.Background(), d, "dolt", model.Filter{}, 6); err == nil || !strings.Contains(err.Error(), "hm sync") {
		t.Fatalf("err %v", err)
	}
	empty := Deps{Store: testdb.New(t), Embedder: d.Embedder, Reranker: stub.Reranker{}}
	if hits, err := Query(context.Background(), empty, "dolt", model.Filter{}, 6); err != nil || len(hits) != 0 {
		t.Fatalf("empty store: %v %v", hits, err)
	}
}

// The query prefix reaches the embedder only; full-text search and the
// reranker get the bare query.
func TestQueryPrefixIsForTheEmbedderOnly(t *testing.T) {
	d := deps(t)
	rec := &recordingEmbedder{Embedder: testdb.SeedEmbedder()}
	rr := &recordingReranker{}
	d.Embedder, d.Reranker, d.QueryPrefix = rec, rr, "Instruct: find it\nQuery:"
	hits, err := Query(context.Background(), d, "dolt hang", model.Filter{}, 6)
	if err != nil || len(hits) == 0 || hits[0].ID != "gt-1" {
		t.Fatalf("%+v %v", hits, err)
	}
	if len(rec.texts) != 1 || rec.texts[0] != "Instruct: find it\nQuery:dolt hang" || rr.query != "dolt hang" {
		t.Fatalf("embedded %q, reranked %q", rec.texts, rr.query)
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

// Retrieval agreement outvotes a small reranker gap: two near-certain hits
// order by their fused rank, but a clear reranker preference still wins.
func TestRerankBlendBreaksNearCertainGaps(t *testing.T) {
	if !(sortKey(0.995, 1.0, 1.0) > sortKey(0.999, 0.2, 1.0)) {
		t.Fatal("a near-certain hit retrieval ranks first must beat a slightly surer one it ranks last")
	}
	if !(sortKey(0.9, 0.2, 1.0) > sortKey(0.01, 1.0, 1.0)) {
		t.Fatal("a clear reranker preference must still win over retrieval rank")
	}
	for _, k := range []float64{sortKey(1, 1, 1), sortKey(0, 1, 1), sortKey(1, 0, 0)} {
		if math.IsInf(k, 0) || math.IsNaN(k) {
			t.Fatal("scores of exactly 0 or 1 must stay finite")
		}
	}
}

// A doc copied between repos takes one slot, the best-ranked copy's; beads
// with identical text stay separate records.
func TestCopiedDocsTakeOneSlotBeadsDoNot(t *testing.T) {
	d := Deps{Reranker: stub.Reranker{}, MinScore: 0}
	fused := []store.Scored{{ChunkID: 1, DocID: 10, Score: 0.01}, {ChunkID: 2, DocID: 20, Score: 0.03},
		{ChunkID: 3, DocID: 30, Score: 0.02}, {ChunkID: 4, DocID: 40, Score: 0.02}}
	mk := func(kind model.Kind, id, rig, body string, cid int64) model.Hit {
		h := model.Hit{Kind: kind, ID: id, Rig: rig, Title: "Design", Body: body, Provenance: model.Provenance{Path: id}}
		h.SetIDs(cid*10, cid, "design text")
		return h
	}
	loaded := map[int64]model.Hit{
		1: mk(model.KindDoc, "docs/d.md", "hm", "same body", 1),
		2: mk(model.KindDoc, "docs/d.md", ".claude", "same body", 2), // best fused: this copy survives
		3: mk(model.KindBead, "gt-1", "gt", "templated", 3),
		4: mk(model.KindBead, "gt-2", "gt", "templated", 4),
	}
	hits, err := rerankAndCut(context.Background(), d, "design", fused, loaded, 6)
	if err != nil || len(hits) != 3 {
		t.Fatalf("%+v %v", hits, err)
	}
	for _, h := range hits {
		if h.Kind == model.KindDoc && h.Rig != ".claude" {
			t.Fatalf("the best-ranked copy must survive: %+v", hits)
		}
	}
}

// The reranker reads at most RerankCandidates passages of at most
// RerankMaxBytes each: rerank time is linear in both (2026-10-01 sweep).
func TestRerankerReadsTopCandidatesOnly(t *testing.T) {
	d := deps(t)
	rec := &recordingReranker{}
	d.Reranker = rec
	if _, err := Query(context.Background(), d, "dolt server hang witness lock", model.Filter{}, 6); err != nil {
		t.Fatal(err)
	}
	if len(rec.docs) == 0 || len(rec.docs) > RerankCandidates {
		t.Fatalf("reranked %d passages, want 1..%d", len(rec.docs), RerankCandidates)
	}
	for _, p := range rec.docs {
		if n := len(p); n > RerankMaxBytes {
			t.Fatalf("passage of %d bytes over %d", n, RerankMaxBytes)
		}
	}
	if RerankCandidates != 30 || RerankMaxBytes != 800 {
		t.Fatalf("defaults %d/%d, want 30/800", RerankCandidates, RerankMaxBytes)
	}
}

type neverGate struct{}

func (neverGate) Acquire(context.Context, gate.Kind, time.Time) (func(), bool, error) {
	return nil, false, nil
}

type countingGate struct{ acquired, released int }

func (g *countingGate) Acquire(context.Context, gate.Kind, time.Time) (func(), bool, error) {
	g.acquired++
	return func() { g.released++ }, true, nil
}

func TestNoSlotBeforeDeadlineGivesDegradedFusedOrder(t *testing.T) {
	d := deps(t)
	rec := &recordingReranker{}
	d.Reranker, d.Gate, d.Deadline = rec, neverGate{}, time.Now().Add(2*time.Second)
	d.Trace = &Trace{}
	hits, err := Query(context.Background(), d, "dolt server hang", model.Filter{}, 6)
	if err != nil || len(hits) == 0 {
		t.Fatalf("%v %v", hits, err)
	}
	if len(rec.docs) != 0 {
		t.Fatal("a degraded answer must not call the reranker")
	}
	for i, h := range hits {
		if h.Reranked || h.Synthetic || h.Rank != i+1 || (i > 0 && h.Score > hits[i-1].Score) {
			t.Fatalf("hit %d: %+v", i, h)
		}
	}
	if d.Trace.Outcome != OutcomeDegraded {
		t.Fatalf("outcome %q", d.Trace.Outcome)
	}
}

// redactingReranker is the hosted client's shape at the query seam: Redact is
// its rule list, and Rerank posts the scrubbed text it was given, as
// rerankBatch does. posted is what would leave the machine.
type redactingReranker struct{ posted []string }

func (r *redactingReranker) Model() string { return "redacting" }

func (r *redactingReranker) Redact(s string) string { return jev.Scrub(s) }

func (r *redactingReranker) Rerank(_ context.Context, _ string, docs []string) ([]float64, error) {
	r.posted = make([]string, len(docs))
	for i, d := range docs {
		r.posted[i] = jev.Scrub(d)
	}
	scores := make([]float64, len(docs))
	for i := range scores {
		scores[i] = 0.9
	}
	return scores, nil
}

// A secret that crosses the 800-byte cut is scrubbed before the cut: cut
// first and the request carries the first characters of the secret, which no
// rule matches, so the switch would leak exactly what it exists to remove.
func TestScrubRunsBeforeThePassageIsCut(t *testing.T) {
	const (
		jwt   = "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0In0.dBjftJeZ4CVPmB92K27uhbUJU1p1r_wW1gFWFOEjXk"
		title = "Deploy notes"
	)
	// The jwt starts 20 characters before the cut, so a cut-first order leaves
	// its first 20 characters in the request. The space is the word boundary
	// the jwt rule needs.
	pad := RerankMaxBytes - 20 - len(title) - len("\n\n") - 1
	child := strings.Repeat("a", pad) + " " + jwt

	var h model.Hit
	h.ID, h.Rig, h.Title = "gt-1", "gt", title
	h.SetIDs(10, 1, child)
	rec := &redactingReranker{}
	d := Deps{Reranker: rec}
	fused := []store.Scored{{ChunkID: 1, DocID: 10, Score: 0.01}}
	if _, err := rerankAndCut(context.Background(), d, "deploy", fused, map[int64]model.Hit{1: h}, 6); err != nil {
		t.Fatal(err)
	}
	if len(rec.posted) != 1 {
		t.Fatalf("%d passages posted, want 1", len(rec.posted))
	}
	posted := rec.posted[0]
	if len(posted) > RerankMaxBytes {
		t.Fatalf("posted %d bytes, over the %d window", len(posted), RerankMaxBytes)
	}
	if !strings.Contains(posted, "[redacted jwt]") {
		tail := posted[max(0, len(posted)-40):]
		t.Fatalf("the passage holds no redacted jwt: it ends %q", tail)
	}
	for i := 0; i+6 <= len(jwt); i++ {
		if frag := jwt[i : i+6]; strings.Contains(posted, frag) {
			t.Fatalf("the posted passage carries %q, a fragment of the jwt", frag)
		}
	}
}

// The cut is a byte bound: 600 two-byte runes are 1200 bytes and only 600
// runes, so a rune count would let the uncut passage through.
func TestAPassageIsCutAtAByteBound(t *testing.T) {
	t.Parallel()
	var h model.Hit
	h.ID, h.Rig = "gt-2", "gt"
	h.SetIDs(10, 2, strings.Repeat("é", 600))
	rec := &recordingReranker{}
	d := Deps{Reranker: rec}
	fused := []store.Scored{{ChunkID: 2, DocID: 10, Score: 0.01}}
	if _, err := rerankAndCut(context.Background(), d, "deploy", fused, map[int64]model.Hit{2: h}, 6); err != nil {
		t.Fatal(err)
	}
	if len(rec.docs) != 1 {
		t.Fatalf("%d passages posted, want 1", len(rec.docs))
	}
	p := rec.docs[0]
	if len(p) > 800 || len(p) < 790 {
		t.Fatalf("passage of %d bytes, want 790..800", len(p))
	}
	if !utf8.ValidString(p) {
		t.Fatalf("passage is not valid UTF-8: %q", p)
	}
}

// A caller that forgot its reranker is a bug, not a degrade: answering
// unreranked here would hide the missing reranker behind an answer that looks
// scored. Only GPU contention degrades.
func TestNoRerankerIsAnError(t *testing.T) {
	d := Deps{MinScore: 0.05, Trace: &Trace{}}
	fused := []store.Scored{{ChunkID: 1, DocID: 10, Score: 0.01}}
	loaded := map[int64]model.Hit{1: {Kind: model.KindBead, ID: "gt-1", Rig: "gt", Title: "Bead", Body: "body"}}
	hits, err := rerankAndCut(context.Background(), d, "dolt", fused, loaded, 6)
	if err == nil || !strings.Contains(err.Error(), "no reranker configured") {
		t.Fatalf("err %v, want the missing-reranker error", err)
	}
	if hits != nil || d.Trace.Outcome == OutcomeDegraded {
		t.Fatalf("hits %v outcome %q, want no answer and no degraded mark", hits, d.Trace.Outcome)
	}
}

// A reranker that fails outright is an error even under a deadline: only
// GPU contention degrades, so a down reranker is never invisible. The slot
// it held is still released.
func TestRerankProviderFailureWithDeadlineIsAnError(t *testing.T) {
	d := deps(t)
	g := &countingGate{}
	d.Reranker, d.Gate, d.Deadline = failingReranker{scores: -1}, g, time.Now().Add(5*time.Second)
	d.Trace = &Trace{}
	if _, err := Query(context.Background(), d, "dolt", model.Filter{}, 6); err == nil {
		t.Fatal("a reranker that fails must be an error, deadline or not")
	}
	if g.acquired != 1 || g.released != 1 {
		t.Fatalf("gate %+v", g)
	}
	if d.Trace.Outcome == OutcomeDegraded {
		t.Fatalf("a provider failure is not degraded: outcome %q", d.Trace.Outcome)
	}
}

// A wrong score count is provider misbehaviour, not contention: an error
// even under a deadline.
func TestWrongScoreCountIsAnErrorUnderADeadline(t *testing.T) {
	d := deps(t)
	d.Gate, d.Deadline = &countingGate{}, time.Now().Add(5*time.Second)
	d.Reranker = failingReranker{scores: 0}
	if _, err := Query(context.Background(), d, "dolt", model.Filter{}, 6); err == nil {
		t.Fatal("a wrong score count must be an error")
	}
}

// A reranker that starts but outruns the deadline is contention, not
// failure: degrade, and release the slot.
type blockingReranker struct{}

func (blockingReranker) Model() string { return "block" }
func (blockingReranker) Rerank(ctx context.Context, _ string, _ []string) ([]float64, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestRerankOverrunDegradesAndReleases(t *testing.T) {
	d := deps(t)
	g := &countingGate{}
	d.Reranker, d.Gate, d.Deadline = blockingReranker{}, g, time.Now().Add(150*time.Millisecond)
	d.Trace = &Trace{}
	hits, err := Query(context.Background(), d, "dolt server hang", model.Filter{}, 6)
	if err != nil || len(hits) == 0 || hits[0].Reranked || hits[0].Synthetic {
		t.Fatalf("%+v %v", hits, err)
	}
	if g.acquired != 1 || g.released != 1 {
		t.Fatalf("gate %+v", g)
	}
	if d.Trace.Outcome != OutcomeDegraded {
		t.Fatalf("outcome %q", d.Trace.Outcome)
	}
}

func TestFullPathMarksHitsReranked(t *testing.T) {
	d := deps(t)
	g := &countingGate{}
	d.Gate, d.Deadline = g, time.Now().Add(5*time.Second)
	hits, err := Query(context.Background(), d, "dolt server hang", model.Filter{}, 6)
	if err != nil || len(hits) == 0 || !hits[0].Reranked || g.released != 1 {
		t.Fatalf("%+v %v %+v", hits, err, g)
	}
}

type slowEmbedder struct{ stub.Embedder }

func (s slowEmbedder) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestEmbedPastDeadlineIsBusy(t *testing.T) {
	d := deps(t)
	d.Embedder = slowEmbedder{testdb.SeedEmbedder()}
	d.Deadline = time.Now().Add(100 * time.Millisecond)
	if _, err := Query(context.Background(), d, "dolt", model.Filter{}, 6); !errors.Is(err, ErrBusy) {
		t.Fatalf("got %v, want ErrBusy", err)
	}
}

// faultEmbedder fails at once with a fixed error, so a test can tell a
// provider fault from a deadline that ran out.
type faultEmbedder struct {
	stub.Embedder // Model and Dim, which an embed failure never reaches
	err           error
}

func (f faultEmbedder) Embed(context.Context, []string) ([][]float32, error) {
	return nil, f.err
}

// A provider fault under a deadline is the embedder's error, not contention:
// only a deadline that has already expired makes it ErrBusy, so a down
// embedder never reads as a busy one.
func TestEmbedErrorUnderDeadlineIsNotBusy(t *testing.T) {
	sentinel := errors.New("embed runtime down")
	cases := []struct {
		name     string
		deadline time.Time
	}{
		{"deadline ahead", time.Now().Add(time.Hour)},
		{"no deadline", time.Time{}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			// A bare Deps: the embed fails before Query reads the store, so
			// this branch needs no database and runs without a container.
			d := Deps{Embedder: faultEmbedder{err: sentinel}, Deadline: c.deadline, Trace: &Trace{}}
			_, err := Query(context.Background(), d, "dolt", model.Filter{}, 6)
			if !errors.Is(err, sentinel) {
				t.Fatalf("got %v, want the embedder's error", err)
			}
			if errors.Is(err, ErrBusy) {
				t.Fatalf("a provider fault under a deadline reported as ErrBusy: %v", err)
			}
			if d.Trace.Outcome == OutcomeBusy {
				t.Fatalf("trace outcome %q for an embedder fault", d.Trace.Outcome)
			}
		})
	}
}

// TestQueryDocRigs: DocRigs keeps a gone rig's docs out unless Rigs names it; its other kinds still answer.
func TestQueryDocRigs(t *testing.T) {
	t.Parallel()
	d := deps(t)
	for id, k := range map[string]model.Kind{"gt-doc": model.KindDoc, "gone-doc": model.KindDoc, "gone-bead": model.KindBead, "gone-verdict": model.KindVerdict, "gone-commit": model.KindCommit} {
		rig := strings.SplitN(id, "-", 2)[0]
		doc := model.Document{Kind: k, Rig: rig, SourceID: id, Title: "overseer check cron", Body: "overseer check cron " + rig, ContentHash: id, Provenance: model.Provenance{Rig: rig, ID: id, Path: id}}
		if _, _, err := d.Store.UpsertDocument(context.Background(), doc, []model.Chunk{{Ordinal: 0, Text: "overseer check cron " + rig}}); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := hmsync.EmbedPending(context.Background(), hmsync.Deps{Store: d.Store, Embedder: d.Embedder, Log: &discard{}}); err != nil {
		t.Fatal(err)
	}
	d.DocRigs = []string{"gt"}
	for name, tc := range map[string]struct {
		f    model.Filter
		want string
	}{
		"DocRigs gt": {model.Filter{}, "gone-bead,gone-commit,gone-verdict,gt-doc"},
		"Rigs gone":  {model.Filter{Rigs: []string{"gone"}}, "gone-bead,gone-commit,gone-doc,gone-verdict"},
	} {
		hits, err := Query(context.Background(), d, "overseer check cron", tc.f, 20)
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, h := range hits {
			ids = append(ids, h.ID)
		}
		slices.Sort(ids)
		if got := strings.Join(ids, ","); got != tc.want {
			t.Fatalf("%s: got %s, want %s", name, got, tc.want)
		}
	}
}
