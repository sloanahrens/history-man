package cli

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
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
