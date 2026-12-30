package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	builtin "github.com/sloanahrens/history-man/eval"
	"github.com/sloanahrens/history-man/internal/config"
	"github.com/sloanahrens/history-man/internal/eval"
	"github.com/sloanahrens/history-man/internal/provider"
	"github.com/sloanahrens/history-man/internal/source/beads"
	"github.com/sloanahrens/history-man/internal/store"
)

func init() { Register("eval", cmdEval) }

// cmdEval: hm eval [--golden eval/golden.jsonl | --builtin] [--k 6] [--baseline bd] [--record file] [--margin 0.03].
// --builtin scores the golden cases embedded in the binary. --baseline bd
// scores the query cases through keyword `bd search` instead of hm (see
// eval.Baseline). --record appends one JSON line about the run to the file
// (see evalRecord), and holds the sync lock for the run.
//
// Exit codes: 0 scored (with --record, not dropped or mixed); 1 a --record run
// dropped below its baseline minus --margin or mixed by the fallback reranker,
// its result still printed; 2 usage (a --margin outside 0 through 1 too), a
// service down, a failed query, a lock error, or an unreadable or malformed
// --record file; 3 deferred behind a running sync or reindex, nothing written.
func cmdEval(ctx context.Context, args []string, out *Output) error {
	fs := flag.NewFlagSet("eval", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	golden := fs.String("golden", "eval/golden.jsonl", "golden JSONL file")
	builtinFlag := fs.Bool("builtin", false, "score the golden cases embedded in the binary")
	k := fs.Int("k", 6, "recall at this many hits")
	baseline := fs.String("baseline", "", `score a baseline instead of hm: "bd" (keyword bd search)`)
	scrubCompare := fs.Bool("scrub-compare", false, "run the cases twice, unscrubbed and scrubbed, and report both")
	record := fs.String("record", "", "append one JSON line about this run to the file; scores the built-in cases unless --golden is given")
	margin := fs.Float64("margin", 0.03, "with --record, exit 1 when mean recall drops below the median baseline by more than this")
	if err := fs.Parse(args); err != nil {
		return ExitError{2, err}
	}
	// NaN fails both comparisons, so a NaN margin is refused rather than passing every run.
	if !(*margin >= 0 && *margin <= 1) {
		return ExitError{2, fmt.Errorf("--margin %v: want a number from 0 through 1", *margin)}
	}
	goldenSet := false
	fs.Visit(func(f *flag.Flag) { goldenSet = goldenSet || f.Name == "golden" })
	if *builtinFlag && goldenSet {
		return ExitError{2, fmt.Errorf("--builtin already carries the golden cases, so it takes no --golden")}
	}
	if *record != "" && (*baseline != "" || *scrubCompare) {
		return ExitError{2, fmt.Errorf("--record writes hm's recall, so it takes no --baseline or --scrub-compare")}
	}
	if *record != "" && !goldenSet {
		*builtinFlag = true
	}
	if fs.NArg() > 0 {
		return ExitError{2, fmt.Errorf("unexpected arguments %q", fs.Args())}
	}
	if *k < 1 {
		return ExitError{2, fmt.Errorf("--k must be at least 1")}
	}
	name := *golden
	var cases []eval.Case
	var err error
	if *builtinFlag {
		name = "builtin golden.jsonl"
		cases, err = eval.Parse(bytes.NewReader(builtin.Golden()), name)
	} else {
		cases, err = eval.Load(name)
	}
	if err != nil {
		return ExitError{2, err}
	}
	if len(cases) == 0 {
		// A mean over nothing would read as a real 0.00.
		return ExitError{2, fmt.Errorf("%s holds no cases", name)}
	}
	if *scrubCompare {
		if *baseline != "" {
			return ExitError{2, fmt.Errorf("--scrub-compare scores hm, so it takes no --baseline")}
		}
		return runScrubCompare(ctx, cases, *k, out)
	}
	if *record != "" {
		if err := checkRecordPath(*record); err != nil {
			return ExitError{2, fmt.Errorf("--record: %w", err)}
		}
	}
	var res eval.Result
	// dropped is the exit 1 of a --record run below its baseline or mixed. Its result still prints.
	var dropped error
	// A --record run with a baseline was refused above with exit 2, so this switch never sees --record.
	switch *baseline {
	case "":
		if res, err = runEval(ctx, out, cases, *k, *record, *margin, (*deps).reranker); err != nil {
			var ee ExitError
			if !errors.As(err, &ee) || ee.Code != 1 {
				return err
			}
			dropped = err
		}
	case "bd":
		cfg, err := config.Load("")
		if err != nil {
			return ExitError{2, err}
		}
		roots, err := cfg.Roots()
		if err != nil {
			return ExitError{2, err}
		}
		if res, err = eval.Baseline(ctx, cases, *k, bdSearch(roots)); err != nil {
			return ExitError{2, err}
		}
	default:
		return ExitError{2, fmt.Errorf("--baseline %q: the only baseline is bd", *baseline)}
	}
	if out.JSON {
		if err := out.Print(res); err != nil {
			return err
		}
		return dropped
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
			fmt.Fprintf(out.W, "%s: mean recall@%d = %.2f (n=%d; %.1f calls, %.0f bytes read per case)\n", typ, res.K, tr.MeanRecall, tr.N, tr.MeanCalls, tr.MeanReadBytes)
		}
	}
	if len(res.NotSearched) > 0 {
		fmt.Fprintf(out.W, "not searched (no tracker): %s\n", strings.Join(res.NotSearched, ", "))
	}
	if _, err = fmt.Fprintf(out.W, "mean recall@%d = %.2f (n=%d)\n", res.K, res.MeanRecall, len(res.Cases)); err != nil {
		return err
	}
	return dropped
}

