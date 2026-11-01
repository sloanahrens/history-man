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

// fakeRigStats stands in for the store's stats read: the rig lookup must turn
// its rows into names, and must pass its error on rather than answer "no rigs".
type fakeRigStats struct {
	stats map[string]*store.SourceStat
	err   error
}

func (f fakeRigStats) SourceStats(context.Context) (map[string]*store.SourceStat, error) {
	return f.stats, f.err
}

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

// The production rig lookup lists the configured roots and the rigs the store
// still holds documents for, so both kinds of --rig value are accepted.
func TestQueryEnvRigLookupListsConfiguredAndIndexedRigs(t *testing.T) {
	env := newQueryEnv(&deps{roots: []config.Root{{Name: "gt", IsRig: true}}}, func() {}, fakeRigStats{
		stats: map[string]*store.SourceStat{
			"beads/hm":      {Source: "beads", Rig: "hm", Documents: 2},
			"docs/om":       {Source: "docs", Rig: "om", Tombstones: 1},
			"commits/never": {Source: "commits", Rig: "never"},
		},
	})
	rigs, err := env.rigs(context.Background())
	if err != nil {
		t.Fatalf("rig lookup: %v", err)
	}
	if got, want := strings.Join(rigs, ","), "gt,hm,om"; got != want {
		t.Fatalf("rigs %s; want %s", got, want)
	}
}

// A failed stats read is an error, never an empty rig list: an empty list
// would turn every real --rig into "no rig", which is the bug this guard
// exists to prevent.
func TestQueryEnvRigLookupFailsWhenStatsFail(t *testing.T) {
	env := newQueryEnv(&deps{}, func() {}, fakeRigStats{err: errors.New("stats down")})
	rigs, err := env.rigs(context.Background())
	if err == nil {
		t.Fatalf("rig lookup answered %v despite a failed read", rigs)
	}
	if !strings.Contains(err.Error(), "read the rigs the store holds") || !strings.Contains(err.Error(), "stats down") {
		t.Fatalf("error %q does not name the failed read", err)
	}
}

// refused drives the command's run with an environment built by open and
// asserts the refusal: exit 2, the bad value named in the error, and neither
// the embedder nor the reranker reached.
func refused(t *testing.T, open func(context.Context) (queryEnv, error), args []string, want []string) {
	t.Helper()
	var out bytes.Buffer
	err := (&queryCommand{open: open}).run(context.Background(), args, &Output{W: &out})
	var ee ExitError
	if !errors.As(err, &ee) || ee.Code != 2 {
		t.Fatalf("exit %v; want 2", err)
	}
	for _, w := range want {
		if !strings.Contains(ee.Err.Error(), w) {
			t.Fatalf("error %q lacks %q", ee.Err, w)
		}
	}
}

// An unknown --rig is exit 2 before the query is embedded or reranked: it must
// not read as "no history", and must cost no GPU work and no query_log row.
func TestQueryRejectsAnUnknownRig(t *testing.T) {
	emb, rr := &refusalEmbedder{}, &refusalReranker{}
	open := func(context.Context) (queryEnv, error) {
		return queryEnv{
			deps:     &deps{embedder: emb},
			close:    func() {},
			reranker: func() (provider.Reranker, error) { return rr, nil },
			rigs:     func(context.Context) ([]string, error) { return []string{"gt", "hm"}, nil },
		}, nil
	}
	refused(t, open, []string{"--rig", "gtt", "dolt", "hang"}, []string{`"gtt"`, "gt, hm"})
	if emb.calls != 0 || rr.calls != 0 {
		t.Fatalf("embedded %d times, reranked %d; want neither", emb.calls, rr.calls)
	}
}

// A mistyped --kind is refused the same way, and a query that names no rig
// never reads the store's rig stats to find that out.
func TestQueryRejectsAnUnknownKind(t *testing.T) {
	emb := &refusalEmbedder{}
	open := func(context.Context) (queryEnv, error) {
		return queryEnv{
			deps:     &deps{embedder: emb},
			close:    func() {},
			reranker: func() (provider.Reranker, error) { return &refusalReranker{}, nil },
			rigs: func(context.Context) ([]string, error) {
				return nil, errors.New("rig stats read for a query with no --rig")
			},
		}, nil
	}
	refused(t, open, []string{"--kind", "verdicts", "dolt"}, []string{`"verdicts"`, "bead, doc, verdict, commit"})
	if emb.calls != 0 {
		t.Fatalf("embedded %d times; want none", emb.calls)
	}
}
