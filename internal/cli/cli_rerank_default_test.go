package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sloanahrens/history-man/internal/health"
	"github.com/sloanahrens/history-man/internal/model"
	"github.com/sloanahrens/history-man/internal/status"
	"github.com/sloanahrens/history-man/internal/store/testdb"
)

// defaultRerank rewrites the town config so the compiled default reranker
// applies — a block that names only rerank_fallback, which decodeRerank reads
// on Default().Rerank's base — with jev and the fallback pointed at test
// servers instead of TypeSafe and localhost:8012. Nothing leaves the machine.
// The returned counters count rerank requests, not health probes.
func defaultRerank(t *testing.T) (jevCalls, llamaCalls *atomic.Int32) {
	t.Helper()
	jevCalls, llamaCalls = new(atomic.Int32), new(atomic.Int32)
	jevSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		jevCalls.Add(1)
		http.Error(w, "jev must not be reached: there is no key file", http.StatusInternalServerError)
	}))
	t.Cleanup(jevSrv.Close)
	llamaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			w.WriteHeader(http.StatusOK)
			return
		}
		llamaCalls.Add(1)
		var req struct {
			Documents []string `json:"documents"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		// Descending scores in arrival order keep the fused order: every
		// document clears MinScore, so the answer is the pool hm would show.
		results := make([]map[string]any, len(req.Documents))
		for i := range req.Documents {
			results[i] = map[string]any{"index": i, "relevance_score": 1 - float64(i)/100}
		}
		json.NewEncoder(w).Encode(map[string]any{"results": results})
	}))
	t.Cleanup(llamaSrv.Close)

	path := os.Getenv("HM_CONFIG")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var cfg map[string]any
	if err := json.Unmarshal(b, &cfg); err != nil {
		t.Fatal(err)
	}
	cfg["rerank"] = map[string]any{
		"url":             jevSrv.URL,
		"rerank_fallback": map[string]any{"url": llamaSrv.URL},
	}
	if b, err = json.Marshal(cfg); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return jevCalls, llamaCalls
}

// The default is a composite at the CLI boundary too: with no key file hm
// status reports jev key-missing and the llamacpp fallback answering, as a
// warning rather than a problem, and exits 0.
func TestStatusCLIReportsTheDefaultRerankAndItsFallback(t *testing.T) {
	town(t, testdb.DSN(t))
	t.Setenv("XDG_CONFIG_HOME", t.TempDir()) // no gt/jev.env: jev has no key
	jevCalls, _ := defaultRerank(t)
	var r status.Report
	if code, stderr := runJSON(t, &r, "status"); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if r.Rerank.Provider != "jev" || r.Rerank.Status != health.KeyMissing {
		t.Fatalf("rerank %+v; want jev key-missing", r.Rerank)
	}
	if r.RerankFallback == nil || r.RerankFallback.Provider != "llamacpp" || r.RerankFallback.Status != health.OK {
		t.Fatalf("fallback %+v; want llamacpp ok", r.RerankFallback)
	}
	if warns := strings.Join(r.Warnings, "\n"); !strings.Contains(warns, "rerank jev has no usable key") {
		t.Fatalf("warnings %q; want the jev key warning", r.Warnings)
	}
	if n := jevCalls.Load(); n != 0 {
		t.Fatalf("status sent %d requests to jev", n)
	}
}

// And a query under that default answers from the fallback: the jev call
// fails on the missing key before any request, llamacpp scores the pool, and
// the query is exit 0 with the expected hit first.
func TestQueryCLIReranksWithTheFallbackWhenJevHasNoKey(t *testing.T) {
	seeded(t)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir()) // no gt/jev.env: jev has no key
	jevCalls, llamaCalls := defaultRerank(t)
	var hits []model.Hit
	code, stderr := runJSON(t, &hits, "query", "dolt", "hang")
	if code != 0 || len(hits) == 0 || hits[0].ID != "gt-1" {
		t.Fatalf("exit %d hits %+v: %s", code, hits, stderr)
	}
	if n := llamaCalls.Load(); n == 0 {
		t.Fatal("the fallback never scored the pool")
	}
	if n := jevCalls.Load(); n != 0 {
		t.Fatalf("a keyless jev call still sent %d requests", n)
	}
}
