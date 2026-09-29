package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/sloanahrens/history-man/internal/model"
	"github.com/sloanahrens/history-man/internal/store"
	"github.com/sloanahrens/history-man/internal/store/testdb"
)

func doc(id, hash string) model.Document {
	return model.Document{Kind: model.KindBead, Rig: "gt", SourceID: id, Title: "t " + id, Body: "body " + id, ContentHash: hash,
		Metadata: model.Metadata{Status: "open"}, Provenance: model.Provenance{Rig: "gt", ID: id}}
}

func count(t *testing.T, s *store.Store, sql string, args ...any) int {
	t.Helper()
	var n int
	if err := s.Pool().QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestUpsertIsIdempotentByHashAndReplacesChunks(t *testing.T) {
	s := testdb.New(t)
	ctx := context.Background()
	id, changed, err := s.UpsertDocument(ctx, doc("gt-1", "h1"), []model.Chunk{{Ordinal: 0, Text: "a"}, {Ordinal: 1, Text: "b"}})
	if err != nil || !changed || id == 0 {
		t.Fatalf("%d %v %v", id, changed, err)
	}
	if _, changed, err = s.UpsertDocument(ctx, doc("gt-1", "h1"), nil); err != nil || changed {
		t.Fatalf("same hash must not change (changed=%v err=%v)", changed, err)
	}
	if n := count(t, s, `select count(*) from chunks where document_id=$1`, id); n != 2 {
		t.Fatalf("same-hash upsert must keep chunks; have %d", n)
	}
	if _, changed, err = s.UpsertDocument(ctx, doc("gt-1", "h2"), []model.Chunk{{Ordinal: 0, Text: "c"}}); err != nil || !changed {
		t.Fatalf("new hash must change (changed=%v err=%v)", changed, err)
	}
	if n := count(t, s, `select count(*) from chunks where document_id=$1`, id); n != 1 {
		t.Fatalf("chunks after replace = %d", n)
	}
}

// Metadata and provenance can move without the body changing (a doc's repo
// HEAD, a listing timestamp); an unchanged hash still refreshes them.
func TestSameHashUpsertRefreshesMetadataAndProvenance(t *testing.T) {
	s := testdb.New(t)
	ctx := context.Background()
	d := doc("gt-1", "h1")
	id, _, _ := s.UpsertDocument(ctx, d, []model.Chunk{{Ordinal: 0, Text: "a"}})
	d.Provenance.Commit = "abc"
	d.Metadata.UpdatedAt = "2026-09-29T00:00:00Z"
	if _, changed, err := s.UpsertDocument(ctx, d, nil); err != nil || changed {
		t.Fatalf("changed=%v err=%v", changed, err)
	}
	got, err := s.GetDocument(ctx, id)
	if err != nil || got.Provenance.Commit != "abc" || got.Metadata.UpdatedAt != "2026-09-29T00:00:00Z" {
		t.Fatalf("doc %+v err %v", got, err)
	}
}

func TestTombstoneAndSourceIDs(t *testing.T) {
	s := testdb.New(t)
	ctx := context.Background()
	s.UpsertDocument(ctx, doc("gt-1", "h1"), nil)
	s.UpsertDocument(ctx, doc("gt-2", "h2"), nil)
	if err := s.Tombstone(ctx, model.KindBead, "gt", "gt-2"); err != nil {
		t.Fatal(err)
	}
	ids, err := s.SourceIDs(ctx, model.KindBead, "gt")
	if err != nil || len(ids) != 1 || ids["gt-1"] != "h1" {
		t.Fatalf("%v %v", ids, err)
	}
	// Re-upserting a tombstoned doc revives it.
	if _, changed, _ := s.UpsertDocument(ctx, doc("gt-2", "h2"), nil); !changed {
		t.Fatal("revive must count as change")
	}
}

func TestChunksMissingEmbeddingPagesAndCarriesTitle(t *testing.T) {
	s := testdb.New(t)
	ctx := context.Background()
	s.UpsertDocument(ctx, doc("gt-1", "h1"), []model.Chunk{{Ordinal: 0, Text: "a"}, {Ordinal: 1, Text: "b"}, {Ordinal: 2, Text: "c"}})
	page, err := s.ChunksMissingEmbedding(ctx, "m1", 0, 2)
	if err != nil || len(page) != 2 || page[0].Title != "t gt-1" || page[0].Text != "a" {
		t.Fatalf("%+v %v", page, err)
	}
	rest, _ := s.ChunksMissingEmbedding(ctx, "m1", page[1].ID, 2)
	if len(rest) != 1 || rest[0].Text != "c" {
		t.Fatalf("keyset page after %d = %+v", page[1].ID, rest)
	}
	if err := s.PutEmbeddings(ctx, "m1", 2, []int64{page[0].ID}, [][]float32{{0.6, 0.8}}); err != nil {
		t.Fatal(err)
	}
	if left, _ := s.ChunksMissingEmbedding(ctx, "m1", 0, 10); len(left) != 2 {
		t.Fatalf("after one embedding, missing = %+v", left)
	}
	if other, _ := s.ChunksMissingEmbedding(ctx, "m2", 0, 10); len(other) != 3 {
		t.Fatalf("embeddings are per model; m2 missing = %d", len(other))
	}
	if err := s.PutEmbeddings(ctx, "m1", 2, []int64{1, 2}, [][]float32{{1, 0}}); err == nil {
		t.Fatal("ids/vecs length mismatch must error")
	}
	if err := s.PutEmbeddings(ctx, "m1", 2, []int64{page[1].ID}, [][]float32{{1, 0, 0}}); err == nil {
		t.Fatal("a vector of the wrong dimension must error")
	}
}

func TestCursorRoundTrip(t *testing.T) {
	s := testdb.New(t)
	ctx := context.Background()
	c, err := s.GetCursor(ctx, "beads", "gt")
	if err != nil || len(c.IDs) != 0 || !c.RanAt.IsZero() {
		t.Fatalf("cursor must start empty: %+v %v", c, err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	if err := s.PutCursor(ctx, "beads", "gt", store.Cursor{IDs: map[string]time.Time{"gt-1": now}, Failed: []string{"gt-2"}, RanAt: now}); err != nil {
		t.Fatal(err)
	}
	c, _ = s.GetCursor(ctx, "beads", "gt")
	if !c.IDs["gt-1"].Equal(now) || !c.RanAt.Equal(now) || len(c.Failed) != 1 || c.Failed[0] != "gt-2" {
		t.Fatalf("%+v", c)
	}
}
