package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/pgvector/pgvector-go"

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

// vectorFor is the vector embedAll gives a chunk under a model: base tells the
// models apart and the chunk's first byte tells its chunks apart. The chunks
// in these tests are single letters.
func vectorFor(base float32, text string) []float32 {
	return []float32{base, float32(text[0])}
}

// embedAll gives every chunk still missing a vector under model the vector
// vectorFor makes for it. The dimension is 2.
func embedAll(t *testing.T, s *store.Store, model string, base float32) {
	t.Helper()
	ctx := context.Background()
	missing, err := s.ChunksMissingEmbedding(ctx, model, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]int64, 0, len(missing))
	vecs := make([][]float32, 0, len(missing))
	for _, r := range missing {
		ids = append(ids, r.ID)
		vecs = append(vecs, vectorFor(base, r.Text))
	}
	if err := s.PutEmbeddings(ctx, model, 2, ids, vecs); err != nil {
		t.Fatal(err)
	}
}

// vectorCount counts the vectors under model equal to want that the chunk
// with this text holds in document docID.
func vectorCount(t *testing.T, s *store.Store, docID int64, text, model string, want []float32) int {
	t.Helper()
	return count(t, s, `select count(*) from chunk_embeddings e join chunks c on c.id = e.chunk_id
		where c.document_id=$1 and c.text=$2 and e.model=$3 and e.embedding=$4`,
		docID, text, model, pgvector.NewVector(want))
}

func TestAppendedChunkKeepsVectorsOfUnchangedChunks(t *testing.T) {
	t.Parallel()
	s := testdb.New(t)
	ctx := context.Background()
	id, _, err := s.UpsertDocument(ctx, doc("gt-1", "h1"), []model.Chunk{{Ordinal: 0, Text: "a"}, {Ordinal: 1, Text: "b"}})
	if err != nil {
		t.Fatal(err)
	}
	embedAll(t, s, "m1", 1)
	if _, changed, err := s.UpsertDocument(ctx, doc("gt-1", "h2"), []model.Chunk{{Ordinal: 0, Text: "a"}, {Ordinal: 1, Text: "b"}, {Ordinal: 2, Text: "c"}}); err != nil || !changed {
		t.Fatalf("changed=%v err=%v", changed, err)
	}
	for _, text := range []string{"a", "b"} {
		if n := vectorCount(t, s, id, text, "m1", vectorFor(1, text)); n != 1 {
			t.Fatalf("unchanged chunk %q keeps %d vectors; want its one vector", text, n)
		}
	}
	missing, err := s.ChunksMissingEmbedding(ctx, "m1", 0, 10)
	if err != nil || len(missing) != 1 || missing[0].Text != "c" {
		t.Fatalf("missing %+v err %v; want only the appended chunk", missing, err)
	}
}

// Swapping two chunks' ordinals puts each on the other's old ordinal, the
// case a row-by-row update in place would trip over on the unique index.
func TestMovedChunkKeepsVectorsForEveryModel(t *testing.T) {
	t.Parallel()
	s := testdb.New(t)
	ctx := context.Background()
	id, _, err := s.UpsertDocument(ctx, doc("gt-1", "h1"), []model.Chunk{{Ordinal: 0, Text: "a"}, {Ordinal: 1, Text: "b"}})
	if err != nil {
		t.Fatal(err)
	}
	embedAll(t, s, "m1", 1)
	embedAll(t, s, "m2", 2)
	if _, _, err := s.UpsertDocument(ctx, doc("gt-1", "h2"), []model.Chunk{{Ordinal: 0, Text: "b"}, {Ordinal: 1, Text: "a"}}); err != nil {
		t.Fatal(err)
	}
	for _, m := range []struct {
		name string
		base float32
	}{{"m1", 1}, {"m2", 2}} {
		for _, text := range []string{"a", "b"} {
			if n := vectorCount(t, s, id, text, m.name, vectorFor(m.base, text)); n != 1 {
				t.Fatalf("moved chunk %q under %s keeps %d vectors; want 1", text, m.name, n)
			}
		}
		if missing, err := s.ChunksMissingEmbedding(ctx, m.name, 0, 10); err != nil || len(missing) != 0 {
			t.Fatalf("%s missing %+v err %v; want none", m.name, missing, err)
		}
	}
	if n := count(t, s, `select count(*) from chunks where document_id=$1 and text='a' and ordinal=1`, id); n != 1 {
		t.Fatalf("chunk a is not at ordinal 1 (n=%d)", n)
	}
}

