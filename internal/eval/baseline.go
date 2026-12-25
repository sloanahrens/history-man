package eval

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
)

// ErrNoTracker marks a rig with no tracker to search; Baseline skips and lists it.
var ErrNoTracker = errors.New("rig has no tracker")

// BDSearch runs one `bd search <args>` in a rig and returns the ids it
// printed, best first as bd ordered them, and how many bytes it printed.
type BDSearch func(ctx context.Context, rig string, args ...string) (ids []string, n int, err error)

// Baseline scores the query cases as an agent without hm would answer
// them: one `bd search` per keyword over titles and one over descriptions
// (bd matches a whole query as a single substring, so a question matches
// nothing), then the union ranked by how many keywords each bead matched.
// It is a generous agent: it knows the answer's rig (the case's rig filter,
// else the rig of its first expected id), and bd itself ranks nothing, so
// the ranking is work a real agent does by reading every result. Calls and
// ReadBytes are that cost. Change cases have no bd equivalent and are
// skipped.
func Baseline(ctx context.Context, cases []Case, k int, search BDSearch) (Result, error) {
	var out []CaseResult
	notSearched := map[string]bool{}
	for _, c := range cases {
		if c.Change != nil {
			continue
		}
		rigs := c.Filters.Rigs
		if len(rigs) == 0 {
			if rig, _, ok := strings.Cut(strings.Join(c.Expected[:min(1, len(c.Expected))], ""), ":"); ok {
				rigs = []string{rig}
			} else {
				return Result{}, fmt.Errorf("line %d: no rig to search: add a rig filter or qualify the first expected id", c.Line)
			}
		}
		cr := CaseResult{Query: c.Query, Line: c.Line, Expected: c.Expected}
		seen := map[string]map[string]bool{} // bead -> keywords it matched
		matched := map[string]int{}
		var order []string
		for _, rig := range rigs {
		nextRig:
			for _, w := range Keywords(c.Query) {
				for _, args := range [][]string{{w}, {"--desc-contains", w}} {
					ids, n, err := search(ctx, rig, args...)
					if errors.Is(err, ErrNoTracker) {
						notSearched[rig] = true
						break nextRig
					}
					if err != nil {
						return Result{}, fmt.Errorf("line %d: bd search %v in %s: %w", c.Line, args, rig, err)
					}
					cr.Calls++
					cr.ReadBytes += n
					for _, id := range ids {
						q := rig + ":" + id
						if seen[q] == nil {
							seen[q] = map[string]bool{}
							order = append(order, q)
						}
						seen[q][w] = true
						matched[q] = len(seen[q])
					}
				}
			}
		}
		cr.Results = len(order)
		sort.SliceStable(order, func(i, j int) bool { return matched[order[i]] > matched[order[j]] })
		out = append(out, score(cr, order[:min(k, len(order))]))
	}
	res := summarize(k, out, func(CaseResult) string { return "query" })
	res.NotSearched = slices.Sorted(maps.Keys(notSearched))
	return res, nil
}

// stopwords are the question words a keyword search would drop.
var stopwords = map[string]bool{}

func init() {
	for _, w := range strings.Fields(`about after again also been before being both could does doing done during each
		every from have having here into just more most much never once only other over same should some still such
		than that their them then there these they this those through under until very were what when where which
		while whom whose will with would your`) {
		stopwords[w] = true
	}
}

// Keywords are the words of text an agent would search for one at a time:
// lower-cased, trimmed of surrounding punctuation, at least four letters,
// not a stopword, each once.
func Keywords(text string) []string {
	var out []string
	seen := map[string]bool{}
	for _, f := range strings.Fields(strings.ToLower(text)) {
		w := strings.Trim(f, `?.,!;:()"'`)
		if len(w) < 4 || stopwords[w] || seen[w] {
			continue
		}
		seen[w] = true
		out = append(out, w)
	}
	return out
}
