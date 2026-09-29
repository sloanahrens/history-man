package store_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/pgvector/pgvector-go"

	"github.com/sloanahrens/history-man/internal/model"
	"github.com/sloanahrens/history-man/internal/store"
	"github.com/sloanahrens/history-man/internal/store/testdb"
)

func ptr[T any](v T) *T { return &v }

func TestTextAndVectorTopKHonourFilters(t *testing.T) {
	s := testdb.New(t)
	testdb.Seed(t, s)
	ctx := context.Background()
	txt, err := s.TextTopK(ctx, "dolt", model.Filter{}, 10)
	if err != nil || len(txt) != 2 {
		t.Fatalf("%v %v", txt, err)
	}
	if txt, _ = s.TextTopK(ctx, "dolt", model.Filter{Statuses: []string{"open"}}, 10); len(txt) != 1 {
		t.Fatalf("status filter: %v", txt)
	}
	e := testdb.SeedEmbedder()
	q, _ := e.Embed(ctx, []string{"dolt server hang"})
	vec, err := s.VectorTopK(ctx, testdb.SeedModel, q[0], model.Filter{Labels: []string{"dolt"}}, 10)
	if err != nil || len(vec) != 2 {
		t.Fatalf("%v %v", vec, err)
	}
	hits, err := s.LoadHits(ctx, []int64{vec[0].ChunkID})
	h := hits[vec[0].ChunkID]
	if err != nil || h.ID != "gt-1" || h.ChildProvenance.Field != "description" || h.Provenance.Rig != "gt" {
		t.Fatalf("%+v %v", h, err)
	}
	if v, _ := s.VectorTopK(ctx, testdb.SeedModel, q[0], model.Filter{Since: ptr(time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC))}, 10); len(v) != 0 {
		t.Fatal("since filter must exclude old docs")
	}
	if v, _ := s.VectorTopK(ctx, testdb.SeedModel, q[0], model.Filter{Rigs: []string{"om"}}, 10); len(v) != 0 {
		t.Fatal("rig filter must exclude other rigs")
	}
	if err := s.Tombstone(ctx, model.KindBead, "gt", "gt-1"); err != nil {
		t.Fatal(err)
	}
	if v, _ := s.TextTopK(ctx, "dolt", model.Filter{}, 10); len(v) != 1 {
		t.Fatal("tombstones excluded by default")
	}
	if v, _ := s.TextTopK(ctx, "dolt", model.Filter{IncludeDeleted: true}, 10); len(v) != 2 {
		t.Fatal("IncludeDeleted must include them")
	}
}

// With the model's index built, the vector query must be answerable from it:
// the SQL has to repeat the index expression and predicate exactly.
func TestVectorQueryUsesThePartialIndex(t *testing.T) {
	s := testdb.New(t)
	testdb.Seed(t, s)
	ctx := context.Background()
	if _, err := s.EnsureIndex(ctx, testdb.SeedModel, testdb.SeedDim); err != nil {
		t.Fatal(err)
	}
	tx, err := s.Pool().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `set local enable_seqscan = off`); err != nil { // three rows: make the planner show its hand
		t.Fatal(err)
	}
	vec := make([]float32, testdb.SeedDim)
	vec[0] = 1
	rows, err := tx.Query(ctx, "explain "+store.VectorQuery(testdb.SeedModel, testdb.SeedDim), pgvector.NewVector(vec), 5)
	if err != nil {
		t.Fatal(err)
	}
	var plan []string
	for rows.Next() {
		var line string
		rows.Scan(&line)
		plan = append(plan, line)
	}
	rows.Close()
	if joined := strings.Join(plan, "\n"); !strings.Contains(joined, "chunk_embeddings_hnsw_stub_") {
		t.Fatalf("vector query does not use the partial index:\n%s", joined)
	}
}
