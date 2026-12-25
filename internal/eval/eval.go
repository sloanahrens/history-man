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
	"io"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/sloanahrens/history-man/internal/model"
	"github.com/sloanahrens/history-man/internal/provider"
	"github.com/sloanahrens/history-man/internal/query"
)

// Case is one golden line, either a query case
//
//	{"query": ..., "expected": [ids], "filters": {...}}
//
// or a change case, a real landed change replayed through hm context:
//
//	{"change": "<rig>:<base>..<head>", "bead": [ids], "expected": [ids]}
//
// An expected id is a hit id — a bead id, a doc's path within its repo, a
// commit sha, a verdict's "<mr>:<head_sha>" — optionally qualified by rig
// as "rig:id". A bare id matches a hit from any rig; qualify it where the
// same id or path exists in several.
type Case struct {
	Query    string
	Change   *Change
	Beads    []string // change cases: --bead
	Expected []string
	Filters  model.Filter
	Line     int
}

// Change is a range of commits in one rig's repository.
type Change struct {
	Rig, Range string
}

func (c Change) String() string { return c.Rig + ":" + c.Range }

// ChangeReader reads a change's patch, its commit messages and its commit
// shas from the rig's repository.
type ChangeReader func(ctx context.Context, c Change) (patch []byte, messages, shas []string, err error)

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
	Change   string      `json:"change"`
	Bead     []string    `json:"bead"`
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
	return Parse(f, path)
}

// Parse reads golden cases from r; name labels its errors.
func Parse(r io.Reader, name string) ([]Case, error) {
	var out []Case
	sc := bufio.NewScanner(r)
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
			return nil, fmt.Errorf("%s:%d: %w", name, n, err)
		}
		if dec.More() {
			return nil, fmt.Errorf("%s:%d: text after the JSON object", name, n)
		}
		q, ch := strings.TrimSpace(l.Query), strings.TrimSpace(l.Change)
		if (q == "") == (ch == "") || len(l.Expected) == 0 {
			return nil, fmt.Errorf("%s:%d: a case needs exactly one of query or change, and at least one expected id", name, n)
		}
		c := Case{Query: l.Query, Expected: dedupe(l.Expected), Line: n}
		if ch != "" {
			rig, rng, ok := strings.Cut(ch, ":")
			base, head, _ := strings.Cut(rng, "..")
			if !ok || rig == "" || !fullSHA.MatchString(base) || !fullSHA.MatchString(head) || l.Filters != nil {
				// Full shas: a benchmark must not drift as a branch moves, and
				// nothing from the file may reach git as an option.
				return nil, fmt.Errorf("%s:%d: a change is \"<rig>:<base>..<head>\" with full 40-hex shas, and takes no filters", name, n)
			}
			c.Change, c.Beads = &Change{Rig: rig, Range: rng}, l.Bead
		} else if len(l.Bead) > 0 {
			return nil, fmt.Errorf("%s:%d: bead is for change cases", name, n)
		}
		if cf := l.Filters; cf != nil {
			c.Filters = model.Filter{Rigs: cf.Rig, Kinds: cf.Kind, Statuses: cf.Status, Labels: cf.Label, Paths: cf.Path, Types: cf.Type, Priority: cf.Priority}
		}
		out = append(out, c)
	}
	return out, sc.Err()
}

var fullSHA = regexp.MustCompile(`^[0-9a-f]{40}$`)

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
	Query    string   `json:"query,omitempty"`
	Change   string   `json:"change,omitempty"`
	Line     int      `json:"line"`
	Expected []string `json:"expected"`
	Got      []string `json:"got"` // "rig:id" of each hit, best first
	Hits     int      `json:"hits"`
	Recall   float64  `json:"recall"`
	// Cost to the agent asking: tool calls made, distinct results returned,
	// and bytes of output it has to read to find the answer.
	Calls     int `json:"calls"`
	Results   int `json:"results"`
	ReadBytes int `json:"read_bytes"`
}

type Result struct {
	K          int                `json:"k"`
	Cases      []CaseResult       `json:"cases"`
	MeanRecall float64            `json:"mean_recall"`
	ByType     map[string]TypeRun `json:"by_type"` // "query", "change"

	NotSearched []string `json:"not_searched,omitempty"`
}

// TypeRun is the mean over one type of case.
type TypeRun struct {
	N             int     `json:"n"`
	MeanRecall    float64 `json:"mean_recall"`
	MeanCalls     float64 `json:"mean_calls"`
	MeanReadBytes float64 `json:"mean_read_bytes"`
}

