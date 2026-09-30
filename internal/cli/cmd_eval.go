package cli

import (
	"context"
	"flag"
	"fmt"
	"io"

	"github.com/sloanahrens/history-man/internal/eval"
	"github.com/sloanahrens/history-man/internal/query"
)

func init() { Register("eval", cmdEval) }

// cmdEval: hm eval [--golden eval/golden.jsonl] [--k 6]. Exit 0 whatever
// the recall (there is no threshold); 2 when the file is unreadable or
// malformed, or a query fails.
func cmdEval(ctx context.Context, args []string, out *Output) error {
	fs := flag.NewFlagSet("eval", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	golden := fs.String("golden", "eval/golden.jsonl", "golden JSONL file")
	k := fs.Int("k", 6, "recall at this many hits")
	if err := fs.Parse(args); err != nil {
		return ExitError{2, err}
	}
	if fs.NArg() > 0 {
		return ExitError{2, fmt.Errorf("unexpected arguments %q", fs.Args())}
	}
	if *k < 1 {
		return ExitError{2, fmt.Errorf("--k must be at least 1")}
	}
	cases, err := eval.Load(*golden)
	if err != nil {
		return ExitError{2, err}
	}
	if len(cases) == 0 {
		// A mean over nothing would read as a real 0.00.
		return ExitError{2, fmt.Errorf("%s holds no cases", *golden)}
	}
	d, err := loadDeps(ctx)
	if err != nil {
		return err
	}
	defer d.store.Close()
	rr, err := d.reranker()
	if err != nil {
		return err
	}
	res, err := eval.Run(ctx, query.Deps{Store: d.store, Embedder: d.embedder, Reranker: rr, MinScore: d.cfg.MinScore, QueryPrefix: d.cfg.Embed.QueryPrefix}, cases, *k, readChange(d.roots))
	if err != nil {
		return ExitError{2, err}
	}
	if out.JSON {
		return out.Print(res)
	}
	for _, c := range res.Cases {
		mark := "✓"
		if c.Recall < 1 {
			mark = "✗"
		}
		what := c.Query
		if c.Change != "" {
			what = "change " + c.Change
		}
		fmt.Fprintf(out.W, "%s recall=%.2f  %s\n", mark, c.Recall, what)
	}
	for _, typ := range []string{"query", "change"} {
		if tr, ok := res.ByType[typ]; ok {
			fmt.Fprintf(out.W, "%s: mean recall@%d = %.2f (n=%d)\n", typ, res.K, tr.MeanRecall, tr.N)
		}
	}
	_, err = fmt.Fprintf(out.W, "mean recall@%d = %.2f (n=%d)\n", res.K, res.MeanRecall, len(res.Cases))
	return err
}
