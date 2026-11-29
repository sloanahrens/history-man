package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/sloanahrens/history-man/internal/config"
	"github.com/sloanahrens/history-man/internal/provider"
	"github.com/sloanahrens/history-man/internal/source"
	"github.com/sloanahrens/history-man/internal/status"
	"github.com/sloanahrens/history-man/internal/store"
)

func init() { Register("status", cmdStatus) }

// cmdStatus is the one command with exit 1: unhealthy or stale, including a
// database it cannot reach — that is a health answer, not an execution
// error. Exit 2 is kept for bad arguments and unreadable config.
func cmdStatus(ctx context.Context, args []string, out *Output) error {
	if len(args) > 0 {
		return ExitError{2, fmt.Errorf("unexpected arguments %q", args)}
	}
	cfg, err := config.Load("")
	if err != nil {
		return ExitError{2, err}
	}
	roots, err := cfg.Roots()
	if err != nil {
		return ExitError{2, err}
	}
	e, err := provider.NewEmbedder(cfg.Embed)
	if err != nil {
		return ExitError{2, err}
	}
	in := statusInput(cfg, roots, e.Model(), &http.Client{Timeout: 2 * time.Second})
	openCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if in.Store, err = store.Open(openCtx, cfg.DatabaseURL); err != nil {
		in.Store, in.DBErr = nil, fmt.Errorf("unreachable at %s: %w", redact(cfg.DatabaseURL), err)
	} else {
		defer in.Store.Close()
	}
	rep, err := status.Collect(ctx, in, time.Now())
	if err != nil {
		return ExitError{2, err}
	}
	if out.JSON {
		err = out.Print(rep)
	} else {
		err = printStatus(out.W, rep)
	}
	if err != nil {
		return ExitError{2, err}
	}
	if !rep.Healthy {
		return ExitError{1, errors.New("unhealthy: " + strings.Join(rep.Problems, "; "))}
	}
	return nil
}

// statusInput is the status command's report input, naming the git readers.
func statusInput(cfg config.Config, roots []config.Root, model string, client *http.Client) status.Input {
	in := status.Input{Config: cfg, Roots: roots, Model: model, Client: client}
	for _, src := range sourcesFor(cfg) {
		in.Sources = append(in.Sources, src.Name())
		if gr, ok := src.(source.GitReader); ok && gr.ReadsGit() {
			in.GitSources = append(in.GitSources, src.Name())
		}
	}
	return in
}

func printStatus(w io.Writer, r status.Report) error {
	db := fmt.Sprintf("db %s (schema %d/%d)", r.DB, r.SchemaVersion, r.SchemaLatest)
	models := make([]string, 0, len(r.Embedded))
	for m, n := range r.Embedded {
		models = append(models, fmt.Sprintf("%s=%d", m, n))
	}
	sort.Strings(models)
	index := "no"
	if r.IndexPresent {
		index = "yes"
	}
	rerank := "rerank " + r.Rerank.Status
	if fb := r.RerankFallback; fb != nil {
		rerank = fmt.Sprintf("rerank %s %s   fallback %s %s", r.Rerank.Provider, r.Rerank.Status, fb.Provider, fb.Status)
	}
	fmt.Fprintf(w, "%s   chunks %d   embedded %s   stale-model %d   index %s   embed %s   %s\n",
		db, r.Chunks, strings.Join(models, ","), r.StaleModelChunks, index, r.Embed.Status, rerank)
	if q := r.Queries; q != nil && q.N > 0 {
		callers := make([]string, 0, len(q.ByCaller))
		for c, n := range q.ByCaller {
			if c == "" {
				c = "-"
			}
			callers = append(callers, fmt.Sprintf("%s %d", c, n))
		}
		sort.Strings(callers)
		fmt.Fprintf(w, "queries (1h): %d   p50 %.1fs  p95 %.1fs   degraded %d%%   busy %d   by caller: %s\n",
			q.N, q.P50.Seconds(), q.P95.Seconds(), 100*q.Degraded/q.N, q.Busy, strings.Join(callers, ", "))
	}
	for _, s := range r.Sources {
		last := "never synced"
		if s.LastSync != nil {
			last = fmt.Sprintf("last sync %s (%s ago)", s.LastSync.UTC().Format(time.RFC3339), s.Age)
		}
		mark := ""
		switch {
		case !s.Configured:
			mark = "   (not configured)"
		case s.Failing:
			mark = "   FAILING: " + s.LastError
		case s.Stale:
			mark = "   STALE"
		}
		fmt.Fprintf(w, "%s/%s   docs=%d tombstones=%d fetch_failed=%d   %s%s\n",
			s.Source, s.Rig, s.Documents, s.Tombstones, s.FetchFailed, last, mark)
	}
	if r.DBError != "" {
		fmt.Fprintf(w, "db error: %s\n", r.DBError)
	}
	for _, p := range r.Problems {
		fmt.Fprintf(w, "problem: %s\n", p)
	}
	for _, x := range r.Warnings {
		fmt.Fprintf(w, "warning: %s\n", x)
	}
	return nil
}
