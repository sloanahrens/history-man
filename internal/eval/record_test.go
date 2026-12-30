package eval

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestEvalRecordJudge(t *testing.T) {
	t.Parallel()
	day := func(d string) string { return d + "T00:00:00Z" }
	at := func(d string, mean float64) Record { return Record{Date: day(d), Set: "s", K: 6, MeanRecall: mean} }
	run := func(mean float64) Record { return Record{Set: "s", K: 6, MeanRecall: mean} }
	base := func(median float64, n int, first, last string) *MedianBaseline {
		return &MedianBaseline{Median: median, N: n, First: day(first), Last: day(last)}
	}
	file := func(t *testing.T, recs ...Record) []string {
		t.Helper()
		var lines []string
		for _, r := range recs {
			b, err := json.Marshal(r)
			if err != nil {
				t.Fatal(err)
			}
			lines = append(lines, string(b))
		}
		return lines
	}
	decline := file(t, at("2026-12-18", 0.90), at("2026-12-19", 0.88), at("2026-12-20", 0.86), at("2026-12-21", 0.84),
		at("2026-12-22", 0.82), at("2026-12-23", 0.80), at("2026-12-24", 0.78))
	// left holds records that must not count: dropped, mixed, other set, other k, no set.
	left := file(t, Record{Date: day("2026-12-24"), Set: "s", K: 6, MeanRecall: 0.2, Dropped: true},
		Record{Date: day("2026-12-24"), Set: "s", K: 6, MeanRecall: 0.2, RerankFallback: 2},
		Record{Date: day("2026-12-24"), Set: "other", K: 6, MeanRecall: 0.2},
		Record{Date: day("2026-12-24"), Set: "s", K: 3, MeanRecall: 0.2},
		Record{Date: day("2026-12-24"), K: 6, MeanRecall: 0.2})
	for _, tc := range []struct {
		name    string
		lines   []string
		run     Record
		margin  float64
		dropped bool
		want    *MedianBaseline
		err     string
	}{
		{"first run has no baseline", nil, run(0.5), 0.03, false, nil, ""},
		{"below baseline minus margin is dropped", file(t, at("2026-12-24", 1.0)), run(0.74), 0.25, true, base(1.0, 1, "2026-12-24", "2026-12-24"), ""},
		{"at exactly baseline minus margin is not dropped", file(t, at("2026-12-24", 1.0)), run(0.75), 0.25, false, base(1.0, 1, "2026-12-24", "2026-12-24"), ""},
		{"slow decline the last record would pass is dropped", decline, run(0.79), 0.03, true, base(0.84, 7, "2026-12-18", "2026-12-24"), ""},
		{"even count takes the mean of the two middle values", file(t, at("2026-12-23", 0.5), at("2026-12-24", 0.75)), run(0.59), 0.03, true, base(0.625, 2, "2026-12-23", "2026-12-24"), ""},
		{"only the last 7 of more records count", file(t,
			at("2026-12-17", 0.5), at("2026-12-18", 0.2), at("2026-12-19", 0.4), at("2026-12-20", 0.6),
			at("2026-12-21", 0.8), at("2026-12-22", 0.9), at("2026-12-23", 1.0), at("2026-12-24", 1.0)), run(0.75), 0.03, true, base(0.8, 7, "2026-12-18", "2026-12-24"), ""},
		{"dropped, mixed, other-set, other-k and no-set records are left out", append(file(t, at("2026-12-23", 0.9)), left...), run(0.85), 0.03, true, base(0.9, 1, "2026-12-23", "2026-12-23"), ""},
		{"mixed run is compared with nothing", file(t, at("2026-12-24", 1.0)), Record{Set: "s", K: 6, MeanRecall: 0.1, RerankFallback: 2}, 0.03, false, nil, ""},
		{"malformed line is refused", []string{"{not json"}, run(0.75), 0.25, false, nil, "record line 1"},
		{"malformed line after a comparable record is refused", append(file(t, at("2026-12-24", 1.0)), "{not json"), run(0.75), 0.25, false, nil, "record line 2"},
		{"malformed line is refused even for a mixed run", []string{"{not json"}, Record{MeanRecall: 0.1, RerankFallback: 2}, 0.03, false, nil, "record line 1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			j, err := JudgeRecord(tc.lines, tc.run, tc.margin)
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) || j.Dropped || j.Baseline != nil {
					t.Fatalf("judgement %+v, err %v; want error %q", j, err, tc.err)
				}
				return
			}
			if err != nil || j.Dropped != tc.dropped || !sameBaseline(j.Baseline, tc.want) {
				t.Fatalf("dropped %v, baseline %s, err %v; want dropped %v, baseline %s", j.Dropped, show(j.Baseline), err, tc.dropped, show(tc.want))
			}
		})
	}
}

// sameBaseline matches two baselines, or two nils.
func sameBaseline(got, want *MedianBaseline) bool {
	return got == want || got != nil && want != nil && *got == *want
}

// show prints a baseline by value, since a pointer would print as an address.
func show(b *MedianBaseline) string {
	if b == nil {
		return "nil"
	}
	return fmt.Sprintf("%+v", *b)
}

// TestEvalSetID: the id ignores line numbers, and changes with the order of the
// cases and with any question, expected id, bead or filter value.
func TestEvalSetID(t *testing.T) {
	t.Parallel()
	query := `{"query":"dolt hang","expected":["gt-1","gt-2"],"filters":{"rig":["gt"],"priority":0}}`
	change := `{"change":"gt:` + strings.Repeat("a", 40) + `..` + strings.Repeat("b", 40) + `","bead":["gt-3"],"expected":["gt:gt-4"]}`
	golden := query + "\n" + change + "\n"
	id := func(t *testing.T, text string) string {
		t.Helper()
		cases, err := Parse(strings.NewReader(text), "golden")
		if err != nil {
			t.Fatal(err)
		}
		return SetID(cases)
	}
	want := id(t, golden)
	if got := id(t, golden); got != want {
		t.Fatalf("two parses of the same cases gave %s and %s", want, got)
	}
	if got := id(t, "# a comment\n\n"+golden); got != want {
		t.Fatalf("the same cases on other line numbers gave %s; want %s", got, want)
	}
	if got := id(t, change+"\n"+query+"\n"); got == want {
		t.Fatal("the same cases in another order gave the same id")
	}
	for _, tc := range []struct {
		name, old, new string
	}{
		{"query", `"dolt hang"`, `"dolt hangs"`},
		{"expected id", `"gt-1"`, `"gt-9"`},
		{"bead", `["gt-3"]`, `["gt-5"]`},
		{"change rig", `"change":"gt:`, `"change":"hq:`},
		{"change range", strings.Repeat("b", 40), strings.Repeat("c", 40)},
		{"change expected id", `"gt:gt-4"`, `"gt:gt-6"`},
		{"filter rig", `["gt"]`, `["hq"]`},
		{"filter kind added", `"rig":["gt"]`, `"rig":["gt"],"kind":["bead"]`},
		{"priority value", `"priority":0`, `"priority":1`},
		{"priority unset", `,"priority":0`, ``},
	} {
		t.Run(tc.name+" differs", func(t *testing.T) {
			t.Parallel()
			if got := id(t, strings.Replace(golden, tc.old, tc.new, 1)); got == want {
				t.Fatalf("changing %s left the id %s", tc.name, got)
			}
		})
	}
}
