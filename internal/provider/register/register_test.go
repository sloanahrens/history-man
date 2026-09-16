package register

import (
	"testing"

	"github.com/sloanahrens/history-man/internal/config"
	"github.com/sloanahrens/history-man/internal/provider"
)

// TestRegistersRealProviders guards the one thing init() exists for: after this
// package is linked in, the names in config.Default() resolve. Nothing else in
// the tree imports it, so without this test a typo in a name ships silently.
func TestRegistersRealProviders(t *testing.T) {
	d := config.Default()

	emb, err := provider.NewEmbedder(d.Embed)
	if err != nil {
		t.Fatalf("embed %q: %v", d.Embed.Provider, err)
	}
	if emb.Model() != d.Embed.Model {
		t.Fatalf("embed model = %q, want %q", emb.Model(), d.Embed.Model)
	}

	rr, err := provider.NewReranker(d.Rerank)
	if err != nil {
		t.Fatalf("rerank %q: %v", d.Rerank.Provider, err)
	}
	if rr.Model() != d.Rerank.Model {
		t.Fatalf("rerank model = %q, want %q", rr.Model(), d.Rerank.Model)
	}
}

// Ollama rerank is implemented but unselected; it must still resolve.
func TestOllamaRerankerIsRegistered(t *testing.T) {
	p := config.Provider{Provider: "ollama", Model: "qwen3-reranker:0.6b", URL: "http://localhost:11434"}
	if _, err := provider.NewReranker(p); err != nil {
		t.Fatalf("ollama rerank: %v", err)
	}
}
