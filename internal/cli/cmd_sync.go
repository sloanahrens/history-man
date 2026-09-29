package cli

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"

	hmsync "github.com/sloanahrens/history-man/internal/sync"
)

func init() { Register("sync", cmdSync) }

func cmdSync(ctx context.Context, args []string, out *Output) error {
	fs := flag.NewFlagSet("sync", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	rig := fs.String("rig", "", "only this rig")
	src := fs.String("source", "", "only this source (beads|docs)")
	if err := fs.Parse(args); err != nil {
		return ExitError{2, err}
	}
	if fs.NArg() > 0 {
		return ExitError{2, fmt.Errorf("unexpected arguments %q", fs.Args())}
	}
	d, err := loadDeps(ctx)
	if err != nil {
		return err
	}
	defer d.store.Close()
	rep, runErr := hmsync.Run(ctx, hmsync.Deps{Store: d.store, Embedder: d.embedder, Sources: d.sources, Roots: d.roots, Log: os.Stderr},
		hmsync.Options{Rig: *rig, Source: *src})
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
	_, err := fmt.Fprintf(out.W, "embedded=%d embed_failed=%d\n", rep.Embedded, rep.EmbedFailed)
	return err
}
