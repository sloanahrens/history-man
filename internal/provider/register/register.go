// Package register wires the real providers into the registry. Imported for
// side effects by cli; tests that want the stub never import it.
package register

import (
	"github.com/sloanahrens/history-man/internal/config"
	"github.com/sloanahrens/history-man/internal/provider"
	"github.com/sloanahrens/history-man/internal/provider/jev"
	"github.com/sloanahrens/history-man/internal/provider/llamacpp"
	"github.com/sloanahrens/history-man/internal/provider/ollama"
)

func init() {
	provider.RegisterEmbedder("ollama", func(p config.Provider) (provider.Embedder, error) {
		return &ollama.Embedder{URL: p.URL, ModelName: p.Model, Fallback: p.Dim}, nil
	})
	provider.RegisterReranker("ollama", func(p config.Provider) (provider.Reranker, error) {
		return &ollama.Reranker{URL: p.URL, ModelName: p.Model}, nil
	})
	provider.RegisterReranker("jev", func(p config.Provider) (provider.Reranker, error) {
		return &jev.Reranker{URL: p.URL, ModelName: p.Model}, nil
	})
	provider.RegisterReranker("llamacpp", func(p config.Provider) (provider.Reranker, error) {
		return &llamacpp.Reranker{URL: p.URL, ModelName: p.Model}, nil
	})
}
