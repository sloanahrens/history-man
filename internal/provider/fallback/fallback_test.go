package fallback_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sloanahrens/history-man/internal/provider"
	"github.com/sloanahrens/history-man/internal/provider/fallback"
	"github.com/sloanahrens/history-man/internal/provider/jev"
	"github.com/sloanahrens/history-man/internal/provider/llamacpp"
)

const testKey = "sk-test-0123456789"

var docs = []string{"alpha", "beta", "gamma"}

// hang holds a request open until its client gives up. The body is read
// first: the server only notices a client that disconnects once the request
// body is consumed, and an unread one would hold the test's server open.
func hang(r *http.Request) {
	io.Copy(io.Discard, r.Body)
	select {
	case <-r.Context().Done():
	case <-time.After(10 * time.Second):
	}
}

// llamaServer answers /v1/rerank with 0.9, 0.5, 0.1 for the three docs.
func llamaServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"results": []map[string]any{
			{"index": 0, "relevance_score": 0.9},
			{"index": 1, "relevance_score": 0.5},
			{"index": 2, "relevance_score": 0.1},
		}})
	}))
	t.Cleanup(srv.Close)
	return srv
}

// jevServer answers every Noul question with 0.2 + n/10, so jev's scores
// (0.3, 0.4, 0.5) differ from llamacpp's.
func jevServer(t *testing.T, handler http.HandlerFunc) *httptest.Server {
	t.Helper()
	if handler == nil {
		handler = func(w http.ResponseWriter, r *http.Request) {
			var req struct {
				Questions map[string]any `json:"questions"`
			}
			json.NewDecoder(r.Body).Decode(&req)
			answers := map[string]any{}
			for id := range req.Questions {
				n, _ := strconv.Atoi(id)
				answers[id] = map[string]any{"type": "noul", "noul": float64(n+2) / 10}
			}
			json.NewEncoder(w).Encode(map[string]any{"answers": answers})
		}
	}
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return srv
}

