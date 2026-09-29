package cli

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sloanahrens/history-man/internal/config"
)

func TestUpAndDownAreRegistered(t *testing.T) {
	for _, name := range []string{"up", "down"} {
		if _, ok := commands[name]; !ok {
			t.Fatalf("command %q not registered", name)
		}
	}
}

func TestProbeTreatsOnly2xxAsHealthy(t *testing.T) {
	for _, tc := range []struct {
		status int
		ok     bool
	}{{200, true}, {204, true}, {503, false}, {404, false}} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(tc.status)
		}))
		err := probe(context.Background(), &http.Client{Timeout: time.Second}, srv.URL+"/health")
		srv.Close()
		if (err == nil) != tc.ok {
			t.Fatalf("status %d: err = %v, want healthy=%v", tc.status, err, tc.ok)
		}
	}
}

func TestProbeReportsAnUnreachableRuntime(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close()
	if err := probe(context.Background(), &http.Client{Timeout: time.Second}, url); err == nil {
		t.Fatal("probe of a closed server succeeded")
	}
}

func TestCheckRuntimeReportsStableStatus(t *testing.T) {
	var hit string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hit = r.URL.Path }))
	defer srv.Close()
	c := &http.Client{Timeout: time.Second}
	ctx := context.Background()

	if r := checkRuntime(ctx, c, config.Provider{Provider: "ollama", URL: srv.URL}); r.Status != "ok" || hit != "/api/tags" {
		t.Fatalf("ollama: %+v probed %q", r, hit)
	}
	if r := checkRuntime(ctx, c, config.Provider{Provider: "llamacpp", URL: srv.URL}); r.Status != "ok" || hit != "/health" {
		t.Fatalf("llamacpp: %+v probed %q", r, hit)
	}
	if r := checkRuntime(ctx, c, config.Provider{Provider: "stub"}); r.Status != "skipped" {
		t.Fatalf("stub: %+v, want skipped", r)
	}
	srv.Close()
	r := checkRuntime(ctx, c, config.Provider{Provider: "ollama", URL: srv.URL})
	if r.Status != "unreachable" || r.Error == "" || r.Hint == "" {
		t.Fatalf("down ollama: %+v", r)
	}
}

func TestRedactHidesThePassword(t *testing.T) {
	got := redact("postgres://hm:s3cret@localhost:5433/hm")
	if strings.Contains(got, "s3cret") || !strings.Contains(got, "localhost:5433") {
		t.Fatalf("redact = %q", got)
	}
}
