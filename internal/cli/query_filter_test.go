package cli

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/sloanahrens/history-man/internal/config"
	"github.com/sloanahrens/history-man/internal/model"
	"github.com/sloanahrens/history-man/internal/provider"
	"github.com/sloanahrens/history-man/internal/store"
)

// refusalEmbedder and refusalReranker fail and count: a refusal test reads the
// counts, where a zero says the query path never reached them.
type refusalEmbedder struct{ calls int }

func (c *refusalEmbedder) Embed(context.Context, []string) ([][]float32, error) {
	c.calls++
	return nil, errors.New("embedded")
}
func (c *refusalEmbedder) Model() string { return "refusal" }
func (c *refusalEmbedder) Dim() int      { return 8 }

type refusalReranker struct{ calls int }

func (c *refusalReranker) Rerank(context.Context, string, []string) ([]float64, error) {
	c.calls++
	return nil, errors.New("reranked")
}
func (c *refusalReranker) Model() string { return "refusal" }

// Both of the values a --rig may name are accepted: a configured root and a
// rig only the store holds (no longer configured, still indexed). Every kind
// the store writes is a kind, and an empty filter checks nothing.
func TestValidateFilterAccepts(t *testing.T) {
	roots := []config.Root{{Name: "gt", IsRig: true}}
	stats := map[string]*store.SourceStat{
		"docs/om":   {Source: "docs", Rig: "om", Documents: 3},
		"beads/hm":  {Source: "beads", Rig: "hm", Documents: 0, Tombstones: 2},
		"commits/x": {Source: "commits", Rig: "x"}, // tried, never held a document
	}
	rigs := knownRigs(roots, stats)
	if got, want := strings.Join(rigs, ","), "gt,hm,om"; got != want {
		t.Fatalf("known rigs %s; want %s", got, want)
	}
	if err := validateFilter(model.Filter{}, nil); err != nil {
		t.Fatalf("an empty filter: %v", err)
	}
	for _, r := range []string{"gt", "om", "hm"} {
		if err := validateFilter(model.Filter{Rigs: []string{r}}, rigs); err != nil {
			t.Fatalf("rig %s: %v", r, err)
		}
	}
	for _, k := range queryKinds {
		if err := validateFilter(model.Filter{Rigs: []string{"gt"}, Kinds: []string{k}}, rigs); err != nil {
			t.Fatalf("kind %s: %v", k, err)
		}
	}
}

// A mistyped value is refused, and the error names the value and lists what
// would have been valid, so the caller can see the typo rather than infer it.
func TestValidateFilterRefuses(t *testing.T) {
	rigs := []string{"gt", "hm"}
	for _, tc := range []struct {
		name string
		f    model.Filter
		rigs []string
		want []string
	}{
		{"a mistyped rig", model.Filter{Rigs: []string{"gtt"}}, rigs, []string{`"gtt"`, "gt, hm"}},
		{"a mistyped kind", model.Filter{Kinds: []string{"verdicts"}}, rigs, []string{`"verdicts"`, "bead, doc, verdict, commit"}},
		{"a rig with none known", model.Filter{Rigs: []string{"gt"}}, nil, []string{`"gt"`, "none configured or indexed"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := validateFilter(tc.f, tc.rigs)
			if err == nil {
				t.Fatalf("accepted %+v", tc.f)
			}
			for _, w := range tc.want {
				if !strings.Contains(err.Error(), w) {
					t.Fatalf("error %q lacks %q", err, w)
				}
			}
		})
	}
}

// An unknown --rig is exit 2 before the query is embedded or reranked: it must
// not read as "no history", and must cost no GPU work and no query_log row.
func TestQueryRejectsAnUnknownRig(t *testing.T) {
	old := openQueryEnv
	t.Cleanup(func() { openQueryEnv = old })
	emb, rr := &refusalEmbedder{}, &refusalReranker{}
	provider.RegisterReranker("countingtest", func(config.Provider) (provider.Reranker, error) { return rr, nil })
	openQueryEnv = func(context.Context) (queryEnv, error) {
		return queryEnv{
			deps:  &deps{cfg: config.Config{Rerank: config.Provider{Provider: "countingtest"}}, embedder: emb},
			close: func() {},
			rigs:  func(context.Context) ([]string, error) { return []string{"gt", "hm"}, nil },
		}, nil
	}
	var out, errb bytes.Buffer
	code := Run([]string{"query", "--rig", "gtt", "dolt", "hang"}, &out, &errb)
	if code != 2 || !strings.Contains(errb.String(), `"gtt"`) || !strings.Contains(errb.String(), "gt, hm") {
		t.Fatalf("exit %d, stderr %q", code, errb.String())
	}
	if emb.calls != 0 || rr.calls != 0 {
		t.Fatalf("embedded %d times, reranked %d; want neither", emb.calls, rr.calls)
	}
}

// A mistyped --kind is refused the same way, and a query that names no rig
// never reads the store's rig stats to find that out.
func TestQueryRejectsAnUnknownKind(t *testing.T) {
	old := openQueryEnv
	t.Cleanup(func() { openQueryEnv = old })
	emb := &refusalEmbedder{}
	openQueryEnv = func(context.Context) (queryEnv, error) {
		return queryEnv{
			deps:  &deps{embedder: emb},
			close: func() {},
			rigs: func(context.Context) ([]string, error) {
				return nil, errors.New("rig stats read for a query with no --rig")
			},
		}, nil
	}
	var out, errb bytes.Buffer
	code := Run([]string{"query", "--kind", "verdicts", "dolt"}, &out, &errb)
	if code != 2 || !strings.Contains(errb.String(), `"verdicts"`) || !strings.Contains(errb.String(), "bead, doc, verdict, commit") {
		t.Fatalf("exit %d, stderr %q", code, errb.String())
	}
	if emb.calls != 0 {
		t.Fatalf("embedded %d times; want none", emb.calls)
	}
}
