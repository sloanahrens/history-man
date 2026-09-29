// Package eval measures retrieval against a hand-written golden file:
// recall@k per query and its mean. There is no threshold; the number is the
// point.
package eval

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/sloanahrens/history-man/internal/model"
	"github.com/sloanahrens/history-man/internal/query"
)

// Case is one golden line: {"query": ..., "expected": [ids], "filters": {...}}.
// An expected id is a hit id — a bead id, or a doc's path within its repo —
// optionally qualified by rig as "rig:id". A bare id matches a hit from
// any rig; qualify it where the same id or path exists in several.
type Case struct {
	Query    string
	Expected []string
	Filters  model.Filter
	Line     int
}

// caseFilter is the golden file's filter shape. model.Filter has no JSON
// tags, so decoding into it directly would silently drop every filter.
type caseFilter struct {
	Rig      []string `json:"rig"`
	Kind     []string `json:"kind"`
	Status   []string `json:"status"`
	Label    []string `json:"label"`
	Path     []string `json:"path"`
	Type     []string `json:"type"`
	Priority *int     `json:"priority"`
}

type line struct {
	Query    string      `json:"query"`
	Expected []string    `json:"expected"`
	Filters  *caseFilter `json:"filters"`
}

// Load reads a golden JSONL file. Blank lines and lines starting with # are
// skipped. Unknown keys — a misspelt filter — and cases with no query or
// nothing expected are errors, never silently weaker cases.
func Load(path string) ([]Case, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []Case
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	for n := 1; sc.Scan(); n++ {
		text := strings.TrimSpace(sc.Text())
		if text == "" || strings.HasPrefix(text, "#") {
			continue
		}
		var l line
		dec := json.NewDecoder(bytes.NewReader([]byte(text)))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&l); err != nil {
			return nil, fmt.Errorf("%s:%d: %w", path, n, err)
		}
		if dec.More() {
			return nil, fmt.Errorf("%s:%d: text after the JSON object", path, n)
		}
		if strings.TrimSpace(l.Query) == "" || len(l.Expected) == 0 {
			return nil, fmt.Errorf("%s:%d: a case needs a query and at least one expected id", path, n)
		}
		c := Case{Query: l.Query, Expected: dedupe(l.Expected), Line: n}
		if cf := l.Filters; cf != nil {
			c.Filters = model.Filter{Rigs: cf.Rig, Kinds: cf.Kind, Statuses: cf.Status, Labels: cf.Label, Paths: cf.Path, Types: cf.Type, Priority: cf.Priority}
		}
		out = append(out, c)
	}
	return out, sc.Err()
}

func dedupe(ids []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, id := range ids {
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

type CaseResult struct {
	Query    string   `json:"query"`
	Line     int      `json:"line"`
	Expected []string `json:"expected"`
	Got      []string `json:"got"` // "rig:id" of each hit, best first
	Hits     int      `json:"hits"`
	Recall   float64  `json:"recall"`
}

type Result struct {
	K          int          `json:"k"`
	Cases      []CaseResult `json:"cases"`
	MeanRecall float64      `json:"mean_recall"`
}

// Run queries each case and scores recall@k = |expected ∩ top-k ids| /
// |expected|. Any query error stops the run: a failed query is not a miss.
func Run(ctx context.Context, d query.Deps, cases []Case, k int) (Result, error) {
	r := Result{K: k, Cases: []CaseResult{}}
	var sum float64
	for _, c := range cases {
		hits, err := query.Query(ctx, d, c.Query, c.Filters, k)
		if err != nil {
			return r, fmt.Errorf("line %d %q: %w", c.Line, c.Query, err)
		}
		cr := CaseResult{Query: c.Query, Line: c.Line, Expected: c.Expected, Got: []string{}}
		got := map[string]bool{}
		for _, h := range hits {
			q := h.Rig + ":" + h.ID
			cr.Got = append(cr.Got, q)
			got[q], got[h.ID] = true, true
		}
		for _, id := range c.Expected {
			if got[id] {
				cr.Hits++
			}
		}
		cr.Recall = float64(cr.Hits) / float64(len(c.Expected))
		sum += cr.Recall
		r.Cases = append(r.Cases, cr)
	}
	if len(cases) > 0 {
		r.MeanRecall = sum / float64(len(cases))
	}
	return r, nil
}
