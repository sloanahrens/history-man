package rank

import (
	"testing"

	"github.com/sloanahrens/history-man/internal/store"
)

func TestFuseRewardsAgreementAndDedupesByDoc(t *testing.T) {
	a := []store.Scored{{ChunkID: 1, DocID: 10}, {ChunkID: 2, DocID: 20}, {ChunkID: 3, DocID: 30}}
	b := []store.Scored{{ChunkID: 2, DocID: 20}, {ChunkID: 4, DocID: 10}}
	got := Fuse(60, a, b)
	if got[0].ChunkID != 2 {
		t.Fatalf("chunk in both lists must rank first: %+v", got)
	}
	docs := map[int64]int{}
	for _, g := range got {
		docs[g.DocID]++
	}
	if docs[10] != 1 || len(got) != 3 {
		t.Fatalf("one entry per document: %+v", got)
	}
	// doc 10: chunk 1 is rank 1 in a, chunk 4 rank 2 in b — the better
	// ranked chunk is the one kept.
	for _, g := range got {
		if g.DocID == 10 && g.ChunkID != 1 {
			t.Fatalf("doc 10 kept chunk %d; want 1", g.ChunkID)
		}
	}
}

func TestFuseOfNothingIsEmpty(t *testing.T) {
	if got := Fuse(60); len(got) != 0 {
		t.Fatalf("%+v", got)
	}
}
