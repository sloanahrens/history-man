// Package provider is the model seam. Nothing above it knows which backend
// is loaded; backends register themselves by config name.
package provider

import (
	"context"
	"fmt"

	"github.com/sloanahrens/history-man/internal/config"
	"github.com/sloanahrens/history-man/internal/provider/stub"
)

type Embedder interface {
	Embed(ctx context.Context, texts []string) ([][]float32, error)
	Model() string
	Dim() int
}

type Reranker interface {
	Rerank(ctx context.Context, query string, docs []string) ([]float64, error)
	Model() string
}

type Generator interface {
	Generate(ctx context.Context, prompt string) (string, error)
}

var (
	embedders = map[string]func(config.Provider) (Embedder, error){}
	rerankers = map[string]func(config.Provider) (Reranker, error){}
)

func RegisterEmbedder(name string, f func(config.Provider) (Embedder, error)) { embedders[name] = f }
func RegisterReranker(name string, f func(config.Provider) (Reranker, error)) { rerankers[name] = f }

func init() {
	RegisterEmbedder("stub", func(p config.Provider) (Embedder, error) {
		d := p.Dim
		if d == 0 {
			d = 64
		}
		return stub.Embedder{Dimension: d, ModelName: "stub"}, nil
	})
	RegisterReranker("stub", func(config.Provider) (Reranker, error) { return stub.Reranker{}, nil })
}

func NewEmbedder(p config.Provider) (Embedder, error) {
	f, ok := embedders[p.Provider]
	if !ok {
		return nil, fmt.Errorf("unknown embed provider %q", p.Provider)
	}
	return f(p)
}

func NewReranker(p config.Provider) (Reranker, error) {
	f, ok := rerankers[p.Provider]
	if !ok {
		return nil, fmt.Errorf("unknown rerank provider %q", p.Provider)
	}
	return f(p)
}
