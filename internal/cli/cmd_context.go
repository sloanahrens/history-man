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
	"strings"
	"time"

	"github.com/sloanahrens/history-man/internal/config"
	"github.com/sloanahrens/history-man/internal/eval"
	"github.com/sloanahrens/history-man/internal/query"
)

func init() { Register("context", cmdContext) }

// stdin is where --diff - reads; tests replace it.
var stdin io.Reader = os.Stdin

// maxPatch bounds what hm context reads; a larger patch is an error rather
// than a quietly partial query.
const maxPatch = 16 << 20

// cmdContext: hm context --diff <file|-> [--bead id]... [--branch name]
// [-C dir --range base..head] [--prior-findings file] [--limit n]
// [--max-chars n]. Related history for a change under review; the JSON is
// {"query": {...}, "hits": [...]}, the contract om consumes. An empty
// answer, or a degraded one, is exit 0; bad input, or an unreachable
// database or provider, is 2; a --deadline that passed before there was an
// answer at all is 3.
func cmdContext(ctx context.Context, args []string, out *Output) error {
	fs := flag.NewFlagSet("context", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	diff := fs.String("diff", "", "patch file, or - for stdin (required)")
	var beads multi
	fs.Var(&beads, "bead", "bead id the change implements (repeatable)")
	branch := fs.String("branch", "", "branch name; bead ids in it count")
	dir := fs.String("C", "", "repository for --range")
	rng := fs.String("range", "", "base..head: read the change's commit messages")
	priorFile := fs.String("prior-findings", "", "JSON array of prior findings (om's --prior-findings file)")
	limit := fs.Int("limit", 6, "hits to return")
	maxChars := fs.Int("max-chars", query.DefaultMaxChars, "body cap per hit, in bytes")
	caller := fs.String("caller", callerDefault(), "who is asking (query_log), default $HM_CALLER")
	deadline := fs.Duration("deadline", 20*time.Second, "answer within this long; past it, unreranked or exit 3")
	if err := fs.Parse(args); err != nil {
		return ExitError{2, err}
	}
	switch {
	case fs.NArg() != 0:
		return ExitError{2, fmt.Errorf("unexpected argument %q: hm context --diff <file|-> [flags]", fs.Arg(0))}
	case *diff == "":
		return ExitError{2, fmt.Errorf("--diff <file|-> is required")}
	case *limit < 1:
		return ExitError{2, fmt.Errorf("--limit must be at least 1")}
	case *maxChars < 1:
		return ExitError{2, fmt.Errorf("--max-chars must be at least 1")}
	case *deadline <= 0:
		return ExitError{2, fmt.Errorf("--deadline must be positive")}
	case *dir != "" && *rng == "":
		return ExitError{2, fmt.Errorf("-C is only used with --range")}
	}

	in := query.ContextInput{Beads: beads, Branch: *branch, MaxChars: *maxChars}
	var err error
	if in.Patch, err = readPatch(*diff); err != nil {
		return ExitError{2, err}
	}
	if len(bytes.TrimSpace(in.Patch)) == 0 {
		return ExitError{2, fmt.Errorf("--diff %s is empty", *diff)}
	}
	if *priorFile != "" {
		b, err := os.ReadFile(*priorFile)
		if err != nil {
			return ExitError{2, fmt.Errorf("--prior-findings: %w", err)}
		}
		if err := json.Unmarshal(b, &in.PriorFindings); err != nil {
			return ExitError{2, fmt.Errorf("--prior-findings %s: %w", *priorFile, err)}
		}
	}
	if *rng != "" {
		var loc []string
		if *dir != "" {
			loc = []string{"-C", *dir}
		}
		if in.Messages, in.Commits, err = rangeMessages(ctx, loc, *rng); err != nil {
			return ExitError{2, err}
		}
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
	res, err := query.Context(ctx, query.Deps{Store: d.store, Embedder: d.embedder, Reranker: rr, MinScore: d.cfg.MinScore,
		QueryPrefix: d.cfg.Embed.QueryPrefix, Trace: tr, Gate: d.gate(), Deadline: start.Add(*deadline), RerankEstimate: d.rerankEstimate(ctx), DocRigs: d.docRigs()}, in, *limit)
	logQuery(ctx, d.store, "context", *caller, res.Query.Text, tr, start, len(res.Hits), err)
	if err != nil {
		if errors.Is(err, query.ErrBusy) {
			return ExitError{3, err}
		}
		return ExitError{2, err}
	}
	if out.JSON {
		return out.Print(res)
	}
	q := res.Query
	fmt.Fprintf(out.W, "query: %s\n", q.Text)
	if len(q.Paths) > 0 {
		fmt.Fprintf(out.W, "paths: %s\n", strings.Join(q.Paths, ", "))
	}
	if len(q.Beads) > 0 {
		fmt.Fprintf(out.W, "beads: %s\n", strings.Join(q.Beads, ", "))
	}
	fmt.Fprintln(out.W)
	return printHits(out.W, res.Hits, tr)
}

func readPatch(name string) ([]byte, error) {
	r := stdin
	if name != "-" {
		f, err := os.Open(name)
		if err != nil {
			return nil, fmt.Errorf("--diff: %w", err)
		}
		defer f.Close()
		r = f
	}
	b, err := io.ReadAll(io.LimitReader(r, maxPatch+1))
	if err != nil {
		return nil, fmt.Errorf("--diff: %w", err)
	}
	if len(b) > maxPatch {
		return nil, fmt.Errorf("--diff is over %d MiB", maxPatch>>20)
	}
	return b, nil
}

// rangeMessages is the full message and sha of every commit in rng, read
// with the git location arguments loc (-C dir or --git-dir dir).
func rangeMessages(ctx context.Context, loc []string, rng string) (msgs, shas []string, err error) {
	if strings.HasPrefix(rng, "-") {
		return nil, nil, fmt.Errorf("--range %q: not a range", rng)
	}
	args := append(append([]string{}, loc...), "log", "--format=%H%x1f%B%x00", rng, "--")
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Env = append(os.Environ(), "GIT_OPTIONAL_LOCKS=0")
	var errb bytes.Buffer
	cmd.Stderr = &errb
	b, err := cmd.Output()
	if err != nil {
		return nil, nil, fmt.Errorf("--range %s: git log: %w: %s", rng, err, strings.TrimSpace(errb.String()))
	}
	for _, rec := range strings.Split(string(b), "\x00") {
		sha, msg, ok := strings.Cut(strings.TrimSpace(rec), "\x1f")
		if !ok {
			continue
		}
		shas = append(shas, sha)
		if msg = strings.TrimSpace(msg); msg != "" {
			msgs = append(msgs, msg)
		}
	}
	if len(shas) == 0 {
		// A wrong base would otherwise mean no messages and no own-commit
		// exclusion, silently.
		return nil, nil, fmt.Errorf("--range %s holds no commits", rng)
	}
	return msgs, shas, nil
}

// readChange is eval's ChangeReader: the diff, messages and shas of a range
// in a configured root's repository, read without writing to it. A root with
// a GitDir reads that bare repository; one without reads its clone at Path.
func readChange(roots []config.Root) eval.ChangeReader {
	return func(ctx context.Context, c eval.Change) ([]byte, []string, []string, error) {
		for _, r := range roots {
			if r.Name != c.Rig {
				continue
			}
			if strings.HasPrefix(c.Range, "-") {
				return nil, nil, nil, fmt.Errorf("range %q: not a range", c.Range)
			}
			var loc []string
			where := r.Path
			if r.GitDir != "" {
				if _, err := os.Stat(r.GitDir); err != nil {
					return nil, nil, nil, fmt.Errorf("rig %s: git dir %s: %w", r.Name, r.GitDir, err)
				}
				loc, where = []string{"--git-dir", r.GitDir}, r.GitDir
			} else {
				loc = []string{"-C", r.Path}
			}
			cmd := exec.CommandContext(ctx, "git", append(append([]string{}, loc...), "diff", c.Range, "--")...)
			cmd.Env = append(os.Environ(), "GIT_OPTIONAL_LOCKS=0")
			var errb bytes.Buffer
			cmd.Stderr = &errb
			patch, err := cmd.Output()
			if err != nil {
				return nil, nil, nil, fmt.Errorf("git diff %s in %s: %w: %s", c.Range, where, err, strings.TrimSpace(errb.String()))
			}
			msgs, shas, err := rangeMessages(ctx, loc, c.Range)
			return patch, msgs, shas, err
		}
		return nil, nil, nil, fmt.Errorf("unknown rig %q", c.Rig)
	}
}
