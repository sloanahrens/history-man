package cli

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/sloanahrens/history-man/internal/store"
	hmsync "github.com/sloanahrens/history-man/internal/sync"
)

func init() { Register("sync", cmdSync) }

func cmdSync(ctx context.Context, args []string, out *Output) error {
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
	release, skipped, err := syncLock(ctx, d, out)
	if err != nil || skipped {
		return err
	}
	defer release()
	deps := hmsync.Deps{Store: d.store, Embedder: d.embedder, Sources: d.sources, Roots: d.roots, Log: os.Stderr}
	if *budget > 0 {
		deps.Deadline = start.Add(*budget)
	}
	rep, runErr := hmsync.Run(ctx, deps, hmsync.Options{Rig: *rig, Source: *src})
	// The report is printed even when the run failed, so a caller sees which
	// rigs got through before the exit code says the run as a whole did not.
	if err := printSync(out, rep); err != nil {
		return ExitError{2, err}
	}
	if runErr != nil {
		return ExitError{2, runErr}
	}
	return nil
}

// syncLock takes the lock sync and reindex share. When another holds it,
// the run is skipped: it prints why and succeeds, since the other run is
// doing this one's work.
func syncLock(ctx context.Context, d *deps, out *Output) (release func(), skipped bool, err error) {
	release, ok, err := d.store.TryLock(ctx, store.SyncLock)
	if err != nil {
		return nil, false, ExitError{2, fmt.Errorf("sync lock: %w", err)}
	}
	if ok {
		return release, false, nil
	}
	const why = "another hm sync or reindex is running"
	if out.JSON {
		return nil, true, out.Print(map[string]string{"skipped": why})
	}
	_, err = fmt.Fprintln(out.W, "skipped: "+why)
	return nil, true, err
}

func printSync(out *Output, rep hmsync.Report) error {
	if out.JSON {
		return out.Print(rep)
	}
	for _, r := range rep.Rigs {
		status := "ok"
		if r.Err != "" {
			status = "ERR " + r.Err
		}
		fmt.Fprintf(out.W, "%-6s %-10s listed=%d fetched=%d changed=%d tombstoned=%d fetch_failed=%d %s\n",
			r.Source, r.Rig, r.Listed, r.Fetched, r.Changed, r.Tombstoned, r.FetchFailed, status)
	}
	budget := ""
	if rep.BudgetReached {
		budget = " budget_reached (the next run continues)"
	}
	_, err := fmt.Fprintf(out.W, "embedded=%d embed_failed=%d%s\n", rep.Embedded, rep.EmbedFailed, budget)
	return err
}
