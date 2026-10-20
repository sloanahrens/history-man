package register

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/sloanahrens/history-man/internal/config"
	"github.com/sloanahrens/history-man/internal/provider"
	"github.com/sloanahrens/history-man/internal/provider/fallback"
	"github.com/sloanahrens/history-man/internal/provider/jev"
	"github.com/sloanahrens/history-man/internal/provider/llamacpp"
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

// Selecting jev is config alone: {"rerank":{"provider":"jev","model":"jev-1.13.0"}}
// must resolve, and with no key file on the host (the key is read at rerank time).
func TestJevRerankerIsRegisteredAndSelectedByConfig(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	path := filepath.Join(t.TempDir(), "c.json")
	if err := os.WriteFile(path, []byte(`{"rerank":{"provider":"jev","model":"jev-1.13.0"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	c, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	rr, err := provider.NewReranker(c.Rerank)
	if err != nil {
		t.Fatalf("rerank %q: %v", c.Rerank.Provider, err)
	}
	if _, ok := rr.(*jev.Reranker); !ok || rr.Model() != "jev-1.13.0" {
		t.Fatalf("reranker = %T model %q, want *jev.Reranker jev-1.13.0", rr, rr.Model())
	}
}

// Ollama rerank is implemented but unselected; it must still resolve.
func TestOllamaRerankerIsRegistered(t *testing.T) {
	p := config.Provider{Provider: "ollama", Model: "qwen3-reranker:0.6b", URL: "http://localhost:11434"}
	if _, err := provider.NewReranker(p); err != nil {
		t.Fatalf("ollama rerank: %v", err)
	}
}

// {"rerank":{"provider":"jev+llamacpp"}} alone builds jev with its pinned
// model and falls back to the default local llamacpp reranker; rerank_fallback
// replaces the latter.
func TestJevLlamacppIsRegisteredAndSelectedByConfig(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	load := func(json string) config.Config {
		path := filepath.Join(t.TempDir(), "c.json")
		if err := os.WriteFile(path, []byte(json), 0o644); err != nil {
			t.Fatal(err)
		}
		c, err := config.Load(path)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}

	c := load(`{"rerank":{"provider":"jev+llamacpp"}}`)
	rr, err := provider.NewReranker(c.Rerank)
	if err != nil {
		t.Fatal(err)
	}
	fb, ok := rr.(*fallback.Reranker)
	if !ok {
		t.Fatalf("reranker = %T, want *fallback.Reranker", rr)
	}
	if _, ok := fb.Primary.(*jev.Reranker); !ok || fb.Primary.Model() != jev.DefaultModel {
		t.Fatalf("primary = %T model %q, want jev with its pinned model", fb.Primary, fb.Primary.Model())
	}
	ll, ok := fb.Secondary.(*llamacpp.Reranker)
	if !ok || ll.URL != "http://localhost:8012" || ll.ModelName != "qwen3-reranker-0.6b" {
		t.Fatalf("secondary = %#v, want the default llamacpp reranker", fb.Secondary)
	}

	c = load(`{"rerank":{"provider":"jev+llamacpp","model":"jev-1.13.0",
		"rerank_fallback":{"provider":"llamacpp","model":"qwen3-reranker-4b","url":"http://localhost:9"}}}`)
	rr, err = provider.NewReranker(c.Rerank)
	if err != nil {
		t.Fatal(err)
	}
	ll = rr.(*fallback.Reranker).Secondary.(*llamacpp.Reranker)
	if ll.URL != "http://localhost:9" || ll.ModelName != "qwen3-reranker-4b" {
		t.Fatalf("secondary = %#v, want the configured rerank_fallback", ll)
	}

	// The compiled default is this composite with the local fallback.
	rr, err = provider.NewReranker(config.Default().Rerank)
	if err != nil {
		t.Fatal(err)
	}
	fb, ok = rr.(*fallback.Reranker)
	if !ok || fb.Primary.Model() != "jev-1.13.0" {
		t.Fatalf("default reranker = %T, want *fallback.Reranker on jev-1.13.0", rr)
	}
	if ll, ok := fb.Secondary.(*llamacpp.Reranker); !ok || ll.URL != "http://localhost:8012" {
		t.Fatalf("default secondary = %#v, want the local llamacpp reranker", fb.Secondary)
	}
}

func TestJevLlamacppCannotFallBackToItself(t *testing.T) {
	p := config.Provider{Provider: config.JevLlamacpp, RerankFallback: &config.Provider{Provider: config.JevLlamacpp}}
	if _, err := provider.NewReranker(p); err == nil {
		t.Fatal("want an error for a fallback that is itself jev+llamacpp")
	}
}
