package eval

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// Record is one line of an eval --record file; Dropped marks a run below its baseline.
// Set is the question set the run scored (SetID).
type Record struct {
	Date           string  `json:"date"`
	Cases          int     `json:"cases"`
	Set            string  `json:"set,omitempty"`
	K              int     `json:"k"`
	MeanRecall     float64 `json:"mean_recall"`
	Seconds        float64 `json:"seconds"`
	RerankPrimary  int     `json:"rerank_primary"`
	RerankFallback int     `json:"rerank_fallback"`
	Dropped        bool    `json:"dropped,omitempty"`
}

// Mixed reports whether the fallback reranker answered any call of the run.
func (r Record) Mixed() bool { return r.RerankFallback > 0 }

// SetID is the hex SHA-256 over each case's query, change, beads, expected ids
// and filters, in order; line numbers are left out. %v prints a change as
// rig:range and a nil one as <nil>; priority and dates hash by value, unset apart.
func SetID(cases []Case) string {
	h := sha256.New()
	for _, c := range cases {
		f := c.Filters
		fmt.Fprintf(h, "%q %v %q %q\n", c.Query, c.Change, c.Beads, c.Expected)
		fmt.Fprintf(h, "%q %q %q %q %q %q %q %q %q %s %s %s %t\n", f.Rigs, f.Kinds, f.Statuses, f.Labels, f.Paths, f.Types,
			f.DocRigs, f.Beads, f.ExcludePatchIDs, optional(f.Priority), optional(f.Since), optional(f.Until), f.IncludeDeleted)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// optional is the value a pointer points to, or "nil" when it is nil.
func optional[T any](p *T) string {
	if p == nil {
		return "nil"
	}
	return fmt.Sprint(*p)
}

// baselineWindow is how many comparable records the median is over, at most.
const baselineWindow = 7

// MedianBaseline is the median mean recall a run is judged against: over N
// comparable records, the first and last of them dated First and Last.
type MedianBaseline struct {
	Median      float64
	N           int
	First, Last string
}

// Judgement is how a run compares with its record file. Baseline is nil when
// nothing was compared: no comparable record, or a mixed run. Held counts the
// records the file holds.
type Judgement struct {
	Dropped  bool
	Baseline *MedianBaseline
	Held     int
}

// JudgeRecord judges run against the records in lines. The baseline is the
// median mean recall of the last 7 comparable records: neither dropped nor
// mixed, with run's set and k. A run below that median minus margin is dropped.
// Every line is parsed before anything is judged, so a bad line is refused even
// for a mixed run, which is compared with nothing.
func JudgeRecord(lines []string, run Record, margin float64) (Judgement, error) {
	var recs []Record
	for i, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var rec Record
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			return Judgement{}, fmt.Errorf("record line %d: %w", i+1, err)
		}
		recs = append(recs, rec)
	}
	j := Judgement{Held: len(recs)}
	if run.Mixed() {
		return j, nil
	}
	var same []Record
	for _, rec := range recs {
		if comparableTo(rec, run) {
			same = append(same, rec)
		}
	}
	if len(same) == 0 {
		return j, nil
	}
	same = same[max(0, len(same)-baselineWindow):]
	j.Baseline = &MedianBaseline{Median: median(same), N: len(same), First: same[0].Date, Last: same[len(same)-1].Date}
	j.Dropped = run.MeanRecall < j.Baseline.Median-margin
	return j, nil
}

// comparableTo reports whether rec may be judged against run. A record with no
// set predates sets, so it is never comparable.
func comparableTo(rec, run Record) bool {
	return rec.Set != "" && rec.Set == run.Set && rec.K == run.K && !rec.Dropped && !rec.Mixed()
}

// median is the middle mean recall of recs, or the mean of the two middle ones.
func median(recs []Record) float64 {
	m := make([]float64, len(recs))
	for i, r := range recs {
		m[i] = r.MeanRecall
	}
	slices.Sort(m)
	n := len(m)
	if n%2 == 1 {
		return m[n/2]
	}
	return (m[n/2-1] + m[n/2]) / 2
}
