// Package query is the recall path: prefilter → hybrid top-K → RRF → rerank
// → windowed parents with provenance.
package query

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"time"

	"github.com/sloanahrens/history-man/internal/chunk"
	"github.com/sloanahrens/history-man/internal/gate"
	"github.com/sloanahrens/history-man/internal/model"
	"github.com/sloanahrens/history-man/internal/provider"
	"github.com/sloanahrens/history-man/internal/rank"
	"github.com/sloanahrens/history-man/internal/store"
	hmsync "github.com/sloanahrens/history-man/internal/sync"
)

const (
	// Candidates is each retriever's top-K. 60, not 30: once commits and
	// verdicts joined the store, near-duplicates of an answer (a commit
	// restating its bead) crowded it out of a 30-pool before the reranker
	// ever saw it. A bigger pool only helps with RerankBlend; without it,
	// more candidates are more confident near-duplicate mistakes.
	Candidates = 60
	// TextCandidates is full-text search's share of the pool. Any word of
	// the query may match, so its tail is noise; past 20 it lifted long,
	// wordy beads over the answer through RerankBlend. hm eval (74 cases,
	// 2026-09-30, with ef_search 1000): query recall 0.937 at 60 text
	// candidates, 0.952 at 20, 0.952 at 10 with change recall 0.682 -> 0.591.
	TextCandidates = 20
	RRFK           = 60
	// RerankBlend weighs retrieval agreement into the final order: hits sort
	// by logit(rerank score) + RerankBlend * fused/maxFused. The reranker's
	// score is a sigmoid, so 0.99 vs 0.9996 is logit 4.6 vs 7.9 and its order
	// is its own confidence; the blend lets vector and full-text agreement
	// outvote a small logit gap. hm eval (74 cases, 2026-09-30): query
	// recall 0.905 -> 0.937 at every weight from 3 to 8 with 60 candidates.
	RerankBlend = 4.0
	// RerankCandidates is how many of the fused pool the reranker scores,
	// best fused first. Rerank time is linear in passages x length and is
	// nearly all of a query's GPU time. hm eval (97 query / 11 change cases,
	// 2026-10-01): top 30 at 800 bytes scored 0.887 / 0.636 against 0.876 /
	// 0.636 for the whole pool at 2400; top 20 lost two query cases.
	RerankCandidates = 30
	// RerankMaxBytes caps, in bytes, what the reranker reads per hit (title + child).
	// 800 held recall in the same sweep and cut median latency 1.67s -> 1.08s.
	RerankMaxBytes = 800
)

