package cli

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"time"

	"github.com/sloanahrens/history-man/internal/compose"
	"github.com/sloanahrens/history-man/internal/config"
	"github.com/sloanahrens/history-man/internal/store"
)

func init() {
	Register("up", cmdUp)
	Register("down", func(ctx context.Context, args []string, out *Output) error {
		if err := compose.Down(ctx, os.Stderr); err != nil {
			return ExitError{2, fmt.Errorf("docker compose stop: %w", err)}
		}
		return out.Print(map[string]string{"status": "stopped"})
	})
}

// cmdUp starts Postgres, migrates it, and reports whether the model runtimes
// answer. The runtimes are native host services hm never starts, so their
// absence is reported, not an error.
func cmdUp(ctx context.Context, args []string, out *Output) error {
	cfg, err := config.Load("")
	if err != nil {
		return ExitError{2, err}
	}
	if err := compose.Up(ctx, os.Stderr); err != nil {
		return ExitError{2, fmt.Errorf("docker compose up: %w", err)}
	}
	s, err := store.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return ExitError{2, fmt.Errorf("postgres at %s: %w", redact(cfg.DatabaseURL), err)}
	}
	defer s.Close()
	applied, err := s.Migrate(ctx)
	if err != nil {
		return ExitError{2, err}
	}
	if applied == nil {
		applied = []int{}
	}
	c := &http.Client{Timeout: 2 * time.Second}
	return out.Print(map[string]any{
		"postgres":           "ready",
		"migrations_applied": applied,
		"embed":              checkRuntime(ctx, c, cfg.Embed),
		"rerank":             checkRuntime(ctx, c, cfg.Rerank),
	})
}

// Runtime is one model runtime's health in `hm up` output. Status is the
// stable field for machines: ok, unreachable, or skipped (stub provider,
// nothing to reach).
type Runtime struct {
	Status   string `json:"status"`
	Provider string `json:"provider"`
	URL      string `json:"url,omitempty"`
	Error    string `json:"error,omitempty"`
	Hint     string `json:"hint,omitempty"`
}

// healthPaths maps a provider to the endpoint that answers 2xx once it can
// serve, and the hint for starting it.
var healthPaths = map[string]struct{ path, hint string }{
	"ollama":   {"/api/tags", "brew services start ollama"},
	"llamacpp": {"/health", "make rerank-serve; see docs/spikes/2026-09-rerank-runtime.md"},
}

func checkRuntime(ctx context.Context, c *http.Client, p config.Provider) Runtime {
	r := Runtime{Provider: p.Provider, URL: p.URL}
	h, ok := healthPaths[p.Provider]
	if !ok {
		r.Status, r.URL = "skipped", ""
		return r
	}
	if err := probe(ctx, c, p.URL+h.path); err != nil {
		r.Status, r.Error, r.Hint = "unreachable", err.Error(), h.hint
		return r
	}
	r.Status = "ok"
	return r
}

// redact hides the password in a DSN before it reaches stderr or a log.
func redact(dsn string) string {
	u, err := url.Parse(dsn)
	if err != nil {
		return "<unparseable database_url>"
	}
	return u.Redacted()
}

// probe GETs url and treats anything but a 2xx as unhealthy — a runtime that
// answers 503 while loading its model is not ready.
func probe(ctx context.Context, c *http.Client, target string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return err
	}
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, resp.Body)
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return nil
}
