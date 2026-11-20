// Package provider is the model seam. Nothing above it knows which backend
// is loaded; backends register themselves by config name.
package provider

import (
	"context"
	"errors"
	"fmt"

	"github.com/sloanahrens/history-man/internal/config"
	"github.com/sloanahrens/history-man/internal/provider/stub"
)

type Embedder interface {
	Embed(ctx context.Context, texts []string) ([][]float32, error)
	Model() string
	Dim() int
}

type Reranker interface {
	Rerank(ctx context.Context, query string, docs []string) ([]float64, error)
	Model() string
}

// Redactor is optionally implemented by a Reranker that rewrites the text it
// sends: the hosted jev client with scrubbing on. The query path applies it to
// a passage before it cuts the passage to its window, so a secret that crosses
// the cut is rewritten whole instead of leaving as a prefix no rule matches.
type Redactor interface {
	// Redact returns text as the reranker will send it: secrets replaced with
	// scrubbing on, the text unchanged with it off.
	Redact(text string) string
}

// ErrNoKey is wrapped by the error a hosted provider returns when it has no
// API key to send, so a caller can tell "no key" from a failed request.
var ErrNoKey = errors.New("no api key")

// ErrDailyCap is wrapped by the error the hosted reranker (jev) returns when
// its own spend today has reached the daily cap and it refuses to post, so a
// caller can tell the cap apart from a failed request. The fallback reranker
// reads it to class the refusal (internal/provider/fallback, hm-abs).
var ErrDailyCap = errors.New("daily spend cap reached")

// StatusError is a non-2xx answer from a model runtime. Providers wrap it with
// %w so a caller can tell a server fault from a client one without parsing
// error text.
type StatusError struct{ Code int }

func (e *StatusError) Error() string { return fmt.Sprintf("status %d", e.Code) }

type Generator interface {
	Generate(ctx context.Context, prompt string) (string, error)
}

var (
	embedders = map[string]func(config.Provider) (Embedder, error){}
	rerankers = map[string]func(config.Provider) (Reranker, error){}
)

func RegisterEmbedder(name string, f func(config.Provider) (Embedder, error)) { embedders[name] = f }
func RegisterReranker(name string, f func(config.Provider) (Reranker, error)) { rerankers[name] = f }

func init() {
	RegisterEmbedder("stub", func(p config.Provider) (Embedder, error) {
		d := p.Dim
		if d == 0 {
			d = 64
		}
		return stub.Embedder{Dimension: d, ModelName: "stub"}, nil
	})
	RegisterReranker("stub", func(config.Provider) (Reranker, error) { return stub.Reranker{}, nil })
}

func NewEmbedder(p config.Provider) (Embedder, error) {
	f, ok := embedders[p.Provider]
	if !ok {
		return nil, fmt.Errorf("unknown embed provider %q", p.Provider)
	}
	return f(p)
}

func NewReranker(p config.Provider) (Reranker, error) {
	f, ok := rerankers[p.Provider]
	if !ok {
		return nil, fmt.Errorf("unknown rerank provider %q", p.Provider)
	}
	return f(p)
}
