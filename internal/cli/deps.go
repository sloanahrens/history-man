package cli

import (
	"context"
	"fmt"
	"os"
	"sort"
	"time"

	"github.com/sloanahrens/history-man/internal/config"
	"github.com/sloanahrens/history-man/internal/gate"
	"github.com/sloanahrens/history-man/internal/provider"
	"github.com/sloanahrens/history-man/internal/query"
	"github.com/sloanahrens/history-man/internal/source"
	"github.com/sloanahrens/history-man/internal/source/beads"
	"github.com/sloanahrens/history-man/internal/source/commits"
	"github.com/sloanahrens/history-man/internal/source/docs"
	"github.com/sloanahrens/history-man/internal/source/verdicts"
	"github.com/sloanahrens/history-man/internal/store"
)

// deps is what the data commands share. The reranker is built on demand
// (reranker()) because only the query path needs one; sync must not fail
// for want of a reranker it never calls.
type deps struct {
	cfg      config.Config
	store    *store.Store
	embedder provider.Embedder
	sources  []source.Source
	roots    []config.Root
}

// loadDeps resolves config into live dependencies. Every failure is an
// ExitError{2}; on failure nothing is left open. The caller closes store.
func loadDeps(ctx context.Context) (*deps, error) {
	cfg, err := config.Load("")
	if err != nil {
		return nil, ExitError{2, err}
	}
	e, err := provider.NewEmbedder(cfg.Embed)
	if err != nil {
		return nil, ExitError{2, err}
	}
	roots, err := cfg.Roots()
	if err != nil {
		return nil, ExitError{2, err}
	}
	s, err := store.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return nil, ExitError{2, fmt.Errorf("postgres unreachable at %s (run `hm up`): %w", redact(cfg.DatabaseURL), err)}
	}
	return &deps{cfg: cfg, store: s, embedder: e, roots: roots, sources: sourcesFor(cfg)}, nil
}

// sourcesFor is the set of sources every command syncs and reports on.
func sourcesFor(cfg config.Config) []source.Source {
	listings := &beads.Listings{}
	return []source.Source{
		beads.Beads{BD: bdBinary(), Listings: listings},
		docs.Docs{Globs: cfg.DocGlobs},
		&commits.Commits{Prefixes: beadPrefixes(cfg)},
		&verdicts.Verdicts{BD: bdBinary(), Log: os.Stderr, Prefixes: beadPrefixes(cfg), Listings: listings},
	}
}

// bdBinary is the bd the bead-reading sources run, HM_BD overriding the PATH
// lookup. Both need it set: the verdicts source reads a work bead's notes
// only through a named bd (an unset binary there means the git notes alone).
func bdBinary() string {
	if bd := os.Getenv("HM_BD"); bd != "" {
		return bd
	}
	return "bd"
}

// beadPrefixes is every rig's beads.prefix from the town registry, plus the
// town (hq) and ~/.claude (claude) trackers: the bead ids a commit message
// can name.
func beadPrefixes(cfg config.Config) []string {
	set := map[string]bool{"hq": true, "claude": true}
	for _, p := range cfg.BeadPrefixes() {
		set[p] = true
	}
	out := make([]string, 0, len(set))
	for p := range set {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

func (d *deps) reranker() (provider.Reranker, error) {
	return d.rerankerScrub(d.cfg.Rerank.Scrub)
}

// rerankerScrub builds the configured reranker with the scrub switch forced,
// so `hm eval --scrub-compare` can run the same block both ways.
func (d *deps) rerankerScrub(scrub bool) (provider.Reranker, error) {
	p := d.cfg.Rerank
	p.Scrub = scrub
	r, err := provider.NewReranker(p)
	if err != nil {
		return nil, ExitError{2, err}
	}
	return r, nil
}

func (d *deps) docRigs() []string {
	out := make([]string, 0, len(d.roots))
	for _, r := range d.roots {
		out = append(out, r.Name)
	}
	return out
}

// queryDeps is one query path over this store with rr as the reranker.
func (d *deps) queryDeps(rr provider.Reranker) query.Deps {
	return query.Deps{
		Store: d.store, Embedder: d.embedder, Reranker: rr,
		MinScore: d.cfg.MinScore, QueryPrefix: d.cfg.Embed.QueryPrefix,
		BodyChars: query.DefaultMaxChars, DocRigs: d.docRigs(),
	}
}

// gate is the GPU gate the config asks for: off at gate.slots 0.
func (d *deps) gate() gate.Gate { return gate.NewPG(d.store.Pool(), d.cfg.Gate.Slots) }

// rerankEstimate is the median of recent full-path reranks, 1s until there
// are ten of them.
func (d *deps) rerankEstimate(ctx context.Context) time.Duration {
	p50, n, err := d.store.RerankP50(ctx, 50)
	if err != nil || n < 10 {
		return time.Second
	}
	return p50
}
