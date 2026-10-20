package cli

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"time"

	"github.com/sloanahrens/history-man/internal/compose"
	"github.com/sloanahrens/history-man/internal/config"
	"github.com/sloanahrens/history-man/internal/health"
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
	rerank, rerankFallback := health.CheckRerank(ctx, c, cfg.Rerank)
	res := map[string]any{
		"postgres":           "ready",
		"migrations_applied": applied,
		"embed":              health.Check(ctx, c, cfg.Embed),
		"rerank":             rerank,
	}
	if rerankFallback != nil {
		res["rerank_fallback"] = rerankFallback
	}
	return out.Print(res)
}

// redact hides the password in a DSN before it reaches stderr or a log.
func redact(dsn string) string {
	u, err := url.Parse(dsn)
	if err != nil {
		return "<unparseable database_url>"
	}
	return u.Redacted()
}
