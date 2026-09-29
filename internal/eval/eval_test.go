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
	r, err := Run(context.Background(), d, cases, 6)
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
	if _, err := Run(context.Background(), d, []Case{{Query: "dolt", Expected: []string{"gt-1"}, Line: 1}}, 6); err == nil {
		t.Fatal("want an error")
	}
}

// "rig:id" matches only that rig's hit; a bare id matches any rig.
func TestQualifiedExpectedIDs(t *testing.T) {
	s := testdb.New(t)
	testdb.Seed(t, s)
	d := query.Deps{Store: s, Embedder: testdb.SeedEmbedder(), Reranker: stub.Reranker{}, MinScore: 0.05}
	cases := []Case{{Query: "dolt hang", Expected: []string{"gt:gt-1"}, Line: 1}, {Query: "dolt hang", Expected: []string{"om:gt-1"}, Line: 2}}
	r, err := Run(context.Background(), d, cases, 6)
	if err != nil || r.Cases[0].Recall != 1 || r.Cases[1].Recall != 0 || r.Cases[0].Got[0] != "gt:gt-1" {
		t.Fatalf("%+v %v", r, err)
	}
}

func TestNoCasesIsZeroNotNaN(t *testing.T) {
	r, err := Run(context.Background(), query.Deps{}, nil, 6)
	if err != nil || r.MeanRecall != 0 || r.Cases == nil {
		t.Fatalf("%+v %v", r, err)
	}
}
