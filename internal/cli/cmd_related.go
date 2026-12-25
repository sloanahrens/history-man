package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"time"

	"github.com/sloanahrens/history-man/internal/query"
)

func init() { Register("related", cmdRelated) }

// cmdRelated: hm related [--rig r] [--limit n] <bead-id>. An unknown or
// ambiguous bead is exit 2 (bad input); no related work is exit 0 with [].
func cmdRelated(ctx context.Context, args []string, out *Output) error {
	fs := flag.NewFlagSet("related", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	rig := fs.String("rig", "", "the bead's rig, when its id is in more than one")
	limit := fs.Int("limit", 6, "semantic hits to return (dependency neighbours are added after)")
	caller := fs.String("caller", callerDefault(), "who is asking (query_log), default $HM_CALLER")
	deadline := fs.Duration("deadline", interactiveDeadline, "answer within this long; past it, unreranked or exit 3")
	if err := fs.Parse(args); err != nil {
		return ExitError{2, err}
	}
	if fs.NArg() != 1 {
		return ExitError{2, fmt.Errorf("usage: hm related [--rig r] [--limit n] <bead-id>")}
	}
	if *limit < 1 {
		return ExitError{2, fmt.Errorf("--limit must be at least 1")}
	}
	if *deadline <= 0 {
		return ExitError{2, fmt.Errorf("--deadline must be positive")}
	}
	start := time.Now()
	d, err := loadDeps(ctx)
	if err != nil {
		return err
	}
	defer d.store.Close()
	rr, err := d.reranker()
	if err != nil {
		return err
	}
	tr := &query.Trace{}
	hits, err := query.Related(ctx, query.Deps{Store: d.store, Embedder: d.embedder, Reranker: rr, MinScore: d.cfg.MinScore, QueryPrefix: d.cfg.Embed.QueryPrefix,
		Trace: tr, Gate: d.gate(), Deadline: start.Add(*deadline), RerankEstimate: d.rerankEstimate(ctx), DocRigs: d.docRigs()},
		fs.Arg(0), *rig, *limit)
	logQuery(ctx, d.store, "related", *caller, fs.Arg(0), tr, start, len(hits), err)
	if err != nil {
		if errors.Is(err, query.ErrBusy) {
			return ExitError{3, err}
		}
		return ExitError{2, err}
	}
	if out.JSON {
		return out.Print(hits)
	}
	return printHits(out.W, hits, tr)
}
