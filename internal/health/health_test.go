package health

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sloanahrens/history-man/internal/config"
)

func TestProbeTreatsOnly2xxAsHealthy(t *testing.T) {
	for _, tc := range []struct {
		status int
		ok     bool
	}{{200, true}, {204, true}, {503, false}, {404, false}} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(tc.status)
		}))
		err := Probe(context.Background(), &http.Client{Timeout: time.Second}, srv.URL+"/health")
		srv.Close()
		if (err == nil) != tc.ok {
			t.Fatalf("status %d: err = %v, want healthy=%v", tc.status, err, tc.ok)
		}
	}
}

func TestCheckReportsStableStatus(t *testing.T) {
	var hit string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hit = r.URL.Path }))
	defer srv.Close()
	c := &http.Client{Timeout: time.Second}
	ctx := context.Background()

	if r := Check(ctx, c, config.Provider{Provider: "ollama", URL: srv.URL}); r.Status != OK || hit != "/api/tags" {
		t.Fatalf("ollama: %+v probed %q", r, hit)
	}
	if r := Check(ctx, c, config.Provider{Provider: "llamacpp", URL: srv.URL}); r.Status != OK || hit != "/health" {
		t.Fatalf("llamacpp: %+v probed %q", r, hit)
	}
	if r := Check(ctx, c, config.Provider{Provider: "stub"}); r.Status != Skipped {
		t.Fatalf("stub: %+v, want skipped", r)
	}
	srv.Close()
	r := Check(ctx, c, config.Provider{Provider: "ollama", URL: srv.URL})
	if r.Status != Unreachable || r.Error == "" || r.Hint == "" {
		t.Fatalf("down ollama: %+v", r)
	}
}
