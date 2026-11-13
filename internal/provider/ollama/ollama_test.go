package ollama

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestOllamaEmbedPostsInputAndReportsDim(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/embed" {
			t.Fatalf("path %s", r.URL.Path)
		}
		json.NewDecoder(r.Body).Decode(&got)
		w.Write([]byte(`{"embeddings":[[0.1,0.2,0.3],[0.4,0.5,0.6]]}`))
	}))
	defer srv.Close()
	e := &Embedder{URL: srv.URL, ModelName: "qwen3-embedding:0.6b"}
	v, err := e.Embed(context.Background(), []string{"a", "b"})
	if err != nil || len(v) != 2 || len(v[1]) != 3 || e.Dim() != 3 {
		t.Fatalf("%v %v dim=%d", v, err, e.Dim())
	}
	if got["model"] != "qwen3-embedding:0.6b" || len(got["input"].([]any)) != 2 {
		t.Fatalf("%v", got)
	}
}

func TestOllamaEmbedFallsBackToConfiguredDim(t *testing.T) {
	e := &Embedder{URL: "http://localhost:11434", ModelName: "m", Fallback: 1024}
	if e.Dim() != 1024 {
		t.Fatalf("dim before first call = %d, want 1024", e.Dim())
	}
	if e.Model() != "m" {
		t.Fatalf("model = %q", e.Model())
	}
}

// One embedder serves every rig's sync workers, so Embed and Dim are reachable
// from several goroutines at once. Run with -race; the test is the detector.
func TestOllamaEmbedIsSafeUnderConcurrentUse(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"embeddings":[[0.1,0.2,0.3]]}`))
	}))
	defer srv.Close()
	e := &Embedder{URL: srv.URL, ModelName: "m"}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := e.Embed(context.Background(), []string{"a"}); err != nil {
				t.Error(err)
			}
			if e.Dim() != 3 {
				t.Errorf("dim = %d", e.Dim())
			}
		}()
	}
	wg.Wait()
}

func TestOllamaEmbedErrorNamesURLAndModel(t *testing.T) {
	_, err := (&Embedder{URL: "http://127.0.0.1:1", ModelName: "qwen3-embedding:0.6b"}).
		Embed(context.Background(), []string{"a"})
	if err == nil || !strings.Contains(err.Error(), "127.0.0.1:1") {
		t.Fatalf("error must name the URL: %v", err)
	}
	if err == nil || !strings.Contains(err.Error(), "qwen3-embedding:0.6b") {
		t.Fatalf("error must name the model: %v", err)
	}
}

func TestOllamaRerankParsesYesNo(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		var req map[string]any
		json.NewDecoder(r.Body).Decode(&req)
		if strings.Contains(req["prompt"].(string), "<Document>: relevant") {
			w.Write([]byte(`{"response":"yes","done":true}`))
			return
		}
		w.Write([]byte(`{"response":"no","done":true}`))
	}))
	defer srv.Close()
	s, err := (&Reranker{URL: srv.URL, ModelName: "qwen3-reranker:0.6b"}).Rerank(context.Background(), "q", []string{"relevant", "noise"})
	if err != nil || s[0] <= s[1] || calls != 2 {
		t.Fatalf("%v %v calls=%d", s, err, calls)
	}
}

func TestOllamaRerankPostsPromptAndSamplingOptions(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/generate" {
			t.Fatalf("path %s", r.URL.Path)
		}
		json.NewDecoder(r.Body).Decode(&got)
		w.Write([]byte(`{"response":"yes","done":true}`))
	}))
	defer srv.Close()
	if _, err := (&Reranker{URL: srv.URL, ModelName: "qwen3-reranker:0.6b"}).
		Rerank(context.Background(), "why postgres", []string{"we chose pgvector"}); err != nil {
		t.Fatal(err)
	}
	if got["model"] != "qwen3-reranker:0.6b" || got["stream"] != false {
		t.Fatalf("%v", got)
	}
	p, _ := got["prompt"].(string)
	for _, want := range []string{"<Instruct>:", "<Query>: why postgres", "<Document>: we chose pgvector"} {
		if !strings.Contains(p, want) {
			t.Fatalf("prompt missing %q: %s", want, p)
		}
	}
	opts, _ := got["options"].(map[string]any)
	if opts["num_predict"] != float64(1) || opts["temperature"] != float64(0) {
		t.Fatalf("options %v", opts)
	}
}

func TestOllamaRerankUsesLogprobsProbability(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"response":"Yes","done":true,"logprobs":[{"token":"Yes","logprob":-0.01,` +
			`"top_logprobs":[{"token":"No","logprob":-5.0},{"token":"Yes","logprob":-0.01}]}]}`))
	}))
	defer srv.Close()
	s, err := (&Reranker{URL: srv.URL, ModelName: "m"}).Rerank(context.Background(), "q", []string{"d"})
	if err != nil || len(s) != 1 {
		t.Fatalf("%v %v", s, err)
	}
	// P(yes) = e^-0.01 ≈ 0.99 — the logprob wins over the bare "yes" string.
	if s[0] < 0.98 || s[0] > 1.0 {
		t.Fatalf("score = %v, want ~0.99", s[0])
	}
}

