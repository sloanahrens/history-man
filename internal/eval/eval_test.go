package eval

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/sloanahrens/history-man/internal/provider/stub"
	"github.com/sloanahrens/history-man/internal/query"
	"github.com/sloanahrens/history-man/internal/store/testdb"
)

func golden(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "g.jsonl")
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestEvalRecallAtK(t *testing.T) {
	s := testdb.New(t)
	testdb.Seed(t, s)
	d := query.Deps{Store: s, Embedder: testdb.SeedEmbedder(), Reranker: stub.Reranker{}, MinScore: 0.05}
	cases, err := Load(golden(t, "# comment\n{\"query\":\"dolt hang\",\"expected\":[\"gt-1\"]}\n\n{\"query\":\"witness\",\"expected\":[\"gt-2\",\"gt-999\",\"gt-2\"]}\n"+
		`{"query":"dolt","expected":["gt-1"],"filters":{"status":["open"]}}`+"\n"))
	if err != nil || len(cases) != 3 {
		t.Fatalf("%v %v", cases, err)
	}
	r, err := Run(context.Background(), d, cases, 6, nil)
	if err != nil {
		t.Fatal(err)
	}
	// case 3: gt-1 is closed, so the status filter must exclude it.
	if r.Cases[0].Recall != 1 || r.Cases[1].Recall != 0.5 || r.Cases[2].Recall != 0 || r.MeanRecall != 0.5 {
		t.Fatalf("%+v", r)
	}
}

func TestLoadRejectsWeakOrMisspeltCases(t *testing.T) {
	for name, content := range map[string]string{
		"no expected":     `{"query":"x","expected":[]}`,
		"no query":        `{"query":" ","expected":["a"]}`,
		"misspelt filter": `{"query":"x","expected":["a"],"filters":{"statuses":["open"]}}`,
		"unknown key":     `{"query":"x","expect":["a"]}`,
		"bad json":        `{"query":`,
		"trailing text":   `{"query":"x","expected":["a"]} junk`,
	} {
		if _, err := Load(golden(t, content+"\n")); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}

type brokenReranker struct{}

func (brokenReranker) Model() string { return "x" }
func (brokenReranker) Rerank(context.Context, string, []string) ([]float64, error) {
	return nil, errors.New("down")
}

// A provider failure stops the run: it is not a recall of 0.
func TestRunFailsOnQueryError(t *testing.T) {
	s := testdb.New(t)
	testdb.Seed(t, s)
	d := query.Deps{Store: s, Embedder: testdb.SeedEmbedder(), Reranker: brokenReranker{}}
	if _, err := Run(context.Background(), d, []Case{{Query: "dolt", Expected: []string{"gt-1"}, Line: 1}}, 6, nil); err == nil {
		t.Fatal("want an error")
	}
}

// "rig:id" matches only that rig's hit; a bare id matches any rig.
func TestQualifiedExpectedIDs(t *testing.T) {
	s := testdb.New(t)
	testdb.Seed(t, s)
	d := query.Deps{Store: s, Embedder: testdb.SeedEmbedder(), Reranker: stub.Reranker{}, MinScore: 0.05}
	cases := []Case{{Query: "dolt hang", Expected: []string{"gt:gt-1"}, Line: 1}, {Query: "dolt hang", Expected: []string{"om:gt-1"}, Line: 2}}
	r, err := Run(context.Background(), d, cases, 6, nil)
	if err != nil || r.Cases[0].Recall != 1 || r.Cases[1].Recall != 0 || r.Cases[0].Got[0] != "gt:gt-1" {
		t.Fatalf("%+v %v", r, err)
	}
}

func TestNoCasesIsZeroNotNaN(t *testing.T) {
	r, err := Run(context.Background(), query.Deps{}, nil, 6, nil)
	if err != nil || r.MeanRecall != 0 || r.Cases == nil {
		t.Fatalf("%+v %v", r, err)
	}
}

func TestLoadChangeCases(t *testing.T) {
	cases, err := Load(golden(t, `{"change":"gastown:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa..bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","bead":["gt-1"],"expected":["gastown:x"]}`+"\n"))
	if err != nil || len(cases) != 1 || cases[0].Change == nil || cases[0].Change.Rig != "gastown" ||
		cases[0].Change.Range != "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa..bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb" || len(cases[0].Beads) != 1 {
		t.Fatalf("%+v %v", cases, err)
	}
	for _, bad := range []string{
		`{"query":"q","change":"gastown:a..b","expected":["x"]}`,
		`{"change":"a..b","expected":["x"]}`,
		`{"change":"gastown:abc","expected":["x"]}`,
		`{"change":"gastown:a..b","expected":["x"],"filters":{"rig":["gt"]}}`,
		`{"query":"q","bead":["gt-1"],"expected":["x"]}`,
		`{"change":"gastown:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa..bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","expected":[]}`,
		`{"change":"gastown:HEAD~1..HEAD","expected":["x"]}`,
		`{"change":"gastown:--output=/tmp/x..bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","expected":["x"]}`,
	} {
		if _, err := Load(golden(t, bad+"\n")); err == nil {
			t.Fatalf("%s: want an error", bad)
		}
	}
}

const evalPatch = "diff --git a/dolt.go b/dolt.go\n--- a/dolt.go\n+++ b/dolt.go\n@@ -1 +1,2 @@ func Push() {\n x\n+y\n"

// A change case runs hm context over what the reader returns, and the run
// reports recall per type of case.
func TestRunChangeCases(t *testing.T) {
	s := testdb.New(t)
	testdb.Seed(t, s)
	d := query.Deps{Store: s, Embedder: testdb.SeedEmbedder(), Reranker: stub.Reranker{}, MinScore: 0}
	cases, err := Load(golden(t, `{"change":"gt:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa..bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","expected":["gt:gt-2"]}`+"\n"+`{"query":"dolt hang","expected":["gt-1"]}`+"\n"))
	if err != nil {
		t.Fatal(err)
	}
	var asked Change
	rc := func(_ context.Context, c Change) ([]byte, []string, []string, error) {
		asked = c
		return []byte(evalPatch), []string{"witness: stop the idle loop (gt-2)"}, []string{"b"}, nil
	}
	r, err := Run(context.Background(), d, cases, 6, rc)
	if err != nil {
		t.Fatal(err)
	}
	if asked != (Change{Rig: "gt", Range: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa..bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"}) || r.Cases[0].Change != "gt:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa..bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb" || r.Cases[0].Recall != 1 {
		t.Fatalf("asked %+v, result %+v", asked, r.Cases[0])
	}
	if r.ByType["change"].N != 1 || r.ByType["query"].N != 1 || r.ByType["change"].MeanRecall != 1 {
		t.Fatalf("by type %+v", r.ByType)
	}
	if _, err := Run(context.Background(), d, cases[:1], 6, nil); err == nil {
		t.Fatal("a change case with no reader is an error")
	}
	failing := func(context.Context, Change) ([]byte, []string, []string, error) {
		return nil, nil, nil, errors.New("no such range")
	}
	if _, err := Run(context.Background(), d, cases[:1], 6, failing); err == nil {
		t.Fatal("a reader failure is an error, not a miss")
	}
}
