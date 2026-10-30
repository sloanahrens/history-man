package eval

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/sloanahrens/history-man/internal/model"
	"github.com/sloanahrens/history-man/internal/provider/jev"
	"github.com/sloanahrens/history-man/internal/query"
	"github.com/sloanahrens/history-man/internal/store"
	"github.com/sloanahrens/history-man/internal/store/testdb"
	hmsync "github.com/sloanahrens/history-man/internal/sync"
)

// secretBead stores gt-4, a bead whose passage holds a password, so a query
// can find text that scrubbing takes away.
func secretBead(t *testing.T, s *store.Store) {
	t.Helper()
	const text = "the deploy password is PASSWORD=hunter2, keep it private"
	ctx := context.Background()
	doc := model.Document{
		Kind: model.KindBead, Rig: "gt", SourceID: "gt-4", Title: "Deploy password",
		Body: "# Deploy password\n\n" + text + "\n", ContentHash: "gt-4",
		Metadata:   model.Metadata{Status: "open", UpdatedAt: "2026-09-10T00:00:00Z"},
		Provenance: model.Provenance{Rig: "gt", ID: "gt-4"},
	}
	if _, _, err := s.UpsertDocument(ctx, doc, []model.Chunk{{Ordinal: 0, Text: text, Provenance: model.Provenance{Field: "description"}}}); err != nil {
		t.Fatal(err)
	}
	rows, err := s.ChunksMissingEmbedding(ctx, testdb.SeedModel, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	e := testdb.SeedEmbedder()
	for _, r := range rows {
		v, _ := e.Embed(ctx, []string{hmsync.EmbedText(r.Title, r.Text)})
		if err := s.PutEmbeddings(ctx, testdb.SeedModel, testdb.SeedDim, []int64{r.ID}, v); err != nil {
			t.Fatal(err)
		}
	}
}

// containsReranker scores a passage 0.9 when it holds the query text and 0
// otherwise, so the answer is exactly the passages carrying the query, and a
// passage that lost it in scrubbing falls below min_score. scrub makes it the
// scrubbed reranker: the same rule jev.Reranker applies before it posts.
type containsReranker struct {
	scrub bool
	calls int
}

func (r *containsReranker) Model() string { return "contains" }

func (r *containsReranker) Rerank(_ context.Context, q string, docs []string) ([]float64, error) {
	r.calls++
	if r.scrub {
		q = jev.Scrub(q)
	}
	scores := make([]float64, len(docs))
	for i, d := range docs {
		if r.scrub {
			d = jev.Scrub(d)
		}
		if q != "" && strings.Contains(d, q) {
			scores[i] = 0.9
		}
	}
	return scores, nil
}

// RunCompare runs the same cases over the same index twice and reports both
// recalls and how many cases changed. The password case is the one that does:
// unscrubbed the query finds gt-4, and scrubbed the passage no longer holds
// the word the query asked for, so the case loses its hit. Both runs go
// through a reranker — plain is the unscrubbed one — so the comparison really
// is scrubbed against unscrubbed rerank requests.
func TestEvalScrubCompare(t *testing.T) {
	s := testdb.New(t)
	testdb.Seed(t, s)
	secretBead(t, s)
	plain, scrub := &containsReranker{}, &containsReranker{scrub: true}
	d := query.Deps{Store: s, Embedder: testdb.SeedEmbedder(), Reranker: plain, MinScore: 0.05}
	cases := []Case{
		{Query: "hunter2", Expected: []string{"gt-4"}, Line: 1},
		{Query: "witness patrol", Expected: []string{"gt-2"}, Line: 2},
	}
	cmp, err := RunCompare(context.Background(), d, scrub, cases, 6, nil)
	if err != nil {
		t.Fatal(err)
	}
	if plain.calls == 0 || scrub.calls == 0 {
		t.Fatalf("both runs must rerank: plain %d calls, scrubbed %d", plain.calls, scrub.calls)
	}
	if cmp.Plain.MeanRecall != 1 {
		t.Errorf("unscrubbed mean recall@%d = %.2f, want 1.00: %+v", cmp.Plain.K, cmp.Plain.MeanRecall, cmp.Plain.Cases)
	}
	if cmp.Scrubbed.MeanRecall != 0.5 {
		t.Errorf("scrubbed mean recall@%d = %.2f, want 0.50: %+v", cmp.Scrubbed.K, cmp.Scrubbed.MeanRecall, cmp.Scrubbed.Cases)
	}
	if cmp.Changed != 1 {
		t.Errorf("changed = %d, want 1: unscrubbed %v scrubbed %v", cmp.Changed, cmp.Plain.Cases[0].Got, cmp.Scrubbed.Cases[0].Got)
	}
	t.Logf("unscrubbed mean recall@%d = %.2f; scrubbed mean recall@%d = %.2f; %d of %d cases changed rank",
		cmp.Plain.K, cmp.Plain.MeanRecall, cmp.Scrubbed.K, cmp.Scrubbed.MeanRecall, cmp.Changed, len(cases))
}

// What --scrub-compare prints: both recalls and the changed count, and no
// case text, so the lines can be pasted into a decision without leaking the
// queries they measured.
func TestCompareSummary(t *testing.T) {
	cmp := Compare{
		Plain:    Result{K: 6, MeanRecall: 0.86, Cases: make([]CaseResult, 50)},
		Scrubbed: Result{K: 6, MeanRecall: 0.84, Cases: make([]CaseResult, 50)},
		Changed:  3,
	}
	const want = "unscrubbed: mean recall@6 = 0.86 (n=50)\n" +
		"scrubbed:   mean recall@6 = 0.84 (n=50)\n" +
		"3 of 50 cases changed rank\n"
	if got := cmp.Summary(); got != want {
		t.Fatalf("summary:\n got %q\nwant %q", got, want)
	}
}

// The JSON form holds the summary's figures and nothing of the cases: the
// Compare itself carries every query, so encoding it would defeat the reason
// the switch exists.
func TestCompareNumbers(t *testing.T) {
	cases := []CaseResult{{Query: "hunter2", Got: []string{"gt-4"}, Recall: 1}}
	cmp := Compare{
		Plain:    Result{K: 6, MeanRecall: 0.86, Cases: cases},
		Scrubbed: Result{K: 6, MeanRecall: 0.84, Cases: cases},
		Changed:  3,
	}
	n := cmp.Numbers()
	if n.K != 6 || n.Unscrubbed != 0.86 || n.Scrubbed != 0.84 || n.Cases != 1 || n.Changed != 3 {
		t.Fatalf("numbers %+v", n)
	}
	b, err := json.Marshal(n)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "hunter2") {
		t.Fatalf("the numbers carried case text: %s", b)
	}
}

// The plain reranker and the scrubbed one are the same rules twice over; a
// run with no secret to scrub must report the same recall and no change, so
// the count means what it says.
func TestEvalScrubCompareUnchanged(t *testing.T) {
	s := testdb.New(t)
	testdb.Seed(t, s)
	plain, scrub := &containsReranker{}, &containsReranker{scrub: true}
	d := query.Deps{Store: s, Embedder: testdb.SeedEmbedder(), Reranker: plain, MinScore: 0.05}
	cases := []Case{{Query: "witness patrol", Expected: []string{"gt-2"}, Line: 1}}
	cmp, err := RunCompare(context.Background(), d, scrub, cases, 6, nil)
	if err != nil {
		t.Fatal(err)
	}
	if cmp.Plain.MeanRecall != 1 || cmp.Scrubbed.MeanRecall != 1 || cmp.Changed != 0 {
		t.Fatalf("plain %.2f scrubbed %.2f changed %d, want 1.00/1.00/0", cmp.Plain.MeanRecall, cmp.Scrubbed.MeanRecall, cmp.Changed)
	}
}
