package health

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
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

func writeKey(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	if err := os.MkdirAll(filepath.Join(dir, "gt"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "gt", "jev.env"), []byte("JEV_API_KEY=sk-secret-1234\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestCheckRerankShowsPrimaryAndFallbackRows(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer srv.Close()
	c := &http.Client{Timeout: time.Second}
	cfg := config.Provider{Provider: config.JevLlamacpp, Model: "jev-1.13.0",
		RerankFallback: &config.Provider{Provider: "llamacpp", Model: "m", URL: srv.URL}}

	t.Run("key present", func(t *testing.T) {
		writeKey(t)
		p, f := CheckRerank(context.Background(), c, cfg)
		if p.Provider != "jev" || p.Status != OK || f == nil || f.Provider != "llamacpp" || f.Status != OK {
			t.Fatalf("primary %+v fallback %+v", p, f)
		}
		if p.Error != "" || strings.Contains(p.Hint, "sk-secret") {
			t.Fatalf("primary row leaks or errs: %+v", p)
		}
	})
	t.Run("key missing is key-missing, not unreachable", func(t *testing.T) {
		t.Setenv("XDG_CONFIG_HOME", t.TempDir())
		p, f := CheckRerank(context.Background(), c, cfg)
		if p.Status != KeyMissing || p.Error == "" || f == nil || f.Status != OK {
			t.Fatalf("primary %+v fallback %+v", p, f)
		}
	})
	t.Run("fallback down", func(t *testing.T) {
		writeKey(t)
		dead := httptest.NewServer(http.NotFoundHandler())
		dead.Close()
		cfg := cfg
		cfg.RerankFallback = &config.Provider{Provider: "llamacpp", Model: "m", URL: dead.URL}
		p, f := CheckRerank(context.Background(), c, cfg)
		if p.Status != OK || f == nil || f.Status != Unreachable || f.Hint == "" {
			t.Fatalf("primary %+v fallback %+v", p, f)
		}
	})
}

func TestCheckRerankOfASingleProviderHasNoFallbackRow(t *testing.T) {
	p, f := CheckRerank(context.Background(), &http.Client{Timeout: time.Second}, config.Provider{Provider: "stub"})
	if p.Status != Skipped || f != nil {
		t.Fatalf("primary %+v fallback %+v", p, f)
	}
}
