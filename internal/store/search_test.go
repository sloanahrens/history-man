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

// Questions carry words no chunk has; full-text search must still rank the
// chunks that match most of the rest, not demand every word.
func TestTextTopKRanksPartialMatches(t *testing.T) {
	s := testdb.New(t)
	testdb.Seed(t, s)
	ctx := context.Background()
	txt, err := s.TextTopK(ctx, "why does the dolt server hang on push during backups?", model.Filter{}, 10)
	if err != nil || len(txt) != 2 {
		t.Fatalf("want gt-1 and gt-3: %v %v", txt, err)
	}
	hits, err := s.LoadHits(ctx, []int64{txt[0].ChunkID})
	if err != nil || hits[txt[0].ChunkID].ID != "gt-1" {
		t.Fatalf("most-matching chunk must rank first: %+v %v", hits, err)
	}
	if txt, err := s.TextTopK(ctx, "when did the", model.Filter{}, 10); err != nil || len(txt) != 0 {
		t.Fatalf("stopwords only: %v %v", txt, err)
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

// Above 2000 dims the index and the search are halfvec; the query must still
// be answered from the partial index, and top-1 must still be exact-match.
func TestHalfvecIndexServesHighDimensionalModels(t *testing.T) {
	s := testdb.New(t)
	ctx := context.Background()
	const dim = 2560
	doc := model.Document{Kind: model.KindBead, Rig: "gt", SourceID: "gt-1", Title: "t", Body: "b", ContentHash: "h"}
	if _, _, err := s.UpsertDocument(ctx, doc, []model.Chunk{{Ordinal: 0, Text: "a"}, {Ordinal: 1, Text: "b"}}); err != nil {
		t.Fatal(err)
	}
	rows, err := s.ChunksMissingEmbedding(ctx, "big", 0, 10)
	if err != nil || len(rows) != 2 {
		t.Fatalf("%v %v", rows, err)
	}
	a, b := make([]float32, dim), make([]float32, dim)
	a[0], b[1] = 1, 1
	if err := s.PutEmbeddings(ctx, "big", dim, []int64{rows[0].ID, rows[1].ID}, [][]float32{a, b}); err != nil {
		t.Fatal(err)
	}
	if created, err := s.EnsureIndex(ctx, "big", dim); err != nil || !created {
		t.Fatalf("halfvec index: %v %v", created, err)
	}
	got, err := s.VectorTopK(ctx, "big", a, model.Filter{}, 2)
	if err != nil || len(got) != 2 || got[0].ChunkID != rows[0].ID {
		t.Fatalf("%+v %v", got, err)
	}
	tx, err := s.Pool().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `set local enable_seqscan = off`); err != nil {
		t.Fatal(err)
	}
	plan, err := tx.Query(ctx, "explain "+store.VectorQuery("big", dim), pgvector.NewVector(a), 2)
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for plan.Next() {
		var l string
		if err := plan.Scan(&l); err != nil {
			t.Fatal(err)
		}
		lines = append(lines, l)
	}
	plan.Close()
	if j := strings.Join(lines, "\n"); !strings.Contains(j, "chunk_embeddings_hnsw_big_") {
		t.Fatalf("halfvec query does not use the index:\n%s", j)
	}
}

func TestIndexRefusesDimensionsNoHNSWCanHold(t *testing.T) {
	s := testdb.New(t)
	if _, err := s.EnsureIndex(context.Background(), "huge", 4096); err == nil || !strings.Contains(err.Error(), "fewer") {
		t.Fatalf("err %v", err)
	}
}