func TestOllamaRerankUnreachableIsError(t *testing.T) {
	_, err := (&Reranker{URL: "http://127.0.0.1:1", ModelName: "m"}).Rerank(context.Background(), "q", []string{"d"})
	if err == nil || !strings.Contains(err.Error(), "127.0.0.1:1") {
		t.Fatalf("error must name the URL: %v", err)
	}
}

func TestOllamaEmbedHTTPErrorIsError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":"model not found"}`, http.StatusNotFound)
	}))
	defer srv.Close()
	_, err := (&Embedder{URL: srv.URL, ModelName: "nope"}).Embed(context.Background(), []string{"a"})
	if err == nil || !strings.Contains(err.Error(), "404") || !strings.Contains(err.Error(), "model not found") {
		t.Fatalf("want status and body in error: %v", err)
	}
}

// keep_alive keeps an idle model loaded between queries. It is sent only when
// set, so an empty value leaves Ollama's own unload timer in place.
func TestOllamaEmbedSendsKeepAliveOnlyWhenSet(t *testing.T) {
	for name, tc := range map[string]struct {
		keepAlive string
		want      any // nil means the key must be absent
	}{
		"configured": {keepAlive: "5m", want: "5m"},
		"forever":    {keepAlive: "-1", want: "-1"},
		"empty":      {keepAlive: "", want: nil},
	} {
		var got map[string]any
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
				t.Errorf("%s: request body: %v", name, err)
			}
			w.Write([]byte(`{"embeddings":[[0.1]]}`))
		}))
		e := &Embedder{URL: srv.URL, ModelName: "m", KeepAlive: tc.keepAlive}
		if _, err := e.Embed(context.Background(), []string{"a"}); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		srv.Close()
		if v, ok := got["keep_alive"]; (tc.want == nil) == ok || v != tc.want {
			t.Errorf("%s: keep_alive = %v (present %v), want %v", name, v, ok, tc.want)
		}
	}
}

func TestOllamaRerankSendsKeepAliveOnlyWhenSet(t *testing.T) {
	for name, tc := range map[string]struct {
		keepAlive string
		want      any
	}{
		"configured": {keepAlive: "30m", want: "30m"},
		"empty":      {keepAlive: "", want: nil},
	} {
		var got map[string]any
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
				t.Errorf("%s: request body: %v", name, err)
			}
			w.Write([]byte(`{"response":"yes","done":true}`))
		}))
		r := &Reranker{URL: srv.URL, ModelName: "m", KeepAlive: tc.keepAlive}
		if _, err := r.Rerank(context.Background(), "q", []string{"d"}); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		srv.Close()
		if v, ok := got["keep_alive"]; (tc.want == nil) == ok || v != tc.want {
			t.Errorf("%s: keep_alive = %v (present %v), want %v", name, v, ok, tc.want)
		}
	}
}
