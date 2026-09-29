package cli

import (
	"context"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/sloanahrens/history-man/internal/model"
	"github.com/sloanahrens/history-man/internal/query"
)

func init() { Register("query", cmdQuery) }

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
	var n int
	if _, err := fmt.Sscan(s, &n); err != nil {
		return fmt.Errorf("%q is not an integer", s)
	}
	f.v = &n
	return nil
}

func cmdQuery(ctx context.Context, args []string, out *Output) error {
	fs := flag.NewFlagSet("query", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var f model.Filter
	var rigs, kinds, statuses, labels, paths, types multi
	var since, until timeFlag
	var priority intFlag
	fs.Var(&rigs, "rig", "rig (repeatable)")
	fs.Var(&kinds, "kind", "bead|doc (repeatable)")
	fs.Var(&statuses, "status", "status (repeatable)")
	fs.Var(&labels, "label", "label (repeatable)")
	fs.Var(&paths, "path", "path (repeatable)")
	fs.Var(&types, "type", "issue type (repeatable)")
	fs.Var(&priority, "priority", "priority")
	fs.Var(&since, "since", "updated at or after (RFC3339 or YYYY-MM-DD)")
	fs.Var(&until, "until", "updated at or before (RFC3339 or YYYY-MM-DD)")
	limit := fs.Int("limit", 6, "hits to return")
	minScore := fs.Float64("min-score", -1, "drop hits reranked below this (default: config min_score)")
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
	f.Rigs, f.Kinds, f.Statuses, f.Labels, f.Paths, f.Types = rigs, kinds, statuses, labels, paths, types
	f.Priority, f.Since, f.Until = priority.v, since.t, until.t

	d, err := loadDeps(ctx)
	if err != nil {
		return err
	}
	defer d.store.Close()
	rr, err := d.reranker()
	if err != nil {
		return err
	}
	qd := query.Deps{Store: d.store, Embedder: d.embedder, Reranker: rr, MinScore: d.cfg.MinScore}
	if *minScore >= 0 {
		qd.MinScore = *minScore
	}
	hits, err := query.Query(ctx, qd, text, f, *limit)
	if err != nil {
		return ExitError{2, err}
	}
	if out.JSON {
		return out.Print(hits)
	}
	return printHits(out.W, hits)
}

func printHits(w io.Writer, hits []model.Hit) error {
	if len(hits) == 0 {
		_, err := fmt.Fprintln(w, "no results")
		return err
	}
	for _, h := range hits {
		via := ""
		if h.Via != "" {
			via = " [" + h.Via + "]"
		}
		fmt.Fprintf(w, "#%d %.2f %s %s/%s — %s%s\n", h.Rank, h.Score, h.Kind, h.Rig, h.ID, h.Title, via)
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