// build is a fallback reranker over a jev client at jevURL and a llamacpp one
// at the llama server; withKey says whether the jev key file exists. The log
// is returned for assertions.
func build(t *testing.T, jevURL string, withKey bool) (*fallback.Reranker, *strings.Builder) {
	t.Helper()
	dir := t.TempDir()
	keyFile := filepath.Join(dir, "jev.env")
	if withKey {
		if err := os.WriteFile(keyFile, []byte("JEV_API_KEY="+testKey+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	log := &strings.Builder{}
	return &fallback.Reranker{
		Primary: &jev.Reranker{
			URL: jevURL, ModelName: "jev-1.13.0", KeyPaths: []string{keyFile},
			LedgerPath: filepath.Join(dir, "usage.jsonl"), Warnings: log,
			HTTPClient: &http.Client{Timeout: 200 * time.Millisecond},
		},
		Secondary:     &llamacpp.Reranker{URL: llamaServer(t).URL, ModelName: "qwen3-reranker-0.6b"},
		PrimaryName:   "jev",
		SecondaryName: "llamacpp",
		Log:           log,
	}, log
}

func equal(a, b []float64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestJevAnswersWhenItCan(t *testing.T) {
	rr, log := build(t, jevServer(t, nil).URL, true)
	got, err := rr.Rerank(context.Background(), "q", docs)
	if err != nil {
		t.Fatal(err)
	}
	if want := []float64{0.3, 0.4, 0.5}; !equal(got, want) {
		t.Fatalf("scores %v, want jev's %v", got, want)
	}
	if rr.Model() != "jev-1.13.0" || rr.Answered() != "jev" {
		t.Fatalf("answered by %q model %q, want jev jev-1.13.0", rr.Answered(), rr.Model())
	}
	if log.Len() != 0 {
		t.Fatalf("log written for a clean call: %q", log.String())
	}
}

func TestEachFailureClassReturnsTheFallbacksScores(t *testing.T) {
	refused := httptest.NewServer(http.NotFoundHandler())
	refusedURL := refused.URL
	refused.Close() // nothing listens there now

	for name, tc := range map[string]struct {
		url     func(t *testing.T) string
		withKey bool
		class   string
	}{
		"no key":             {func(t *testing.T) string { return jevServer(t, nil).URL }, false, "no-key"},
		"connection refused": {func(*testing.T) string { return refusedURL }, true, "connection-refused"},
		"http 500": {func(t *testing.T) string {
			return jevServer(t, func(w http.ResponseWriter, r *http.Request) {
				http.Error(w, `{"message":"overloaded"}`, http.StatusInternalServerError)
			}).URL
		}, true, "http-5xx"},
		"http 401": {func(t *testing.T) string {
			return jevServer(t, func(w http.ResponseWriter, r *http.Request) {
				http.Error(w, `{"message":"bad key"}`, http.StatusUnauthorized)
			}).URL
		}, true, "http-4xx"},
		"timeout": {func(t *testing.T) string {
			return jevServer(t, func(w http.ResponseWriter, r *http.Request) {
				hang(r)
			}).URL
		}, true, "timeout"},
	} {
		t.Run(name, func(t *testing.T) {
			rr, log := build(t, tc.url(t), tc.withKey)
			got, err := rr.Rerank(context.Background(), "q", docs)
			if err != nil {
				t.Fatalf("a primary failure failed the query: %v", err)
			}
			if want := []float64{0.9, 0.5, 0.1}; !equal(got, want) {
				t.Fatalf("scores %v, want llamacpp's %v", got, want)
			}
			if rr.Answered() != "llamacpp" || rr.Model() != "qwen3-reranker-0.6b" {
				t.Fatalf("answered by %q model %q, want llamacpp", rr.Answered(), rr.Model())
			}
			lines := strings.Split(strings.TrimSpace(log.String()), "\n")
			if len(lines) != 1 || !strings.Contains(lines[0], "jev failed ("+tc.class+")") ||
				!strings.Contains(lines[0], "ms") || !strings.Contains(lines[0], "llamacpp") {
				t.Fatalf("log = %q, want one line naming provider jev, class %s, elapsed and the fallback", log.String(), tc.class)
			}
			if strings.Contains(log.String(), testKey) {
				t.Fatal("the key reached the log")
			}
		})
	}
}

// dailyCapPrimary fails every call with the error the hosted jev client
// returns once its spend today reaches the cap, so the class the fallback
// logs can be driven without a ledger or a server.
type dailyCapPrimary struct{}

func (dailyCapPrimary) Rerank(context.Context, string, []string) ([]float64, error) {
	return nil, fmt.Errorf("jev: spent $0.60 of $0.50 today: %w", provider.ErrDailyCap)
}

func (dailyCapPrimary) Model() string { return "jev-1.13.0" }

func TestDailyCapIsNamedAndFallsBack(t *testing.T) {
	for name, err := range map[string]error{
		"wrapped": fmt.Errorf("jev: spent $0.60 of $0.50 today: %w", provider.ErrDailyCap),
		"bare":    provider.ErrDailyCap,
	} {
		if got := fallback.Class(err); got != "daily-cap" {
			t.Fatalf("%s: Class(%v) = %q, want daily-cap", name, err, got)
		}
	}

	log := &strings.Builder{}
	rr := &fallback.Reranker{
		Primary:       dailyCapPrimary{},
		Secondary:     &llamacpp.Reranker{URL: llamaServer(t).URL, ModelName: "qwen3-reranker-0.6b"},
		PrimaryName:   "jev",
		SecondaryName: "llamacpp",
		Log:           log,
	}
	got, err := rr.Rerank(context.Background(), "q", docs)
	if err != nil {
		t.Fatalf("a primary daily-cap refusal failed the query: %v", err)
	}
	if want := []float64{0.9, 0.5, 0.1}; !equal(got, want) {
		t.Fatalf("scores %v, want llamacpp's %v", got, want)
	}
	if rr.Answered() != "llamacpp" {
		t.Fatalf("answered by %q, want llamacpp", rr.Answered())
	}
	lines := strings.Split(strings.TrimSpace(log.String()), "\n")
	if len(lines) != 1 || !strings.Contains(lines[0], "jev failed (daily-cap)") ||
		!strings.Contains(lines[0], "answering from llamacpp") {
		t.Fatalf("log = %q, want one line naming jev, class daily-cap and the fallback", log.String())
	}
}

func TestModelFollowsTheLastAnswer(t *testing.T) {
	failing := true
	srv := jevServer(t, func(w http.ResponseWriter, r *http.Request) {
		if failing {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		var req struct {
			Questions map[string]any `json:"questions"`
		}
		json.NewDecoder(r.Body).Decode(&req)
		answers := map[string]any{}
		for id := range req.Questions {
			answers[id] = map[string]any{"type": "noul", "noul": 0.5}
		}
		json.NewEncoder(w).Encode(map[string]any{"answers": answers})
	})
	rr, _ := build(t, srv.URL, true)
	if _, err := rr.Rerank(context.Background(), "q", docs); err != nil || rr.Answered() != "llamacpp" {
		t.Fatalf("first call: err %v answered %q", err, rr.Answered())
	}
	failing = false
	if _, err := rr.Rerank(context.Background(), "q", docs); err != nil || rr.Answered() != "jev" || rr.Model() != "jev-1.13.0" {
		t.Fatalf("second call: err %v answered %q model %q", err, rr.Answered(), rr.Model())
	}
}

// Counts counts every answer per provider, not just the last: one fallback
// followed by primary answers still has to read as a run the primary did not
// carry alone.
func TestCountsCountEveryAnswer(t *testing.T) {
	failing := true
	srv := jevServer(t, func(w http.ResponseWriter, r *http.Request) {
		if failing {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		var req struct {
			Questions map[string]any `json:"questions"`
		}
		json.NewDecoder(r.Body).Decode(&req)
		answers := map[string]any{}
		for id := range req.Questions {
			answers[id] = map[string]any{"type": "noul", "noul": 0.5}
		}
		json.NewEncoder(w).Encode(map[string]any{"answers": answers})
	})
	rr, _ := build(t, srv.URL, true)
	call := func() {
		t.Helper()
		if _, err := rr.Rerank(context.Background(), "q", docs); err != nil {
			t.Fatal(err)
		}
	}
	call()
	failing = false
	call()
	call()
	if p, s := rr.Counts(); p != 2 || s != 1 {
		t.Fatalf("counts (%d, %d), want (2, 1): the fallback's one answer must survive the primary's later ones", p, s)
	}
	if rr.Answered() != "jev" {
		t.Fatalf("answered by %q, want the last call's jev", rr.Answered())
	}
}

func TestBothFailingReturnsAnErrorNamingBoth(t *testing.T) {
	rr, _ := build(t, jevServer(t, nil).URL, false)
	rr.Secondary = &llamacpp.Reranker{URL: "http://127.0.0.1:1", ModelName: "m"}
	_, err := rr.Rerank(context.Background(), "q", docs)
	if err == nil || !strings.Contains(err.Error(), "JEV_API_KEY") || !strings.Contains(err.Error(), "fallback llamacpp") {
		t.Fatalf("error %v, want both failures named", err)
	}
}

// A caller whose own deadline has passed gets the primary's error rather than
// a fallback call that has no time left either.
func TestCallerDeadlineIsNotFallenBackFrom(t *testing.T) {
	rr, log := build(t, jevServer(t, func(w http.ResponseWriter, r *http.Request) {
		hang(r)
	}).URL, true)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := rr.Rerank(ctx, "q", docs); err == nil {
		t.Fatal("want the primary's error once the caller's deadline passed")
	}
	if log.Len() != 0 || rr.Answered() != "jev" {
		t.Fatalf("fell back after the caller gave up: log %q answered %q", log.String(), rr.Answered())
	}
}

// Redact has to reach the hosted primary through the wrapper: the query path
// asks the reranker it holds, and under the default jev+llamacpp block that is
// this one. Without the forward the query path would cut a passage before the
// primary scrubbed it, and the cut could split a secret.
func TestRedactForwardsToThePrimary(t *testing.T) {
	const text = "Authorization: Bearer abc123def456ghi"
	hosted := &fallback.Reranker{
		Primary:   &jev.Reranker{Scrub: true},
		Secondary: &llamacpp.Reranker{URL: llamaServer(t).URL},
	}
	red, ok := any(hosted).(provider.Redactor)
	if !ok {
		t.Fatal("the fallback is not a provider.Redactor: a hosted primary's scrub would never reach the query path")
	}
	if got, want := red.Redact(text), "Authorization: [redacted]"; got != want {
		t.Fatalf("Redact(%q) = %q, want %q", text, got, want)
	}
	local, ok := any(&fallback.Reranker{Primary: &llamacpp.Reranker{}}).(provider.Redactor)
	if !ok {
		t.Fatal("the fallback is not a provider.Redactor with a local primary")
	}
	if got := local.Redact(text); got != text {
		t.Fatalf("Redact(%q) = %q over a local primary, want it untouched", text, got)
	}
}
