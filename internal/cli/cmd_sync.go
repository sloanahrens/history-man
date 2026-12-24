package cli

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/sloanahrens/history-man/internal/gate"
	"github.com/sloanahrens/history-man/internal/store"
	hmsync "github.com/sloanahrens/history-man/internal/sync"
)

func init() { Register("sync", cmdSync) }

func cmdSync(ctx context.Context, args []string, out *Output) (err error) {
	// Read the summary path first so every early return, even a usage error, writes a failed line.
	summaryFile := os.Getenv("HM_SUMMARY_FILE")
	wrote := false
	defer func() {
		if err != nil && !wrote {
			writeSyncSummary(os.Stderr, summaryFile, syncFailedSummaryLine)
		}
	}()
	fs := flag.NewFlagSet("sync", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	rig := fs.String("rig", "", "only this rig")
	src := fs.String("source", "", "only this source")
	budget := fs.Duration("budget", 0, "stop taking on work after this long (e.g. 9m); the next run continues")
	if err := fs.Parse(args); err != nil {
		return ExitError{2, err}
	}
	if fs.NArg() > 0 {
		return ExitError{2, fmt.Errorf("unexpected arguments %q", fs.Args())}
	}
	budgetSet := false
	fs.Visit(func(f *flag.Flag) { budgetSet = budgetSet || f.Name == "budget" })
	if budgetSet && *budget <= 0 {
		return ExitError{2, fmt.Errorf("--budget must be positive")}
	}
	start := time.Now()
	d, err := loadDeps(ctx)
	if err != nil {
		return err
	}
	defer d.store.Close()
	release, held, err := d.store.TryLock(ctx, store.SyncLock)
	if err != nil {
		return ExitError{2, fmt.Errorf("sync lock: %w", err)}
	}
	if !held {
		// Another run is doing this one's work: say so in the usual report
		// shape and succeed.
		rep := hmsync.Report{Rigs: []hmsync.RigReport{}, Skipped: "another hm sync or reindex is running"}
		writeSyncSummary(os.Stderr, summaryFile, "hm-sync summary: skipped")
		wrote = true
		return printSync(out, rep)
	}
	defer release()
	deps := hmsync.Deps{Store: d.store, Embedder: d.embedder, Sources: d.sources, Roots: d.roots, Log: os.Stderr,
		Gate: gate.NewPG(d.store.Pool(), d.cfg.Gate.Slots)}
	if *budget > 0 {
		deps.Deadline = start.Add(*budget)
	}
	rep, runErr := hmsync.Run(ctx, deps, hmsync.Options{Rig: *rig, Source: *src})
	model := d.embedder.Model()
	wrote = writeSyncRunSummary(ctx, os.Stderr, summaryFile, rep, func(ctx context.Context) (int, error) {
		return d.store.StaleChunks(ctx, model)
	})
	// The report is printed even when the run failed, so a caller sees which
	// rigs got through before the exit code says the run as a whole did not.
	if err := printSync(out, rep); err != nil {
		return ExitError{2, err}
	}
	if runErr != nil {
		return ExitError{2, runErr}
	}
	if n, err := d.store.PurgeQueryLog(ctx, time.Now().Add(-30*24*time.Hour)); err != nil {
		fmt.Fprintf(os.Stderr, "hm sync: purge query_log: %v\n", err)
	} else if n > 0 {
		fmt.Fprintf(os.Stderr, "hm sync: purged %d query_log rows older than 30 days\n", n)
	}
	return nil
}

// syncFailedSummaryLine is the record a run leaves when it fails before the
// sync starts. Every count is unknown, never zero.
const syncFailedSummaryLine = "hm-sync summary: failed changed=unknown embedded=unknown embed_failed=unknown old=unknown reused=unknown pending=unknown"

// syncSummaryLine is the one line a run record ends with. pendingErr means
// the pending count could not be read, which the line says as unknown.
func syncSummaryLine(rep hmsync.Report, pending int, pendingErr error) string {
	p := "unknown"
	if pendingErr == nil {
		p = fmt.Sprint(pending)
	}
	line := fmt.Sprintf("hm-sync summary: changed=%d embedded=%d embed_failed=%d old=%d reused=%d pending=%s",
		rep.Changed, rep.Embedded, rep.EmbedFailed, rep.ChunksOld, rep.ChunksReused, p)
	if rep.BudgetReached {
		line += " budget_reached"
	}
	return line
}

// writeSyncRunSummary reads the pending count and writes the run's summary
// line, reporting whether a summary path was given.
func writeSyncRunSummary(ctx context.Context, logw io.Writer, path string, rep hmsync.Report, count func(context.Context) (int, error)) bool {
	if path == "" {
		return false
	}
	pending, pendingErr := count(ctx)
	writeSyncSummary(logw, path, syncSummaryLine(rep, pending, pendingErr))
	return true
}

// writeSyncSummary writes the summary line when HM_SUMMARY_FILE named a path.
// A write that fails is logged to logw and does not change the run's exit code.
func writeSyncSummary(logw io.Writer, path, line string) {
	if path != "" {
		if err := os.WriteFile(path, []byte(line+"\n"), 0o644); err != nil {
			fmt.Fprintf(logw, "hm sync: write summary: %v\n", err)
		}
	}
}

func printSync(out *Output, rep hmsync.Report) error {
	if out.JSON {
		return out.Print(rep)
	}
	for _, r := range rep.Rigs {
		status := "ok"
		switch {
		case r.Skipped != "":
			status = "skipped: " + r.Skipped
		case r.Err != "":
			status = "ERR " + r.Err
		}
		fmt.Fprintf(out.W, "%-6s %-10s listed=%d fetched=%d changed=%d tombstoned=%d fetch_failed=%d %s\n",
			r.Source, r.Rig, r.Listed, r.Fetched, r.Changed, r.Tombstoned, r.FetchFailed, status)
	}
	if rep.Skipped != "" {
		_, err := fmt.Fprintln(out.W, "skipped: "+rep.Skipped)
		return err
	}
	budget := ""
	if rep.BudgetReached {
		budget = " budget_reached (the next run continues)"
	}
	_, err := fmt.Fprintf(out.W, "embedded=%d embed_failed=%d%s\n", rep.Embedded, rep.EmbedFailed, budget)
	return err
}
