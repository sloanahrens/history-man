// Package ollama talks to a native Ollama server: embeddings over /api/embed,
// and reranking by asking the model to judge each (query, document) pair over
// /api/generate. Ollama rerank is implemented but not the M1 default — see
// docs/spikes/2026-09-rerank-runtime.md for why llama.cpp won.
package ollama

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/sloanahrens/history-man/internal/provider"
)

var (
	_ provider.Embedder = (*Embedder)(nil)
	_ provider.Reranker = (*Reranker)(nil)

	// callTimeout covers the cold call, which pays model load (~45 s on the
	// spike machine); warm calls are tens of milliseconds.
	callTimeout = 60 * time.Second
	httpClient  = &http.Client{Timeout: callTimeout}
)

// instruct is the Qwen3-Reranker judgement template, in the form the model was
// trained on. The document text must follow the "<Document>: " marker directly.
const instruct = "<Instruct>: Given a query and a document, judge whether the document answers the query.\n" +
	"<Query>: %s\n<Document>: %s\n<Answer>: "

type Embedder struct {
	URL       string
	ModelName string
	// KeepAlive is sent as keep_alive when non-empty, so Ollama keeps the model
	// loaded between queries instead of unloading it after its idle timeout.
	KeepAlive string
	// Fallback is the dimension to report before the first response (config's
	// Dim). It is only a placeholder: a real vector length always wins.
	Fallback int

	// One embedder is shared by every sync worker, so the cached dimension is
	// guarded.
	mu  sync.Mutex
	dim int
}

func (e *Embedder) Model() string { return e.ModelName }

// Dim reports the configured dimension until the server has shown us a vector,
// then the true length of that vector.
func (e *Embedder) Dim() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.dim > 0 {
		return e.dim
	}
	return e.Fallback
}

type embedRequest struct {
	Model     string   `json:"model"`
	Input     []string `json:"input"`
	KeepAlive string   `json:"keep_alive,omitempty"`
}

type embedResponse struct {
	Embeddings [][]float32 `json:"embeddings"`
}

func (e *Embedder) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	if len(texts) == 0 {
		return nil, nil
	}
	var out embedResponse
	req := embedRequest{Model: e.ModelName, Input: texts, KeepAlive: e.KeepAlive}
	if err := post(ctx, e.URL+"/api/embed", e.ModelName, req, &out); err != nil {
		return nil, err
	}
	if len(out.Embeddings) != len(texts) {
		return nil, fmt.Errorf("ollama embed %s model %s: got %d embeddings for %d inputs",
			e.URL, e.ModelName, len(out.Embeddings), len(texts))
	}
	if len(out.Embeddings[0]) > 0 {
		e.mu.Lock()
		e.dim = len(out.Embeddings[0])
		e.mu.Unlock()
	}
	return out.Embeddings, nil
}

type Reranker struct {
	URL       string
	ModelName string
	// KeepAlive is sent as keep_alive when non-empty; see Embedder.KeepAlive.
	KeepAlive string
}

func (r *Reranker) Model() string { return r.ModelName }

type generateRequest struct {
	Model   string         `json:"model"`
	Prompt  string         `json:"prompt"`
	Stream  bool           `json:"stream"`
	Options map[string]any `json:"options"`
	// Logprobs asks for per-token probabilities; servers that predate the field
	// ignore it and the answer string is parsed instead.
	Logprobs  bool   `json:"logprobs"`
	KeepAlive string `json:"keep_alive,omitempty"`
}

type generateResponse struct {
	Response string `json:"response"`
	Logprobs []struct {
		Token       string  `json:"token"`
		Logprob     float64 `json:"logprob"`
		TopLogprobs []token `json:"top_logprobs"`
	} `json:"logprobs"`
}

type token struct {
	Token   string  `json:"token"`
	Logprob float64 `json:"logprob"`
}

// Rerank scores each document independently: one judgement per pair, in
// document order. Slack on a down or slow reranker is the caller's decision.
func (r *Reranker) Rerank(ctx context.Context, query string, docs []string) ([]float64, error) {
	scores := make([]float64, len(docs))
	for i, d := range docs {
		s, err := r.judge(ctx, query, d)
		if err != nil {
			return nil, err
		}
		scores[i] = s
	}
	return scores, nil
}

func (r *Reranker) judge(ctx context.Context, query, doc string) (float64, error) {
	req := generateRequest{
		Model:     r.ModelName,
		Prompt:    fmt.Sprintf(instruct, query, doc),
		Stream:    false,
		Options:   map[string]any{"num_predict": 1, "temperature": 0},
		Logprobs:  true,
		KeepAlive: r.KeepAlive,
	}
	var out generateResponse
	if err := post(ctx, r.URL+"/api/generate", r.ModelName, req, &out); err != nil {
		return 0, err
	}
	if p, ok := yesProbability(out); ok {
		return p, nil
	}
	return yesNo(out.Response), nil
}

// yesProbability reads P(yes) out of the sampled token's top_logprobs. Ollama
// reports a flat distribution for some reranker GGUFs (spike, 2026-09-11); the
// bool is false there, and the caller falls back to the answer string.
func yesProbability(out generateResponse) (float64, bool) {
	if len(out.Logprobs) == 0 {
		return 0, false
	}
	for _, t := range out.Logprobs[0].TopLogprobs {
		if strings.EqualFold(strings.TrimSpace(t.Token), "yes") {
			return math.Exp(t.Logprob), true
		}
	}
	if strings.EqualFold(strings.TrimSpace(out.Logprobs[0].Token), "yes") {
		return math.Exp(out.Logprobs[0].Logprob), true
	}
	return 0, false
}

func yesNo(response string) float64 {
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(response)), "yes") {
		return 1.0
	}
	return 0.0
}

// post sends one JSON request and decodes the reply. Every error it returns
// names the URL and the model, which is what the operator needs to tell "server
// down" from "model not pulled".
func post(ctx context.Context, url, model string, body, out any) error {
	b, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("ollama %s model %s: encode: %w", url, model, err)
	}
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(b))
	if err != nil {
		return fmt.Errorf("ollama %s model %s: %w", url, model, err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("ollama %s model %s: %w", url, model, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("ollama %s model %s: status %d: %s", url, model, resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("ollama %s model %s: decode: %w", url, model, err)
	}
	return nil
}
