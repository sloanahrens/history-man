// Package stub is the test-only provider: embeddings are hash-bucketed word
// counts (so shared words mean nearby vectors), rerank is lexical overlap.
// It is deterministic and needs no network.
package stub

import (
	"context"
	"hash/fnv"
	"math"
	"strings"
)

type Embedder struct {
	Dimension int
	ModelName string
}

func (e Embedder) Model() string { return e.ModelName }
func (e Embedder) Dim() int      { return e.Dimension }

func words(s string) []string {
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9')
	})
}

func (e Embedder) Embed(_ context.Context, texts []string) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for i, t := range texts {
		v := make([]float32, e.Dimension)
		for _, w := range words(t) {
			h := fnv.New32a()
			h.Write([]byte(w))
			v[int(h.Sum32()%uint32(e.Dimension))] += 1
		}
		var n float64
		for _, x := range v {
			n += float64(x * x)
		}
		if n == 0 {
			v[0] = 1
			n = 1
		}
		n = math.Sqrt(n)
		for j := range v {
			v[j] = float32(float64(v[j]) / n)
		}
		out[i] = v
	}
	return out, nil
}

type Reranker struct{}

func (Reranker) Model() string { return "stub" }

func (Reranker) Rerank(_ context.Context, query string, docs []string) ([]float64, error) {
	q := map[string]bool{}
	for _, w := range words(query) {
		q[w] = true
	}
	scores := make([]float64, len(docs))
	for i, d := range docs {
		seen, hits := map[string]bool{}, 0
		for _, w := range words(d) {
			if q[w] && !seen[w] {
				hits++
				seen[w] = true
			}
		}
		if len(q) > 0 {
			scores[i] = float64(hits) / float64(len(q))
		}
	}
	return scores, nil
}
