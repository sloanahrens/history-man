// Package register wires the real providers into the registry. Imported for
// side effects by cli; tests that want the stub never import it.
package register

import (
	"fmt"

	"github.com/sloanahrens/history-man/internal/config"
	"github.com/sloanahrens/history-man/internal/provider"
	"github.com/sloanahrens/history-man/internal/provider/fallback"
	"github.com/sloanahrens/history-man/internal/provider/jev"
	"github.com/sloanahrens/history-man/internal/provider/llamacpp"
	"github.com/sloanahrens/history-man/internal/provider/ollama"
)

func init() {
	provider.RegisterEmbedder("ollama", func(p config.Provider) (provider.Embedder, error) {
		return &ollama.Embedder{URL: p.URL, ModelName: p.Model, KeepAlive: p.KeepAlive, Fallback: p.Dim}, nil
	})
	provider.RegisterReranker("ollama", func(p config.Provider) (provider.Reranker, error) {
		return &ollama.Reranker{URL: p.URL, ModelName: p.Model, KeepAlive: p.KeepAlive}, nil
	})
	provider.RegisterReranker("jev", func(p config.Provider) (provider.Reranker, error) {
		return &jev.Reranker{
			URL: p.URL, ModelName: p.Model, Scrub: p.Scrub,
			DailyCapUSD: p.DailyCapUSD, USDPerBillionTokens: p.USDPerBillionTokens,
		}, nil
	})
	provider.RegisterReranker("llamacpp", func(p config.Provider) (provider.Reranker, error) {
		return &llamacpp.Reranker{URL: p.URL, ModelName: p.Model}, nil
	})
	provider.RegisterReranker(config.JevLlamacpp, newJevLlamacpp)
}

// newJevLlamacpp builds the jev reranker from the rerank block and the
// llamacpp one from its rerank_fallback.
func newJevLlamacpp(p config.Provider) (provider.Reranker, error) {
	fb, _ := p.Fallback()
	if fb.Provider == config.JevLlamacpp {
		return nil, fmt.Errorf("rerank_fallback of %s cannot be %s", config.JevLlamacpp, config.JevLlamacpp)
	}
	primary, err := provider.NewReranker(p.Primary())
	if err != nil {
		return nil, err
	}
	secondary, err := provider.NewReranker(fb)
	if err != nil {
		return nil, fmt.Errorf("rerank_fallback: %w", err)
	}
	return &fallback.Reranker{
		Primary: primary, Secondary: secondary,
		PrimaryName: p.Primary().Provider, SecondaryName: fb.Provider,
	}, nil
}
