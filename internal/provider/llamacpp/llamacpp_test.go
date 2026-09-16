package llamacpp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestRerankReturnsScoresInDocumentOrder is the regression the spike recorded:
// /v1/rerank answers in SCORE order, so index 1 arrives first and a naive
// "take results as they come" implementation silently mislabels documents.
func TestRerankReturnsScoresInDocumentOrder(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/rerank" {
			t.Fatalf("path %s", r.URL.Path)
		}
		json.NewDecoder(r.Body).Decode(&got)
		w.Write([]byte(`{"results":[{"index":1,"relevance_score":0.9},{"index":0,"relevance_score":0.1}]}`))
	}))
	defer srv.Close()

	s, err := (&Reranker{URL: srv.URL, ModelName: "qwen3-reranker-0.6b"}).
		Rerank(context.Background(), "dolt hang", []string{"apple pie", "dolt server hung"})
	if err != nil {
		t.Fatal(err)
	}
	if len(s) != 2 || s[0] != 0.1 || s[1] != 0.9 {
		t.Fatalf("scores = %v, want [0.1 0.9] in document order", s)
	}
	if got["model"] != "qwen3-reranker-0.6b" || got["query"] != "dolt hang" {
		t.Fatalf("%v", got)
	}
	if docs, _ := got["documents"].([]any); len(docs) != 2 || docs[1] != "dolt server hung" {
		t.Fatalf("documents %v", got["documents"])
	}
}

func TestRerankMissingIndexIsError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"results":[{"index":0,"relevance_score":0.9}]}`))
	}))
	defer srv.Close()
	_, err := (&Reranker{URL: srv.URL, ModelName: "m"}).Rerank(context.Background(), "q", []string{"a", "b"})
	if err == nil || !strings.Contains(err.Error(), "1 results for 2 documents") {
		t.Fatalf("a short result set must be an error naming the count: %v", err)
	}
}

func TestRerankUnreachableNamesURLAndModel(t *testing.T) {
	_, err := (&Reranker{URL: "http://127.0.0.1:1", ModelName: "qwen3-reranker-0.6b"}).
		Rerank(context.Background(), "q", []string{"d"})
	if err == nil || !strings.Contains(err.Error(), "127.0.0.1:1") {
		t.Fatalf("error must name the URL: %v", err)
	}
	if err == nil || !strings.Contains(err.Error(), "qwen3-reranker-0.6b") {
		t.Fatalf("error must name the model: %v", err)
	}
}

func TestRerankHTTPErrorIsError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "model not loaded", http.StatusInternalServerError)
	}))
	defer srv.Close()
	_, err := (&Reranker{URL: srv.URL, ModelName: "m"}).Rerank(context.Background(), "q", []string{"a"})
	if err == nil || !strings.Contains(err.Error(), "500") || !strings.Contains(err.Error(), "model not loaded") {
		t.Fatalf("want status and body in error: %v", err)
	}
}

func TestRerankNoDocumentsSkipsTheRoundTrip(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatal("no documents must not call the server")
	}))
	defer srv.Close()
	s, err := (&Reranker{URL: srv.URL, ModelName: "m"}).Rerank(context.Background(), "q", nil)
	if err != nil || len(s) != 0 {
		t.Fatalf("%v %v", s, err)
	}
}