func TestChangedTitleLeavesEveryChunkWithoutVector(t *testing.T) {
	t.Parallel()
	s := testdb.New(t)
	ctx := context.Background()
	id, _, err := s.UpsertDocument(ctx, doc("gt-1", "h1"), []model.Chunk{{Ordinal: 0, Text: "a"}, {Ordinal: 1, Text: "b"}})
	if err != nil {
		t.Fatal(err)
	}
	embedAll(t, s, "m1", 1)
	renamed := doc("gt-1", "h2")
	renamed.Title = "renamed"
	if _, changed, err := s.UpsertDocument(ctx, renamed, []model.Chunk{{Ordinal: 0, Text: "a"}, {Ordinal: 1, Text: "b"}}); err != nil || !changed {
		t.Fatalf("changed=%v err=%v", changed, err)
	}
	if missing, err := s.ChunksMissingEmbedding(ctx, "m1", 0, 10); err != nil || len(missing) != 2 {
		t.Fatalf("missing %+v err %v; want both chunks", missing, err)
	}
	if n := count(t, s, `select count(*) from chunk_embeddings e join chunks c on c.id = e.chunk_id where c.document_id=$1`, id); n != 0 {
		t.Fatalf("%d vectors survived a title change; want none", n)
	}
}

// A new document and an unchanged hash report 0 and 0; an append reports the old rows and their reuse.
func TestUpsertDocumentStatsCountsAppendedChunk(t *testing.T) {
	t.Parallel()
	s := testdb.New(t)
	ctx := context.Background()
	if _, _, old, reused, err := s.UpsertDocumentStats(ctx, doc("gt-1", "h1"), []model.Chunk{{Ordinal: 0, Text: "a"}, {Ordinal: 1, Text: "b"}}); err != nil || old != 0 || reused != 0 {
		t.Fatalf("new document: old %d reused %d err %v; want 0 0", old, reused, err)
	}
	embedAll(t, s, "m1", 1)
	if _, changed, old, reused, err := s.UpsertDocumentStats(ctx, doc("gt-1", "h1"), nil); err != nil || changed || old != 0 || reused != 0 {
		t.Fatalf("unchanged hash: changed %v old %d reused %d err %v; want false 0 0", changed, old, reused, err)
	}
	if _, changed, old, reused, err := s.UpsertDocumentStats(ctx, doc("gt-1", "h2"), []model.Chunk{{Ordinal: 0, Text: "a"}, {Ordinal: 1, Text: "b"}, {Ordinal: 2, Text: "c"}}); err != nil || !changed || old != 2 || reused != 2 {
		t.Fatalf("appended chunk: changed %v old %d reused %d err %v; want true 2 2", changed, old, reused, err)
	}
}

// A pending old chunk (no vector yet) keeps nothing, so nothing is reused.
func TestUpsertDocumentStatsCountsOnlyVectorsKept(t *testing.T) {
	t.Parallel()
	s := testdb.New(t)
	ctx := context.Background()
	if _, _, _, _, err := s.UpsertDocumentStats(ctx, doc("gt-1", "h1"), []model.Chunk{{Ordinal: 0, Text: "a"}, {Ordinal: 1, Text: "b"}}); err != nil {
		t.Fatal(err)
	}
	if _, changed, old, reused, err := s.UpsertDocumentStats(ctx, doc("gt-1", "h2"), []model.Chunk{{Ordinal: 0, Text: "a"}, {Ordinal: 1, Text: "b"}, {Ordinal: 2, Text: "c"}}); err != nil || !changed || old != 2 || reused != 0 {
		t.Fatalf("pending old chunks: changed %v old %d reused %d err %v; want true 2 0", changed, old, reused, err)
	}
}

