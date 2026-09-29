package cli

import (
	"context"
	"fmt"
	"io"
	"net/http"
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
		return ExitError{2, fmt.Errorf("postgres at %s: %w", cfg.DatabaseURL, err)}
	}
	defer s.Close()
	applied, err := s.Migrate(ctx)
	if err != nil {
		return ExitError{2, err}
	}
	if applied == nil {
		applied = []int{}
	}
	report := map[string]any{"postgres": "ready", "migrations_applied": applied, "embed": "ok", "rerank": "ok"}
	c := &http.Client{Timeout: 2 * time.Second}
	if err := probe(ctx, c, cfg.Embed.URL+"/api/tags"); err != nil {
		report["embed"] = fmt.Sprintf("unreachable at %s: %v (brew services start ollama)", cfg.Embed.URL, err)
	}
	if cfg.Rerank.Provider != "stub" {
		if err := probe(ctx, c, cfg.Rerank.URL+"/health"); err != nil {
			report["rerank"] = fmt.Sprintf("unreachable at %s: %v (make rerank-serve; docs/spikes/2026-09-rerank-runtime.md)", cfg.Rerank.URL, err)
		}
	}
	return out.Print(report)
}

// probe GETs url and treats anything but a 2xx as unhealthy — a runtime that
// answers 503 while loading its model is not ready.
func probe(ctx context.Context, c *http.Client, url string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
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