// recordLocker is the part of *store.Store that takes the sync lock.
type recordLocker interface {
	TryLock(ctx context.Context, key int64) (release func(), ok bool, err error)
}

// takeRecordLock takes store.SyncLock for a --record run and returns its
// release. A database error exits 2; a held lock exits 3, and the run writes nothing.
func takeRecordLock(ctx context.Context, l recordLocker) (func(), error) {
	release, held, err := l.TryLock(ctx, store.SyncLock)
	if err != nil {
		return nil, ExitError{2, fmt.Errorf("sync lock: %w", err)}
	}
	if !held {
		return nil, ExitError{3, errors.New("another hm sync or reindex is running; --record wrote nothing, retry when it finishes")}
	}
	return release, nil
}

// runEval scores cases with hm. With record set, it holds the sync lock from
// before the first query until the line is written, and opens the file under
// the lock, so a run that cannot take the lock creates no file.
// A run below the median baseline minus margin is recorded dropped and returns
// exit 1. A run with no comparable record is the first baseline: it is not
// dropped, and a warning on out says so when the file holds other records. A
// run the fallback reranker answered in part is recorded unjudged and returns
// exit 1. newReranker builds the reranker from the deps.
func runEval(ctx context.Context, out *Output, cases []eval.Case, k int, record string, margin float64, newReranker func(*deps) (provider.Reranker, error)) (eval.Result, error) {
	start := time.Now()
	d, err := loadDeps(ctx)
	if err != nil {
		return eval.Result{}, err
	}
	defer d.store.Close()
	var rec *os.File
	var lines []string
	if record != "" {
		release, err := takeRecordLock(ctx, d.store)
		if err != nil {
			return eval.Result{}, err
		}
		defer release()
		b, err := os.ReadFile(record)
		if err != nil && !os.IsNotExist(err) {
			return eval.Result{}, ExitError{2, fmt.Errorf("--record: %w", err)}
		}
		lines = strings.Split(string(b), "\n")
		if rec, err = os.OpenFile(record, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err != nil {
			return eval.Result{}, ExitError{2, fmt.Errorf("--record: %w", err)}
		}
		defer rec.Close() // writeRecord closes it on success; this covers the failed runs
	}
	rr, err := newReranker(d)
	if err != nil {
		return eval.Result{}, err
	}
	res, err := eval.Run(ctx, d.queryDeps(rr), cases, k, readChange(d.roots))
	if err != nil {
		return eval.Result{}, ExitError{2, err}
	}
	if rec != nil {
		line := newEvalRecord(start, time.Now(), res, rr)
		line.Set = eval.SetID(cases)
		j, err := eval.JudgeRecord(lines, line, margin)
		if err != nil {
			return eval.Result{}, ExitError{2, fmt.Errorf("--record %s: %w", record, err)}
		}
		line.Dropped = j.Dropped
		if err := writeRecord(rec, line); err != nil {
			return eval.Result{}, ExitError{2, fmt.Errorf("--record: %w", err)}
		}
		if line.Mixed() {
			return res, mixedRecordErr(line)
		}
		if j.Baseline == nil && j.Held > 0 {
			out.warn(fmt.Sprintf("hm: --record: no earlier record has this question set and k %d, so nothing was compared", line.K))
		}
		if j.Dropped {
			// cmdEval prints res before it exits 1.
			b := j.Baseline
			return res, ExitError{1, fmt.Errorf("mean recall %.4f on %s dropped below the median %.4f over %d comparable records (%s to %s) minus margin %.2f", line.MeanRecall, line.Date, b.Median, b.N, b.First, b.Last, margin)}
		}
	}
	return res, nil
}

// mixedRecordErr is the exit 1 of a --record run the fallback reranker answered in part.
func mixedRecordErr(line evalRecord) error {
	return ExitError{1, fmt.Errorf("--record: %d of %d rerank calls were answered by the fallback reranker, so the run mixes two rerankers: appended, not compared, not a baseline", line.RerankFallback, line.RerankPrimary+line.RerankFallback)}
}

// checkRecordPath refuses a --record path a run could not append to, without
// creating it: the file is made only once the sync lock is held.
func checkRecordPath(path string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	if os.IsNotExist(err) {
		_, err = os.Stat(filepath.Dir(path))
	} else if err == nil {
		err = f.Close()
	}
	return err
}

// evalRecord is one line of the --record file: a run's figures, for a job that
// follows retrieval quality over time. Date is the run's start, in UTC.
type evalRecord = eval.Record

// newEvalRecord is the line for a run from start to end. The rerank counts are
// the reranker's Counts() when it has them, else 0.
func newEvalRecord(start, end time.Time, res eval.Result, rr provider.Reranker) evalRecord {
	rec := evalRecord{Date: start.UTC().Format(time.RFC3339), Cases: len(res.Cases), K: res.K, MeanRecall: res.MeanRecall, Seconds: end.Sub(start).Seconds()}
	if c, ok := rr.(interface{ Counts() (int, int) }); ok {
		rec.RerankPrimary, rec.RerankFallback = c.Counts()
	}
	return rec
}

// writeRecord appends rec to f as one line and closes f, returning the first failure.
func writeRecord(f *os.File, rec evalRecord) error {
	b, err := json.Marshal(rec)
	if err == nil {
		_, err = f.Write(append(b, '\n'))
	}
	return errors.Join(err, f.Close())
}

// runScrubCompare scores the cases on the same index twice, with the rerank
// block's scrub switch off and on, and prints the two recall lines and how
// many cases changed. It prints no query or passage text, since the point of
// the switch is to keep that off the wire.
//
// A local reranker is refused rather than measured: nothing is scrubbed on the
// way to llama-server, so two identical runs would read as "scrubbing costs
// nothing" when they only mean the switch had nothing to do. For the same
// reason a run whose calls the jev+llamacpp fallback answered is refused after
// it finishes: the fallback is local and never sees the switch.
//
// --json prints eval.Numbers, not the Compare: the same figures as the text,
// with no per-case query or passage text.
func runScrubCompare(ctx context.Context, cases []eval.Case, k int, out *Output) error {
	cfg, err := config.Load("")
	if err != nil {
		return ExitError{2, err}
	}
	if got := cfg.Rerank.Primary().Provider; got != "jev" {
		return ExitError{2, fmt.Errorf("--scrub-compare measures the hosted jev reranker; this host's rerank provider is %q, which is local", got)}
	}
	d, err := loadDeps(ctx)
	if err != nil {
		return err
	}
	defer d.store.Close()
	plain, err := d.rerankerScrub(false)
	if err != nil {
		return err
	}
	scrubbed, err := d.rerankerScrub(true)
	if err != nil {
		return err
	}
	cmp, err := eval.RunCompare(ctx, d.queryDeps(plain), scrubbed, cases, k, readChange(d.roots))
	if err != nil {
		return ExitError{2, err}
	}
	if err := scrubCompareAnswered(plain, scrubbed); err != nil {
		return err
	}
	if out.JSON {
		return out.Print(cmp.Numbers())
	}
	_, err = io.WriteString(out.W, cmp.Summary())
	return err
}

// scrubCompareAnswered refuses a comparison the hosted reranker did not carry.
// Under jev+llamacpp a jev failure is answered by the local fallback, which
// never sees the scrub switch; unseen, two fallback runs print the same
// numbers and read as "scrubbing costs nothing" when jev answered neither. A
// run that reranked nothing at all is refused too: an empty pool or an idle
// reranker prints the same two zeros and measures no switch either.
func scrubCompareAnswered(plain, scrubbed provider.Reranker) error {
	for _, run := range []struct {
		name string
		rr   provider.Reranker
	}{{"unscrubbed", plain}, {"scrubbed", scrubbed}} {
		noCalls := ExitError{2, fmt.Errorf("--scrub-compare: the %s run made no rerank calls, so the comparison would measure nothing", run.name)}
		if c, ok := run.rr.(interface {
			Counts() (primary, secondary int)
		}); ok {
			primary, secondary := c.Counts()
			switch {
			case primary+secondary == 0:
				return noCalls
			case secondary == 0:
				continue
			case primary == 0:
				return ExitError{2, fmt.Errorf("--scrub-compare: the %s run answered all %d rerank calls from the fallback reranker, not jev, so the comparison would measure nothing", run.name, secondary)}
			}
			return ExitError{2, fmt.Errorf("--scrub-compare: the %s run answered %d of %d rerank calls from the fallback reranker, so the comparison mixes two rerankers", run.name, secondary, primary+secondary)}
		}
		if c, ok := run.rr.(interface{ Calls() int }); ok && c.Calls() == 0 {
			return noCalls // a hosted reranker with no fallback: it answered, errored, or was never asked
		}
	}
	return nil
}

// bdSearch runs `bd -C <rig> search|list <args> --json -n 0` (all matches, as an
// agent would page through them) in the named root.
func bdSearch(roots []config.Root) eval.BDSearch {
	bin := os.Getenv("HM_BD")
	if bin == "" {
		bin = "bd"
	}
	return func(ctx context.Context, rig string, args ...string) ([]string, int, error) {
		for _, r := range roots {
			if r.Name != rig {
				continue
			}
			// bd search needs a query; a description-only match is bd list,
			// which an agent would run --brief (the filter still reads the text) and
			// must widen to closed beads, which bd list hides by default.
			dir := r.BeadsWorkDir()
			argv := append([]string{"-C", dir, "search"}, args...)
			if len(args) > 0 && args[0] == "--desc-contains" {
				argv = append([]string{"-C", dir, "list", "--brief", "--status", "open,in_progress,blocked,deferred,closed"}, args...)
			}
			cmd := exec.CommandContext(ctx, bin, append(argv, "--json", "-n", "0")...)
			var errb bytes.Buffer
			cmd.Stderr = &errb
			raw, err := cmd.Output()
			if err != nil {
				return nil, 0, fmt.Errorf("%w: %s", err, strings.TrimSpace(errb.String()))
			}
			var issues []struct {
				ID string `json:"id"`
			}
			if err := json.Unmarshal(beads.UnwrapEnvelope(raw), &issues); err != nil {
				return nil, 0, fmt.Errorf("bd %s json: %w", argv[2], err)
			}
			ids := make([]string, len(issues))
			for i, iss := range issues {
				ids[i] = iss.ID
			}
			return ids, len(raw), nil
		}
		if retiredRig(rig) {
			return nil, 0, fmt.Errorf("unknown rig %q: %w", rig, eval.ErrNoTracker)
		}
		return nil, 0, fmt.Errorf("unknown rig %q", rig)
	}
}

// retiredRig reports whether rig names a retired rig with no tracker left to search.
func retiredRig(rig string) bool { return rig == ".claude" }
