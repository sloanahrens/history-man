// Package query is the recall path: prefilter → hybrid top-K → RRF → rerank
// → windowed parents with provenance.
package query

import (
	"context"
	"fmt"
	"sort"

	"github.com/sloanahrens/history-man/internal/chunk"
	"github.com/sloanahrens/history-man/internal/model"
	"github.com/sloanahrens/history-man/internal/provider"
	"github.com/sloanahrens/history-man/internal/rank"
	"github.com/sloanahrens/history-man/internal/store"
	hmsync "github.com/sloanahrens/history-man/internal/sync"
)

const (
	Candidates = 30
	RRFK       = 60
	// RerankMaxChars caps what the reranker reads per hit. A child is at
	// most ~1.8 KB; the cap only bites on a very long title.
	RerankMaxChars = 2400
)

type Deps struct {
	Store    *store.Store
	Embedder provider.Embedder
	Reranker provider.Reranker
	MinScore float64 // hits reranked below this are dropped; 0 keeps everything
	// QueryPrefix is prepended to the query text for embedding only (full-text
	// search and the reranker see the bare query). See config.Provider.
	QueryPrefix string
}

// Query returns up to limit parents for text, best first. Vector top-K has
// no distance cut; MinScore applied after rerank is what makes an unrelated
// query return an empty (successful) result.
//
// The reranker judges the matched passage — document title plus the child
// that matched — not the whole parent. A parent window runs to 8000 chars,
// past what a small cross-encoder takes in one sequence (llama-server
// rejects it outright), and the passage is the more precise signal. The
// returned body is still the parent window around that passage.
func Query(ctx context.Context, d Deps, text string, f model.Filter, limit int) ([]model.Hit, error) {
	vecs, err := d.Embedder.Embed(ctx, []string{d.QueryPrefix + text})
	if err != nil {
		return nil, fmt.Errorf("embed query: %w", err)
	}
	if len(vecs) != 1 {
		return nil, fmt.Errorf("embed query: %d vectors for 1 text", len(vecs))
	}
	// A model with no stored vectors (embed.model just changed, no sync
	// since) would leave vector search empty and the answer full-text only,
	// silently. If there are chunks to have embedded, that is an error.
	if has, err := d.Store.HasEmbeddings(ctx, d.Embedder.Model()); err != nil {
		return nil, err
	} else if !has {
		n, err := d.Store.ChunkCount(ctx)
		if err != nil {
			return nil, err
		}
		if n > 0 {
			return nil, fmt.Errorf("no vectors for embed model %s over %d chunks: run hm sync, then hm reindex", d.Embedder.Model(), n)
		}
	}
	byVec, err := d.Store.VectorTopK(ctx, d.Embedder.Model(), vecs[0], f, Candidates)
	if err != nil {
		return nil, fmt.Errorf("vector search: %w", err)
	}
	byText, err := d.Store.TextTopK(ctx, text, f, Candidates)
	if err != nil {
		return nil, fmt.Errorf("text search: %w", err)
	}
	fused := rank.Fuse(RRFK, byVec, byText)
	if len(fused) == 0 {
		return []model.Hit{}, nil
	}
	ids := make([]int64, len(fused))
	for i, s := range fused {
		ids[i] = s.ChunkID
	}
	loaded, err := d.Store.LoadHits(ctx, ids)
	if err != nil {
		return nil, err
	}
	return rerankAndCut(ctx, d, text, fused, loaded, limit)
}

// rerankAndCut turns fused candidates and their loaded hits into the answer:
// window each parent, rerank the matched passages, drop below MinScore, keep
// the best limit.
func rerankAndCut(ctx context.Context, d Deps, text string, fused []store.Scored, loaded map[int64]model.Hit, limit int) ([]model.Hit, error) {
	hits := make([]model.Hit, 0, len(fused))
	passages := make([]string, 0, len(fused))
	for _, s := range fused {
		h, ok := loaded[s.ChunkID]
		if !ok {
			continue // chunk replaced by a sync between search and load
		}
		passages = append(passages, capRunes(hmsync.EmbedText(h.Title, h.ChildText()), RerankMaxChars))
		h.Body, h.Truncated = chunk.Window(h.Body, h.ChildText())
		hits = append(hits, h)
	}
	if len(hits) == 0 {
		// Search found candidates and none could be loaded: a sync replaced
		// every one of them mid-query. Not an empty answer — ask again.
		return nil, fmt.Errorf("all %d candidates changed during the query; retry", len(fused))
	}
	scores, err := d.Reranker.Rerank(ctx, text, passages)
	if err != nil {
		return nil, fmt.Errorf("rerank: %w", err)
	}
	if len(scores) != len(hits) {
		return nil, fmt.Errorf("rerank: %d scores for %d passages", len(scores), len(hits))
	}
	kept := make([]model.Hit, 0, len(hits))
	for i := range hits {
		hits[i].Score = scores[i]
		if scores[i] >= d.MinScore {
			kept = append(kept, hits[i])
		}
	}
	sort.SliceStable(kept, func(i, j int) bool { return kept[i].Score > kept[j].Score })
	if len(kept) > limit {
		kept = kept[:limit]
	}
	for i := range kept {
		kept[i].Rank = i + 1
	}
	return kept, nil
}

// capRunes cuts s to at most n bytes without splitting a rune.
func capRunes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && n < len(s) && s[n]&0xC0 == 0x80 {
		n--
	}
	return s[:n]
}