type Deps struct {
	Store    *store.Store
	Embedder provider.Embedder
	// Reranker scores the passages; nil is an error, never an unreranked
	// answer, so a caller that forgot one cannot pass a degrade off as a
	// result.
	Reranker provider.Reranker
	MinScore float64 // hits reranked below this are dropped; 0 keeps everything
	// QueryPrefix is prepended to the query text for embedding only (full-text
	// search and the reranker see the bare query). See config.Provider.
	QueryPrefix string
	// BodyChars caps each hit's body window in bytes, centred on the matched
	// passage; 0 keeps the full chunk.MaxParent window.
	BodyChars int
	// DocRigs, when Rigs is empty, keeps docs to these rigs; nil restricts nothing.
	DocRigs []string
	// Trace collects where the call's time went; nil records nothing.
	Trace *Trace
	// Gate bounds GPU work; nil reranks without waiting (eval, tests).
	Gate gate.Gate
	// Deadline, when set, bounds the call: the embed must finish by it
	// (else ErrBusy), and a rerank slot not had in time, or a rerank that
	// outruns the deadline, gives the unreranked (degraded) answer. A
	// reranker that fails outright stays an error even under a deadline —
	// only contention degrades, so a down reranker is never invisible.
	// Zero means no deadline: nothing degrades, so measurements never
	// silently lose the reranker.
	Deadline time.Time
	// RerankEstimate is how long a rerank is expected to take; the gate wait
	// is budgeted as Deadline - RerankEstimate - 200ms. 0 means 1s.
	RerankEstimate time.Duration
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
	if len(f.Rigs) == 0 {
		f.DocRigs = d.DocRigs
	}
	start := time.Now()
	ectx := ctx
	if !d.Deadline.IsZero() {
		var cancel context.CancelFunc
		ectx, cancel = context.WithDeadline(ctx, d.Deadline)
		defer cancel()
	}
	vecs, err := d.Embedder.Embed(ectx, []string{d.QueryPrefix + text})
	d.Trace.add(stageEmbed, start)
	if err != nil {
		if !d.Deadline.IsZero() && errors.Is(ectx.Err(), context.DeadlineExceeded) {
			d.Trace.outcome(OutcomeBusy)
			return nil, ErrBusy
		}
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
	start = time.Now()
	byVec, err := d.Store.VectorTopK(ctx, d.Embedder.Model(), vecs[0], f, Candidates)
	if err != nil {
		return nil, fmt.Errorf("vector search: %w", err)
	}
	byText, err := d.Store.TextTopK(ctx, text, f, TextCandidates)
	d.Trace.add(stageSearch, start)
	if err != nil {
		return nil, fmt.Errorf("text search: %w", err)
	}
	fused := rank.Fuse(RRFK, byVec, byText)
	if len(fused) == 0 {
		return []model.Hit{}, nil
	}
	if len(fused) > RerankCandidates {
		fused = fused[:RerankCandidates]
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
	bodyChars := d.BodyChars
	if bodyChars <= 0 {
		bodyChars = chunk.MaxParent
	}
	hits := make([]model.Hit, 0, len(fused))
	passages := make([]string, 0, len(fused))
	for _, s := range fused {
		h, ok := loaded[s.ChunkID]
		if !ok {
			continue // chunk replaced by a sync between search and load
		}
		passage := hmsync.EmbedText(h.Title, h.ChildText())
		if red, ok := d.Reranker.(provider.Redactor); ok {
			// Redact before the cut, and cut the redacted text: scrubbing
			// changes length, and a secret that crossed the cut would leave as
			// its first few characters, which no rule can match.
			passage = red.Redact(passage)
		}
		passages = append(passages, capBytes(passage, RerankMaxBytes))
		h.Body, h.Truncated = chunk.WindowN(h.Body, h.ChildText(), bodyChars)
		hits = append(hits, h)
	}
	if len(hits) == 0 {
		// Search found candidates and none could be loaded: a sync replaced
		// every one of them mid-query. Not an empty answer — ask again.
		return nil, fmt.Errorf("all %d candidates changed during the query; retry", len(fused))
	}
	if d.Reranker == nil {
		// A caller that forgot its reranker is a bug, not a reason to answer
		// unreranked: degrading here would hand back a worse answer that looks
		// like a real one. Only a rerank the GPU could not fit degrades.
		return nil, errors.New("query: no reranker configured")
	}
	scores, err := d.rerank(ctx, text, passages)
	switch {
	case errors.Is(err, errNoSlot), errors.Is(err, errRerankOverrun):
		// The GPU was busy past the call's deadline: contention, not
		// failure. Answer unreranked rather than make the caller wait.
		return degraded(d, hits, fused, limit), nil
	case err != nil:
		// A reranker that is down or misbehaves is never hidden behind a
		// degraded answer: the caller (and query_log) must see it.
		return nil, fmt.Errorf("rerank: %w", err)
	}
	if len(scores) != len(hits) {
		return nil, fmt.Errorf("rerank: %d scores for %d passages", len(scores), len(hits))
	}
	d.Trace.outcome(OutcomeFull)
	fusedOf := make(map[int64]float64, len(fused))
	maxFused := 0.0
	for _, s := range fused {
		fusedOf[s.ChunkID] = s.Score
		maxFused = math.Max(maxFused, s.Score)
	}
	type ranked struct {
		h   model.Hit
		key float64
	}
	kept := make([]ranked, 0, len(hits))
	for i := range hits {
		hits[i].Score = scores[i] // shown and cut by MinScore as the reranker gave it
		hits[i].Reranked = true
		if scores[i] < d.MinScore {
			continue
		}
		f, ok := fusedOf[hits[i].ChunkID()]
		if !ok {
			return nil, fmt.Errorf("rerank: chunk %d has no fused score", hits[i].ChunkID())
		}
		kept = append(kept, ranked{hits[i], sortKey(scores[i], f, maxFused)})
	}
	sort.SliceStable(kept, func(i, j int) bool { return kept[i].key > kept[j].key })
	out := make([]model.Hit, 0, len(kept))
	for _, r := range kept {
		out = append(out, r.h)
	}
	return cutAndRank(dedupeDocs(out), limit), nil
}

// errNoSlot and errRerankOverrun say the GPU was busy past the call's
// deadline, not that the reranker failed: both give the unreranked answer.
var (
	errNoSlot        = errors.New("no GPU slot before the deadline")
	errRerankOverrun = errors.New("rerank overran the deadline")
)

// rerank scores passages through the gate. A deadline the gate or the
// reranker could not meet comes back as errNoSlot or errRerankOverrun; any
// other error is the provider's own and is returned as-is.
func (d Deps) rerank(ctx context.Context, text string, passages []string) ([]float64, error) {
	if d.Gate == nil {
		return d.Reranker.Rerank(ctx, text, passages)
	}
	by := time.Now().Add(time.Hour)
	if !d.Deadline.IsZero() {
		est := d.RerankEstimate
		if est <= 0 {
			est = time.Second
		}
		by = d.Deadline.Add(-est - 200*time.Millisecond)
	}
	waitStart := time.Now()
	release, ok, err := d.Gate.Acquire(ctx, gate.Interactive, by)
	d.Trace.add(stageGateWait, waitStart)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, errNoSlot
	}
	defer release()
	rctx := ctx
	if !d.Deadline.IsZero() {
		var cancel context.CancelFunc
		rctx, cancel = context.WithDeadline(ctx, d.Deadline)
		defer cancel()
	}
	start := time.Now()
	scores, err := d.Reranker.Rerank(rctx, text, passages)
	d.Trace.add(stageRerank, start)
	if err != nil && !d.Deadline.IsZero() && errors.Is(rctx.Err(), context.DeadlineExceeded) {
		// The reranker was still working when the deadline passed; the
		// context error is why it stopped, not a provider fault.
		return nil, errRerankOverrun
	}
	return scores, err
}

// degraded is the answer without the cross-encoder: fused order, fused
// score, no MinScore cut (that threshold is the reranker's).
func degraded(d Deps, hits []model.Hit, fused []store.Scored, limit int) []model.Hit {
	d.Trace.outcome(OutcomeDegraded)
	fusedOf := make(map[int64]float64, len(fused))
	for _, s := range fused {
		fusedOf[s.ChunkID] = s.Score
	}
	for i := range hits {
		hits[i].Score, hits[i].Reranked = fusedOf[hits[i].ChunkID()], false
	}
	sort.SliceStable(hits, func(i, j int) bool { return hits[i].Score > hits[j].Score })
	return cutAndRank(dedupeDocs(hits), limit)
}

// dedupeDocs gives a doc copied between repos (same path, same text) one
// slot: the best-ranked copy. Only docs: two beads or verdicts with the
// same text are still two records with their own provenance.
func dedupeDocs(hits []model.Hit) []model.Hit {
	out := make([]model.Hit, 0, len(hits))
	seen := map[string]bool{}
	for _, h := range hits {
		if h.Kind == model.KindDoc {
			k := h.Provenance.Path + "\x00" + h.Body
			if seen[k] {
				continue
			}
			seen[k] = true
		}
		out = append(out, h)
	}
	return out
}

// sortKey is the final order: the reranker's logit plus RerankBlend times
// the hit's fused retrieval score relative to the best one.
func sortKey(score, fused, maxFused float64) float64 {
	p := math.Min(math.Max(score, 1e-9), 1-1e-9)
	key := math.Log(p / (1 - p))
	if maxFused > 0 {
		key += RerankBlend * fused / maxFused
	}
	return key
}

func cutAndRank(kept []model.Hit, limit int) []model.Hit {
	if len(kept) > limit {
		kept = kept[:limit]
	}
	for i := range kept {
		kept[i].Rank = i + 1
	}
	return kept
}

// capBytes cuts s to at most n bytes without splitting a rune.
func capBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && n < len(s) && s[n]&0xC0 == 0x80 {
		n--
	}
	return s[:n]
}
