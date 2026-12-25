package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sloanahrens/history-man/internal/model"
	"github.com/sloanahrens/history-man/internal/provider"
	"github.com/sloanahrens/history-man/internal/query"
	"github.com/sloanahrens/history-man/internal/source"
	"github.com/sloanahrens/history-man/internal/status"
	"github.com/sloanahrens/history-man/internal/store"
)

// multi is a repeatable string flag: --rig a --rig b.
type multi []string

func (m *multi) String() string     { return strings.Join(*m, ",") }
func (m *multi) Set(v string) error { *m = append(*m, v); return nil }

// timeFlag takes RFC3339 or YYYY-MM-DD (midnight UTC).
type timeFlag struct{ t *time.Time }

func (f *timeFlag) String() string {
	if f.t == nil {
		return ""
	}
	return f.t.Format(time.RFC3339)
}

func (f *timeFlag) Set(v string) error {
	for _, layout := range []string{time.RFC3339, "2006-01-02"} {
		if t, err := time.Parse(layout, v); err == nil {
			f.t = &t
			return nil
		}
	}
	return fmt.Errorf("%q is neither RFC3339 nor YYYY-MM-DD", v)
}

// intFlag records whether it was set, so --priority 0 (a real P0) differs
// from no --priority.
type intFlag struct{ v *int }

func (f *intFlag) String() string {
	if f.v == nil {
		return ""
	}
	return fmt.Sprint(*f.v)
}

func (f *intFlag) Set(s string) error {
	n, err := strconv.Atoi(s)
	if err != nil {
		return fmt.Errorf("%q is not an integer", s)
	}
	f.v = &n
	return nil
}

// floatFlag records whether it was set, so any value — negative included —
// can override the config default.
type floatFlag struct{ v *float64 }

func (f *floatFlag) String() string {
	if f.v == nil {
		return ""
	}
	return fmt.Sprint(*f.v)
}

func (f *floatFlag) Set(s string) error {
	x, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return fmt.Errorf("%q is not a number", s)
	}
	f.v = &x
	return nil
}

// rigStats is the part of the store a --rig check reads: one row per (source,
// rig), whose document and tombstone counts knownRigs turns into rig names.
// *store.Store implements it; a test supplies a fake instead of a database.
type rigStats interface {
	SourceStats(ctx context.Context) (map[string]*store.SourceStat, error)
}

// queryEnv is what hm query runs on: its deps, closer, reranker, rig names
// and store stats. They are functions, not values, so a refused query never
// reads stats or builds a reranker.
type queryEnv struct {
	deps     *deps
	close    func()
	reranker func() (provider.Reranker, error)
	rigs     func(context.Context) ([]string, error)
	stats    func(context.Context) (map[string]*store.SourceStat, error)
}

// newQueryEnv assembles an environment from resolved deps and the stats reader.
func newQueryEnv(d *deps, close func(), stats rigStats) queryEnv {
	return queryEnv{deps: d, close: close, reranker: d.reranker, stats: stats.SourceStats, rigs: func(ctx context.Context) ([]string, error) {
		s, err := stats.SourceStats(ctx)
		if err != nil {
			return nil, fmt.Errorf("read the rigs the store holds: %w", err)
		}
		return knownRigs(d.roots, s), nil
	}}
}

// openQueryEnv resolves the real dependencies for one query.
func openQueryEnv(ctx context.Context) (queryEnv, error) {
	d, err := loadDeps(ctx)
	if err != nil {
		return queryEnv{}, err
	}
	return newQueryEnv(d, d.store.Close, d.store), nil
}

// queryCommand is hm query with its environment opener injected. Production
// registers openQueryEnv; a test drives the same run with fakes, so an unknown
// --rig is refused before the store's stats, the embedder or the reranker is
// used — an ordering that is cheapest to prove without a database.
type queryCommand struct {
	open func(context.Context) (queryEnv, error)
}

func init() { Register("query", (&queryCommand{open: openQueryEnv}).run) }

