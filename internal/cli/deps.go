package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"github.com/sloanahrens/history-man/internal/config"
	"github.com/sloanahrens/history-man/internal/provider"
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
	return []source.Source{
		beads.Beads{BD: os.Getenv("HM_BD")},
		docs.Docs{Globs: cfg.DocGlobs},
		&commits.Commits{Prefixes: beadPrefixes(cfg)},
		&verdicts.Verdicts{Log: os.Stderr, Prefixes: beadPrefixes(cfg)},
	}
}

// beadPrefixes is every rig's beads.prefix from the town's rigs.json, plus
// the town (hq) and ~/.claude (claude) trackers: the bead ids a commit
// message can name. An unreadable rigs.json leaves just those two; Roots
// reports that file's errors.
func beadPrefixes(cfg config.Config) []string {
	set := map[string]bool{"hq": true, "claude": true}
	var rf struct {
		Rigs map[string]struct {
			Beads struct {
				Prefix string `json:"prefix"`
			} `json:"beads"`
		} `json:"rigs"`
	}
	if b, err := os.ReadFile(filepath.Join(cfg.TownRoot, "rigs.json")); err == nil && json.Unmarshal(b, &rf) == nil {
		for _, r := range rf.Rigs {
			if r.Beads.Prefix != "" {
				set[r.Beads.Prefix] = true
			}
		}
	}
	out := make([]string, 0, len(set))
	for p := range set {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

func (d *deps) reranker() (provider.Reranker, error) {
	r, err := provider.NewReranker(d.cfg.Rerank)
	if err != nil {
		return nil, ExitError{2, err}
	}
	return r, nil
}
