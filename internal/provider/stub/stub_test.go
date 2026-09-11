package stub

import (
	"context"
	"math"
	"testing"
)

func TestEmbedDeterministicUnitLength(t *testing.T) {
	e := Embedder{Dimension: 16, ModelName: "stub"}
	a, _ := e.Embed(context.Background(), []string{"hello world", "hello world"})
	if len(a) != 2 || len(a[0]) != 16 {
		t.Fatalf("shape %d x %d", len(a), len(a[0]))
	}
	for i := range a[0] {
		if a[0][i] != a[1][i] {
			t.Fatal("same text must embed identically")
		}
	}
	var norm float64
	for _, v := range a[0] {
		norm += float64(v * v)
	}
	if math.Abs(norm-1) > 1e-3 {
		t.Fatalf("norm %f", norm)
	}
}

func TestEmbedSharedWordsAreCloser(t *testing.T) {
	e := Embedder{Dimension: 64, ModelName: "stub"}
	v, _ := e.Embed(context.Background(), []string{"dolt server hang", "dolt server crash", "unrelated poetry"})
	if cos(v[0], v[1]) <= cos(v[0], v[2]) {
		t.Fatal("overlapping texts must be closer than disjoint ones")
	}
}

func cos(a, b []float32) float64 {
	var s float64
	for i := range a {
		s += float64(a[i] * b[i])
	}
	return s
}

func TestRerankScoresLexicalOverlap(t *testing.T) {
	r := Reranker{}
	s, _ := r.Rerank(context.Background(), "dolt hang", []string{"the dolt server hang", "gardening"})
	if s[0] <= s[1] {
		t.Fatalf("scores %v", s)
	}
}
