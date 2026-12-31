// Package llamacpp reranks through llama-server's /v1/rerank endpoint. It is
// the local reranker and the default fallback behind jev: one cross-encoder
// pass over the whole candidate set, ~40-70 ms for a small batch on Metal
// (docs/spikes/2026-09-rerank-runtime.md).
package llamacpp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/sloanahrens/history-man/internal/provider"
)

var (
	_ provider.Reranker = (*Reranker)(nil)

	// callTimeout covers the cold call, which pays model load; warm reranks are
	// tens of milliseconds.
	callTimeout = 60 * time.Second
	httpClient  = &http.Client{Timeout: callTimeout}
)

type Reranker struct {
	URL       string
	ModelName string
}

func (r *Reranker) Model() string { return r.ModelName }

type rerankRequest struct {
	Model     string   `json:"model"`
	Query     string   `json:"query"`
	Documents []string `json:"documents"`
}

type rerankResponse struct {
	Results []struct {
		Index          int     `json:"index"`
		RelevanceScore float64 `json:"relevance_score"`
	} `json:"results"`
}

// Rerank returns one score per document, in document order. llama-server
// answers in SCORE order, so the results are re-seated by their index; an
// index outside the document set is an error rather than a silent zero.
func (r *Reranker) Rerank(ctx context.Context, query string, docs []string) ([]float64, error) {
	if len(docs) == 0 {
		return nil, nil
	}
	body, err := json.Marshal(rerankRequest{Model: r.ModelName, Query: query, Documents: docs})
	if err != nil {
		return nil, fmt.Errorf("llamacpp %s model %s: encode: %w", r.URL, r.ModelName, err)
	}
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.URL+"/v1/rerank", bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("llamacpp %s model %s: %w", r.URL, r.ModelName, err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("llamacpp %s model %s: %w", r.URL, r.ModelName, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("llamacpp %s model %s: %w: %s",
			r.URL, r.ModelName, &provider.StatusError{Code: resp.StatusCode}, strings.TrimSpace(string(msg)))
	}
	var out rerankResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("llamacpp %s model %s: decode: %w", r.URL, r.ModelName, err)
	}
	if len(out.Results) != len(docs) {
		return nil, fmt.Errorf("llamacpp %s model %s: got %d results for %d documents",
			r.URL, r.ModelName, len(out.Results), len(docs))
	}
	scores := make([]float64, len(docs))
	seen := make([]bool, len(docs))
	for _, res := range out.Results {
		if res.Index < 0 || res.Index >= len(docs) {
			return nil, fmt.Errorf("llamacpp %s model %s: result index %d out of range for %d documents",
				r.URL, r.ModelName, res.Index, len(docs))
		}
		if seen[res.Index] {
			return nil, fmt.Errorf("llamacpp %s model %s: duplicate result index %d", r.URL, r.ModelName, res.Index)
		}
		seen[res.Index] = true
		scores[res.Index] = res.RelevanceScore
	}
	return scores, nil
}
