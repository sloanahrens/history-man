// Package rank fuses ranked lists with reciprocal rank fusion.
package rank

import (
	"sort"

	"github.com/sloanahrens/history-man/internal/store"
)

// Fuse scores each chunk by the sum of 1/(k+rank) over the lists it appears
// in, keeps the best chunk per document, and returns them best first (ties
// by chunk id, so the order is deterministic).
func Fuse(k int, lists ...[]store.Scored) []store.Scored {
	score := map[int64]float64{}
	doc := map[int64]int64{}
	for _, l := range lists {
		for i, s := range l {
			score[s.ChunkID] += 1.0 / float64(k+i+1)
			doc[s.ChunkID] = s.DocID
		}
	}
	best := map[int64]store.Scored{}
	for cid, sc := range score {
		d := doc[cid]
		if cur, ok := best[d]; !ok || sc > cur.Score || (sc == cur.Score && cid < cur.ChunkID) {
			best[d] = store.Scored{ChunkID: cid, DocID: d, Score: sc}
		}
	}
	out := make([]store.Scored, 0, len(best))
	for _, s := range best {
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Score == out[j].Score {
			return out[i].ChunkID < out[j].ChunkID
		}
		return out[i].Score > out[j].Score
	})
	return out
}