func (c *queryCommand) run(ctx context.Context, args []string, out *Output) error {
	fs := flag.NewFlagSet("query", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var f model.Filter
	var rigs, kinds, statuses, labels, paths, types multi
	var since, until timeFlag
	var priority intFlag
	fs.Var(&rigs, "rig", "rig (repeatable)")
	fs.Var(&kinds, "kind", strings.Join(queryKinds, "|")+" (repeatable)")
	fs.Var(&statuses, "status", "status (repeatable)")
	fs.Var(&labels, "label", "label (repeatable)")
	fs.Var(&paths, "path", "path (repeatable)")
	fs.Var(&types, "type", "issue type (repeatable)")
	fs.Var(&priority, "priority", "priority")
	fs.Var(&since, "since", "updated at or after (RFC3339 or YYYY-MM-DD)")
	fs.Var(&until, "until", "updated at or before (RFC3339 or YYYY-MM-DD)")
	limit := fs.Int("limit", 6, "hits to return")
	maxChars := fs.Int("max-chars", query.DefaultMaxChars, "body window per hit, in bytes, centred on the match")
	var minScore floatFlag
	fs.Var(&minScore, "min-score", "drop hits reranked below this (default: config min_score)")
	caller := fs.String("caller", callerDefault(), "who is asking (query_log), default $HM_CALLER")
	deadline := fs.Duration("deadline", interactiveDeadline, "answer within this long; past it, unreranked or exit 3")
	fs.BoolVar(&f.IncludeDeleted, "include-deleted", false, "include tombstoned documents")
	if err := fs.Parse(args); err != nil {
		return ExitError{2, err}
	}
	text := strings.TrimSpace(strings.Join(fs.Args(), " "))
	if text == "" {
		return ExitError{2, fmt.Errorf("query text required: hm query [flags] <text>")}
	}
	if *limit < 1 {
		return ExitError{2, fmt.Errorf("--limit must be at least 1")}
	}
	if *maxChars < 1 {
		return ExitError{2, fmt.Errorf("--max-chars must be at least 1")}
	}
	if *deadline <= 0 {
		return ExitError{2, fmt.Errorf("--deadline must be positive")}
	}
	f.Rigs, f.Kinds, f.Statuses, f.Labels, f.Paths, f.Types = rigs, kinds, statuses, labels, paths, types
	f.Priority, f.Since, f.Until = priority.v, since.t, until.t

	start := time.Now()
	env, err := c.open(ctx)
	if err != nil {
		return err
	}
	defer env.close()
	d := env.deps
	// Before the reranker is built or the query embedded: a value that names
	// nothing is a typo, and "no results" would read as no history — at exit
	// 0, and with a query_log row and GPU work spent on it.
	var rigNames []string
	if len(f.Rigs) > 0 {
		if rigNames, err = env.rigs(ctx); err != nil {
			return ExitError{2, err}
		}
	}
	if err := validateFilter(f, rigNames); err != nil {
		return ExitError{2, err}
	}
	stats, err := env.stats(ctx)
	if err != nil {
		out.warn("hm: cannot tell whether the index is current: " + err.Error())
	} else {
		warnBehind(out, d, stats, f.Rigs, time.Now())
	}
	rr, err := env.reranker()
	if err != nil {
		return err
	}
	tr := &query.Trace{}
	qd := query.Deps{Store: d.store, Embedder: d.embedder, Reranker: rr, MinScore: d.cfg.MinScore, QueryPrefix: d.cfg.Embed.QueryPrefix,
		BodyChars: *maxChars, Trace: tr, Gate: d.gate(), Deadline: start.Add(*deadline), RerankEstimate: d.rerankEstimate(ctx), DocRigs: d.docRigs()}
	if minScore.v != nil {
		qd.MinScore = *minScore.v
	}
	hits, err := query.Query(ctx, qd, text, f, *limit)
	logQuery(ctx, d.store, "query", *caller, text, tr, start, len(hits), err)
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

func printHits(w io.Writer, hits []model.Hit, tr *query.Trace) error {
	if len(hits) == 0 {
		_, err := fmt.Fprintln(w, "no results")
		return err
	}
	markDegraded(w, tr)
	for _, h := range hits {
		via := ""
		if h.Via != "" {
			via = " [" + h.Via + "]"
		}
		score := fmt.Sprintf("%.2f", h.Score)
		switch h.Via {
		case query.ViaDep:
			score = "dep " // placed by the dependency graph, not scored
		case query.ViaRef:
			score = "ref " // named by the change, pinned, not scored
		}
		fmt.Fprintf(w, "#%d %s %s %s/%s — %s%s\n", h.Rank, score, h.Kind, h.Rig, h.ID, h.Title, via)
		if p := where(h); p != "" {
			fmt.Fprintf(w, "   %s\n", p)
		}
		body := strings.Join(strings.Fields(h.Body), " ")
		if r := []rune(body); len(r) > 300 {
			body = string(r[:300]) + "…"
		}
		fmt.Fprintf(w, "   %s\n\n", body)
	}
	return nil
}

// warnBehind writes one stderr line for the stale or failing sources, filtered by --rig.
func warnBehind(out *Output, d *deps, stats map[string]*store.SourceStat, rigs []string, now time.Time) {
	in := status.Input{Config: d.cfg, Roots: d.roots}
	for _, src := range d.sources {
		in.Sources = append(in.Sources, src.Name())
		if gr, ok := src.(source.GitReader); ok && gr.ReadsGit() {
			in.GitSources = append(in.GitSources, src.Name())
		}
	}
	behind := status.Behind(in, stats, now)
	if len(rigs) > 0 {
		behind = slices.DeleteFunc(behind, func(r status.SourceRow) bool { return !slices.Contains(rigs, r.Rig) })
	}
	if len(behind) == 0 {
		return
	}
	shown := behind[:min(len(behind), 5)]
	parts := make([]string, 0, len(shown)+1)
	for _, r := range shown {
		why := "last synced " + r.Age + " ago"
		if r.Failing {
			why = "latest sync failed"
		}
		parts = append(parts, r.Source+"/"+r.Rig+" ("+why+")")
	}
	if n := len(behind) - len(shown); n > 0 {
		parts = append(parts, fmt.Sprintf("and %d more", n))
	}
	out.warn("hm: index behind: " + strings.Join(parts, ", "))
}

// where renders a hit's provenance as one line: the field of a bead, the
// path#heading of a doc.
func where(h model.Hit) string {
	c, p := h.ChildProvenance, h.Provenance
	switch {
	case c.Field != "":
		return "field " + c.Field
	case p.Path != "" && c.Heading != "":
		return p.Path + "#" + c.Heading
	case p.Path != "":
		return p.Path
	}
	return ""
}
