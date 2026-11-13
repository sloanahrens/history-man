package register

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/sloanahrens/history-man/internal/config"
	"github.com/sloanahrens/history-man/internal/provider"
)

// ollamaKeepAlive serves both Ollama endpoints and returns a func that reports
// the keep_alive key of the last request body it received.
func ollamaKeepAlive(t *testing.T) (*httptest.Server, func() (any, bool)) {
	t.Helper()
	var last map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		last = nil
		if err := json.NewDecoder(r.Body).Decode(&last); err != nil {
			t.Errorf("request body: %v", err)
		}
		if r.URL.Path == "/api/embed" {
			w.Write([]byte(`{"embeddings":[[0.1,0.2]]}`))
			return
		}
		w.Write([]byte(`{"response":"yes","done":true}`))
	}))
	t.Cleanup(srv.Close)
	return srv, func() (any, bool) {
		v, ok := last["keep_alive"]
		return v, ok
	}
}

// The embedder built from a config file sends keep_alive: the compiled default
// keeps the model loaded for 30m, a configured value wins, and an explicit
// empty value sends no key.
func TestOllamaEmbedderBuiltFromConfigSendsKeepAlive(t *testing.T) {
	for name, tc := range map[string]struct {
		json string
		want any // nil means the key must be absent
	}{
		"old config, no key": {`{}`, "30m"},
		"configured":         {`{"embed":{"keep_alive":"45m"}}`, "45m"},
		"explicit empty":     {`{"embed":{"keep_alive":""}}`, nil},
	} {
		srv, keepAlive := ollamaKeepAlive(t)
		p := filepath.Join(t.TempDir(), "c.json")
		if err := os.WriteFile(p, []byte(tc.json), 0o644); err != nil {
			t.Fatal(err)
		}
		c, err := config.Load(p)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		c.Embed.URL = srv.URL
		emb, err := provider.NewEmbedder(c.Embed)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if _, err := emb.Embed(context.Background(), []string{"a"}); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if v, ok := keepAlive(); (tc.want == nil) == ok || v != tc.want {
			t.Errorf("%s: keep_alive = %v (present %v), want %v", name, v, ok, tc.want)
		}
	}
}

// The reranker built from a rerank block sends the block's keep_alive on its
// generate request, and no key when the block has none.
func TestOllamaRerankerBuiltFromConfigSendsKeepAlive(t *testing.T) {
	for name, tc := range map[string]struct {
		keepAlive string
		want      any
	}{
		"configured": {keepAlive: "30m", want: "30m"},
		"empty":      {keepAlive: "", want: nil},
	} {
		srv, keepAlive := ollamaKeepAlive(t)
		rr, err := provider.NewReranker(config.Provider{
			Provider: "ollama", Model: "qwen3-reranker:0.6b", URL: srv.URL, KeepAlive: tc.keepAlive,
		})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if _, err := rr.Rerank(context.Background(), "q", []string{"d"}); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if v, ok := keepAlive(); (tc.want == nil) == ok || v != tc.want {
			t.Errorf("%s: keep_alive = %v (present %v), want %v", name, v, ok, tc.want)
		}
	}
}