// A changed title and a failed upsert both report 0 and 0.
func TestUpsertDocumentStatsZeroForChangedTitleAndFailedUpsert(t *testing.T) {
	t.Parallel()
	s := testdb.New(t)
	ctx := context.Background()
	id, _, err := s.UpsertDocument(ctx, doc("gt-1", "h1"), []model.Chunk{{Ordinal: 0, Text: "a"}, {Ordinal: 1, Text: "b"}})
	if err != nil {
		t.Fatal(err)
	}
	embedAll(t, s, "m1", 1)
	renamed := doc("gt-1", "h2")
	renamed.Title = "renamed"
	if _, changed, old, reused, err := s.UpsertDocumentStats(ctx, renamed, []model.Chunk{{Ordinal: 0, Text: "a"}, {Ordinal: 1, Text: "b"}}); err != nil || !changed || old != 0 || reused != 0 {
		t.Fatalf("changed title: changed %v old %d reused %d err %v; want true 0 0", changed, old, reused, err)
	}
	if _, _, old, reused, err := s.UpsertDocumentStats(ctx, doc("gt-1", "h3"), []model.Chunk{{Ordinal: 0, Text: "c"}, {Ordinal: 0, Text: "d"}}); err == nil || old != 0 || reused != 0 {
		t.Fatalf("failed upsert: old %d reused %d err %v; want an error and 0 0", old, reused, err)
	}
	if n := count(t, s, `select count(*) from chunks where document_id=$1`, id); n != 2 {
		t.Fatalf("chunk rows after a failed upsert = %d; want the 2 renamed ones", n)
	}
}

func TestRemovedChunkLeavesNoRowOrVector(t *testing.T) {
	t.Parallel()
	s := testdb.New(t)
	ctx := context.Background()
	id, _, err := s.UpsertDocument(ctx, doc("gt-1", "h1"), []model.Chunk{{Ordinal: 0, Text: "a"}, {Ordinal: 1, Text: "b"}, {Ordinal: 2, Text: "c"}})
	if err != nil {
		t.Fatal(err)
	}
	embedAll(t, s, "m1", 1)
	if _, _, err := s.UpsertDocument(ctx, doc("gt-1", "h2"), []model.Chunk{{Ordinal: 0, Text: "a"}}); err != nil {
		t.Fatal(err)
	}
	if n := count(t, s, `select count(*) from chunks where document_id=$1`, id); n != 1 {
		t.Fatalf("chunk rows = %d; want 1", n)
	}
	if n := count(t, s, `select count(*) from chunks where text in ('b', 'c')`); n != 0 {
		t.Fatalf("removed chunks left %d rows", n)
	}
	if n := count(t, s, `select count(*) from chunk_embeddings`); n != 1 {
		t.Fatalf("vectors = %d; want only the kept chunk's", n)
	}
	if n := vectorCount(t, s, id, "a", "m1", vectorFor(1, "a")); n != 1 {
		t.Fatalf("kept chunk has %d vectors; want 1", n)
	}
}

// Two chunks at ordinal 0 break the unique index on the second insert, after
// the first new row is in and the old rows are still there: the failure falls
// partway through the replacement.
func TestFailedUpsertKeepsOldChunksAndVectors(t *testing.T) {
	t.Parallel()
	s := testdb.New(t)
	ctx := context.Background()
	id, _, err := s.UpsertDocument(ctx, doc("gt-1", "h1"), []model.Chunk{{Ordinal: 0, Text: "a"}, {Ordinal: 1, Text: "b"}})
	if err != nil {
		t.Fatal(err)
	}
	embedAll(t, s, "m1", 1)
	if _, _, err := s.UpsertDocument(ctx, doc("gt-1", "h2"), []model.Chunk{{Ordinal: 0, Text: "c"}, {Ordinal: 0, Text: "d"}}); err == nil {
		t.Fatal("duplicate ordinals must fail the upsert")
	}
	var hash string
	if err := s.Pool().QueryRow(ctx, `select content_hash from documents where id=$1`, id).Scan(&hash); err != nil || hash != "h1" {
		t.Fatalf("content hash %q err %v; want the old h1 back", hash, err)
	}
	if n := count(t, s, `select count(*) from chunks where document_id=$1`, id); n != 2 {
		t.Fatalf("chunk rows = %d; want the 2 old ones", n)
	}
	for _, text := range []string{"a", "b"} {
		if n := vectorCount(t, s, id, text, "m1", vectorFor(1, text)); n != 1 {
			t.Fatalf("old chunk %q keeps %d vectors after a failed upsert; want 1", text, n)
		}
	}
	if n := count(t, s, `select count(*) from chunk_embeddings`); n != 2 {
		t.Fatalf("vectors = %d; want the 2 old ones", n)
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