// Run queries each case and scores recall@k = |expected ∩ top-k ids| /
// |expected|. A change case runs hm context over the change read by rc.
// Any error stops the run: a failed query is not a miss.
func Run(ctx context.Context, d query.Deps, cases []Case, k int, rc ChangeReader) (Result, error) {
	var out []CaseResult
	types := map[int]string{}
	for _, c := range cases {
		cr := CaseResult{Query: c.Query, Line: c.Line, Expected: c.Expected, Calls: 1}
		types[c.Line] = "query"
		var hits []model.Hit
		if c.Change != nil {
			types[c.Line], cr.Change = "change", c.Change.String()
			if rc == nil {
				return Result{}, fmt.Errorf("line %d %s: no change reader", c.Line, c.Change)
			}
			patch, msgs, shas, err := rc(ctx, *c.Change)
			if err != nil {
				return Result{}, fmt.Errorf("line %d %s: %w", c.Line, c.Change, err)
			}
			res, err := query.Context(ctx, d, query.ContextInput{Patch: patch, Messages: msgs, Commits: shas, Beads: c.Beads}, k)
			if err != nil {
				return Result{}, fmt.Errorf("line %d %s: %w", c.Line, c.Change, err)
			}
			hits = res.Hits
		} else {
			var err error
			if hits, err = query.Query(ctx, d, c.Query, c.Filters, k); err != nil {
				return Result{}, fmt.Errorf("line %d %q: %w", c.Line, c.Query, err)
			}
		}
		// What `hm query --json` prints is what the agent reads.
		b, err := json.MarshalIndent(hits, "", "  ")
		if err != nil {
			return Result{}, err
		}
		cr.ReadBytes, cr.Results = len(b), len(hits)
		got := make([]string, len(hits))
		for i, h := range hits {
			got[i] = h.Rig + ":" + h.ID
		}
		out = append(out, score(cr, got))
	}
	return summarize(k, out, func(c CaseResult) string { return types[c.Line] }), nil
}

// score fills cr's Got and recall from got, "rig:id" best first. An
// expected id matches qualified or bare.
func score(cr CaseResult, got []string) CaseResult {
	cr.Got = append([]string{}, got...)
	have := map[string]bool{}
	for _, q := range got {
		_, id, _ := strings.Cut(q, ":")
		have[q], have[id] = true, true
	}
	for _, id := range cr.Expected {
		if have[id] {
			cr.Hits++
		}
	}
	cr.Recall = float64(cr.Hits) / float64(len(cr.Expected))
	return cr
}

// Compare is one set of cases scored twice over the same index: with and
// without the scrub switch in front of the reranker.
type Compare struct {
	Plain    Result `json:"plain"`
	Scrubbed Result `json:"scrubbed"`
	// Changed counts the cases whose ranked hits differ between the two runs:
	// a case that changed rank and a case that lost or gained a hit alike.
	Changed int `json:"changed"`
}

// RunCompare runs cases through d, then again with scrubbed as the reranker,
// over the same index, and scores both. It is `hm eval --scrub-compare`: the
// number that decides whether scrubbing may be turned on.
func RunCompare(ctx context.Context, d query.Deps, scrubbed provider.Reranker, cases []Case, k int, rc ChangeReader) (Compare, error) {
	plain, err := Run(ctx, d, cases, k, rc)
	if err != nil {
		return Compare{}, err
	}
	d.Reranker = scrubbed
	scr, err := Run(ctx, d, cases, k, rc)
	if err != nil {
		return Compare{}, err
	}
	return Compare{Plain: plain, Scrubbed: scr, Changed: changedRanks(plain, scr)}, nil
}

// Summary is what `hm eval --scrub-compare` prints: the two recall lines and
// how many cases changed. It holds numbers only — no query or passage text,
// which is what the switch exists to keep off the wire.
func (c Compare) Summary() string {
	return fmt.Sprintf("unscrubbed: mean recall@%d = %.2f (n=%d)\nscrubbed:   mean recall@%d = %.2f (n=%d)\n%d of %d cases changed rank\n",
		c.Plain.K, c.Plain.MeanRecall, len(c.Plain.Cases),
		c.Scrubbed.K, c.Scrubbed.MeanRecall, len(c.Scrubbed.Cases),
		c.Changed, len(c.Plain.Cases))
}

// Numbers is Compare in machine-readable form, the shape `--json` prints: the
// same figures as Summary and nothing of the cases, so a JSON report carries
// no query or passage text either. Compare's own fields are the two full
// Results, and encoding those would print every case.
type Numbers struct {
	K          int     `json:"k"`
	Unscrubbed float64 `json:"unscrubbed_mean_recall"`
	Scrubbed   float64 `json:"scrubbed_mean_recall"`
	Cases      int     `json:"cases"`
	Changed    int     `json:"changed"`
}

func (c Compare) Numbers() Numbers {
	return Numbers{
		K: c.Plain.K, Unscrubbed: c.Plain.MeanRecall, Scrubbed: c.Scrubbed.MeanRecall,
		Cases: len(c.Plain.Cases), Changed: c.Changed,
	}
}

// changedRanks counts cases whose ranked hits differ. Both runs scored the
// same case slice, so they pair by position.
func changedRanks(a, b Result) int {
	changed := 0
	for i := range a.Cases {
		if i >= len(b.Cases) || !slices.Equal(a.Cases[i].Got, b.Cases[i].Got) {
			changed++
		}
	}
	return changed
}

// summarize means recall and cost over all cases and per type.
func summarize(k int, cases []CaseResult, typeOf func(CaseResult) string) Result {
	r := Result{K: k, Cases: []CaseResult{}, ByType: map[string]TypeRun{}}
	var sum float64
	for _, c := range cases {
		r.Cases = append(r.Cases, c)
		sum += c.Recall
		tr := r.ByType[typeOf(c)]
		tr.N++
		tr.MeanRecall += c.Recall
		tr.MeanCalls += float64(c.Calls)
		tr.MeanReadBytes += float64(c.ReadBytes)
		r.ByType[typeOf(c)] = tr
	}
	if len(cases) > 0 {
		r.MeanRecall = sum / float64(len(cases))
	}
	for typ, tr := range r.ByType {
		n := float64(tr.N)
		tr.MeanRecall, tr.MeanCalls, tr.MeanReadBytes = tr.MeanRecall/n, tr.MeanCalls/n, tr.MeanReadBytes/n
		r.ByType[typ] = tr
	}
	return r
}
