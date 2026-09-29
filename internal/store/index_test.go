package store_test

import (
	"context"
	"strings"
	"testing"

	"github.com/sloanahrens/history-man/internal/model"
	"github.com/sloanahrens/history-man/internal/store"
	"github.com/sloanahrens/history-man/internal/store/testdb"
)

func TestEnsureIndexIsIdempotentAndVisible(t *testing.T) {
	s := testdb.New(t)
	ctx := context.Background()
	created, err := s.EnsureIndex(ctx, "stub", 8)
	if err != nil || !created {
		t.Fatalf("%v %v", created, err)
	}
	if created, err = s.EnsureIndex(ctx, "stub", 8); err != nil || created {
		t.Fatalf("second call must be a no-op: %v %v", created, err)
	}
	if ok, err := s.HasIndex(ctx, "stub"); err != nil || !ok {
		t.Fatalf("index must be visible: %v %v", ok, err)
	}
	if ok, _ := s.HasIndex(ctx, "other:1b"); ok {
		t.Fatal("other model must not have an index")
	}
}

// Models that sanitise to the same identifier, or to one past Postgres's
// 63-byte limit, must still get distinct indexes that HasIndex can find.
func TestIndexNamesAreDistinctAndFitPostgres(t *testing.T) {
	s := testdb.New(t)
	ctx := context.Background()
	long := "hf.co/some-org/" + strings.Repeat("very-long-model-name-", 4) + "GGUF:Q8_0"
	for _, m := range []string{"qwen3-embedding:0.6b", "qwen3_embedding_0_6b", long} {
		created, err := s.EnsureIndex(ctx, m, 8)
		if err != nil || !created {
			t.Fatalf("%s: created=%v err=%v", m, created, err)
		}
		if ok, err := s.HasIndex(ctx, m); err != nil || !ok {
			t.Fatalf("%s: index not found (%v)", m, err)
		}
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func missing(t *testing.T, s *store.Store, model string, want int) []store.ChunkRow {
	t.Helper()
	rows, err := s.ChunksMissingEmbedding(context.Background(), model, 0, 10)
	if err != nil || len(rows) != want {
		t.Fatalf("missing %s: %d rows err %v; want %d", model, len(rows), err, want)
	}
	return rows
}

func TestStoredDimsAndCounts(t *testing.T) {
	s := testdb.New(t)
	ctx := context.Background()
	_, _, err := s.UpsertDocument(ctx, doc("gt-1", "h1"), []model.Chunk{{Ordinal: 0, Text: "a"}, {Ordinal: 1, Text: "b"}, {Ordinal: 2, Text: "c"}})
	must(t, err)
	if dim, err := s.StoredDim(ctx, "m1"); err != nil || dim != 0 {
		t.Fatalf("no vectors yet: dim %d err %v", dim, err)
	}
	rows := missing(t, s, "m1", 3)
	must(t, s.PutEmbeddings(ctx, "m1", 2, []int64{rows[0].ID, rows[1].ID}, [][]float32{{1, 0}, {0, 1}}))
	if dim, err := s.StoredDim(ctx, "m1"); err != nil || dim != 2 {
		t.Fatalf("dim %d err %v", dim, err)
	}
	if n, _ := s.ChunkCount(ctx); n != 3 {
		t.Fatalf("chunks %d", n)
	}
	if c, _ := s.EmbeddingCounts(ctx); c["m1"] != 2 {
		t.Fatalf("counts %v", c)
	}
	if n, _ := s.StaleChunks(ctx, "m1"); n != 1 {
		t.Fatalf("stale for m1 = %d; want 1", n)
	}
	// A tombstoned document's chunks are neither live nor stale, though
	// its embeddings still count toward the model.
	must(t, s.Tombstone(ctx, model.KindBead, "gt", "gt-1"))
	if n, _ := s.StaleChunks(ctx, "m1"); n != 0 {
		t.Fatalf("stale after tombstone = %d; want 0", n)
	}
	if n, _ := s.ChunkCount(ctx); n != 0 {
		t.Fatalf("live chunks after tombstone = %d", n)
	}
}

func TestStoredDimRejectsMixedDimensions(t *testing.T) {
	s := testdb.New(t)
	ctx := context.Background()
	_, _, err := s.UpsertDocument(ctx, doc("gt-1", "h1"), []model.Chunk{{Ordinal: 0, Text: "a"}, {Ordinal: 1, Text: "b"}})
	must(t, err)
	rows := missing(t, s, "m1", 2)
	must(t, s.PutEmbeddings(ctx, "m1", 2, []int64{rows[0].ID}, [][]float32{{1, 0}}))
	must(t, s.PutEmbeddings(ctx, "m1", 3, []int64{rows[1].ID}, [][]float32{{1, 0, 0}}))
	if _, err := s.StoredDim(ctx, "m1"); err == nil {
		t.Fatal("one model with two dimensions must be an error")
	}
}

// A concurrent build that failed leaves an invalid index; EnsureIndex must
// treat it as absent and rebuild it.
func TestEnsureIndexRebuildsAnInvalidIndex(t *testing.T) {
	s := testdb.New(t)
	ctx := context.Background()
	created, err := s.EnsureIndex(ctx, "m1", 2)
	if err != nil || !created {
		t.Fatalf("%v %v", created, err)
	}
	_, err = s.Pool().Exec(ctx, `update pg_index set indisvalid = false where indexrelid = (
		select oid from pg_class where relname like 'chunk_embeddings_hnsw_m1_%')`)
	must(t, err)
	if ok, _ := s.HasIndex(ctx, "m1"); ok {
		t.Fatal("an invalid index must not count as present")
	}
	if created, err := s.EnsureIndex(ctx, "m1", 2); err != nil || !created {
		t.Fatalf("rebuild: created=%v err=%v", created, err)
	}
	if ok, _ := s.HasIndex(ctx, "m1"); !ok {
		t.Fatal("rebuilt index must be valid")
	}
}
