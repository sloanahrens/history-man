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

// TestJevRerankerGetsTheCap pins the rerank block's daily cap and token price
// onto the hosted jev reranker config builds, both when it is named directly
// and as the primary of the jev+llamacpp composite: without them the reranker
// spends its compiled defaults and the operator's ceiling is ignored (hm-0ds).
func TestJevRerankerGetsTheCap(t *testing.T) {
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
	itself := func(rr provider.Reranker) provider.Reranker { return rr }
	primaryOf := func(rr provider.Reranker) provider.Reranker {
		fb, ok := rr.(*fallback.Reranker)
		if !ok {
			t.Fatalf("reranker = %T, want *fallback.Reranker", rr)
		}
		return fb.Primary
	}

	for name, tc := range map[string]struct {
		json       string
		jevOf      func(provider.Reranker) provider.Reranker
		cap, price float64
	}{
		"jev":          {`{"rerank":{"provider":"jev","daily_cap_usd":2,"usd_per_billion_tokens":50}}`, itself, 2, 50},
		"jev+llamacpp": {`{"rerank":{"provider":"jev+llamacpp","daily_cap_usd":2,"usd_per_billion_tokens":50}}`, primaryOf, 2, 50},
		// No keys: the reranker's own defaults apply, so the fields stay zero.
		"keys absent": {`{"rerank":{"provider":"jev"}}`, itself, 0, 0},
	} {
		c := load(tc.json)
		rr, err := provider.NewReranker(c.Rerank)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		got, ok := tc.jevOf(rr).(*jev.Reranker)
		if !ok {
			t.Fatalf("%s: reranker = %T, want *jev.Reranker", name, tc.jevOf(rr))
		}
		if got.DailyCapUSD != tc.cap || got.USDPerBillionTokens != tc.price {
			t.Errorf("%s: cap %v price %v, want %v and %v", name, got.DailyCapUSD, got.USDPerBillionTokens, tc.cap, tc.price)
		}
	}
}

// TestScrubReachesTheJevPrimaryOfTheDefaultComposite pins the wiring the switch
// depends on: {"rerank":{"scrub":true}} on the default jev+llamacpp block (and on
// an explicit composite) must reach the jev primary the composite builds, and a
// block without it must leave the primary unscrubbed; the local fallback never
// carries the flag (it never leaves the machine).
func TestScrubReachesTheJevPrimaryOfTheDefaultComposite(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	primaryScrub := func(p config.Provider) bool {
		t.Helper()
		rr, err := provider.NewReranker(p)
		if err != nil {
			t.Fatal(err)
		}
		fb, ok := rr.(*fallback.Reranker)
		if !ok {
			t.Fatalf("reranker = %T, want *fallback.Reranker", rr)
		}
		primary, ok := fb.Primary.(*jev.Reranker)
		if !ok {
			t.Fatalf("primary = %T, want *jev.Reranker", fb.Primary)
		}
		return primary.Scrub
	}

	d := config.Default().Rerank
	if primaryScrub(d) {
		t.Fatal("the default block scrubs: the switch must be off unless configured")
	}
	d.Scrub = true
	if !primaryScrub(d) {
		t.Fatal("scrub:true on the default composite block does not reach the jev primary")
	}

	explicit := config.Provider{Provider: config.JevLlamacpp, Model: "jev-1.13.0", Scrub: true}
	if !primaryScrub(explicit) {
		t.Fatal("scrub:true on an explicit jev+llamacpp block does not reach the jev primary")
	}
	explicit.Scrub = false
	if primaryScrub(explicit) {
		t.Fatal("scrub:false on an explicit composite block reaches the jev primary")
	}
}
