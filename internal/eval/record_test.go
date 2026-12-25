package eval

import (
	"strings"
	"testing"
)

func TestEvalRecordJudge(t *testing.T) {
	t.Parallel()
	const base = `{"date":"2026-12-24T00:00:00Z","mean_recall":1.0}`
	for _, tc := range []struct {
		name      string
		lines     []string
		run       Record
		margin    float64
		dropped   bool
		date, err string
	}{
		{"first run has no baseline", nil, Record{MeanRecall: 0.5}, 0.03, false, "", ""},
		{"below baseline minus margin is dropped", []string{base}, Record{MeanRecall: 0.74}, 0.25, true, "2026-12-24T00:00:00Z", ""},
		{"at exactly baseline minus margin is not dropped", []string{base}, Record{MeanRecall: 0.75}, 0.25, false, "2026-12-24T00:00:00Z", ""},
		{"dropped line is never the baseline", []string{
			`{"date":"2026-12-23T00:00:00Z","mean_recall":0.5}`,
			`{"date":"2026-12-24T00:00:00Z","mean_recall":0.9,"dropped":true}`,
		}, Record{MeanRecall: 0.75}, 0.25, false, "2026-12-23T00:00:00Z", ""},
		{"mixed line is never the baseline", []string{
			`{"date":"2026-12-23T00:00:00Z","mean_recall":1.0}`,
			`{"date":"2026-12-24T00:00:00Z","mean_recall":0.5,"rerank_fallback":2}`,
		}, Record{MeanRecall: 0.8}, 0.03, true, "2026-12-23T00:00:00Z", ""},
		{"mixed run far below baseline is not dropped", []string{base}, Record{MeanRecall: 0.1, RerankFallback: 2}, 0.03, false, "", ""},
		{"malformed line is refused", []string{"{not json"}, Record{MeanRecall: 0.75}, 0.25, false, "", "record line 1"},
		{"mixed run on a malformed file is refused", []string{"{not json"}, Record{MeanRecall: 0.1, RerankFallback: 2}, 0.03, false, "", "record line 1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dropped, baseline, err := JudgeRecord(tc.lines, tc.run, tc.margin)
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) || dropped || baseline != nil {
					t.Fatalf("dropped %v, baseline %v, err %v; want %q", dropped, baseline, err, tc.err)
				}
				return
			}
			date := ""
			if baseline != nil {
				date = baseline.Date
			}
			if err != nil || dropped != tc.dropped || date != tc.date {
				t.Fatalf("dropped %v, baseline date %q, err %v; want %v, %q, nil", dropped, date, err, tc.dropped, tc.date)
			}
		})
	}
}
