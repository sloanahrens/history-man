package store_test

import (
	"context"
	"strings"
	"testing"

	"github.com/sloanahrens/history-man/internal/model"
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

func TestStoredDimsAndCounts(t *testing.T) {
	s := testdb.New(t)
	ctx := context.Background()
	s.UpsertDocument(ctx, doc("gt-1", "h1"), []model.Chunk{{Ordinal: 0, Text: "a"}, {Ordinal: 1, Text: "b"}, {Ordinal: 2, Text: "c"}})
	if dim, err := s.StoredDim(ctx, "m1"); err != nil || dim != 0 {
		t.Fatalf("no vectors yet: dim %d err %v", dim, err)
	}
	rows, _ := s.ChunksMissingEmbedding(ctx, "m1", 0, 10)
	if err := s.PutEmbeddings(ctx, "m1", 2, []int64{rows[0].ID, rows[1].ID}, [][]float32{{1, 0}, {0, 1}}); err != nil {
		t.Fatal(err)
	}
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
	s.Tombstone(ctx, model.KindBead, "gt", "gt-1")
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
	s.UpsertDocument(ctx, doc("gt-1", "h1"), []model.Chunk{{Ordinal: 0, Text: "a"}, {Ordinal: 1, Text: "b"}})
	rows, _ := s.ChunksMissingEmbedding(ctx, "m1", 0, 10)
	s.PutEmbeddings(ctx, "m1", 2, []int64{rows[0].ID}, [][]float32{{1, 0}})
	s.PutEmbeddings(ctx, "m1", 3, []int64{rows[1].ID}, [][]float32{{1, 0, 0}})
	if _, err := s.StoredDim(ctx, "m1"); err == nil {
		t.Fatal("one model with two dimensions must be an error")
	}
}
