package eval

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/sloanahrens/history-man/internal/model"
)

func TestKeywordsKeepTheDistinctiveWords(t *testing.T) {
	got := Keywords("Why does the Dolt server hang, on push? Dolt's GT_REFINERY gt-be0z")
	want := []string{"dolt", "server", "hang", "push", "dolt's", "gt_refinery", "gt-be0z"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q want %q", got, want)
	}
	if got := Keywords("when did we do it"); len(got) != 0 {
		t.Fatalf("stopwords and short words only: %q", got)
	}
}

// fakeBD answers each (rig, args) from a table and records every call.
type fakeBD struct {
	byArgs map[string][]string
	calls  []string
}

func (f *fakeBD) search(_ context.Context, rig string, args ...string) ([]string, int, error) {
	key := rig + " " + strings.Join(args, " ")
	f.calls = append(f.calls, key)
	ids := f.byArgs[key]
	return ids, 10 * len(ids), nil
}

func TestBaselineRanksByKeywordOverlapInTheAnswersRig(t *testing.T) {
	bd := &fakeBD{byArgs: map[string][]string{
		// "dolt" matches three titles, "hang" two descriptions; gt-1 matches both.
		"gt dolt":                 {"gt-3", "gt-1", "gt-9"},
		"gt --desc-contains hang": {"gt-1", "gt-7"},
		"gt --desc-contains dolt": {},
		"gt hang":                 {},
	}}
	cases := []Case{
		{Line: 1, Query: "dolt hang", Expected: []string{"gt:gt-1"}},
		{Line: 2, Query: "dolt hang", Expected: []string{"gt:gt-9"}},
		{Line: 3, Change: &Change{Rig: "gt", Range: "a..b"}, Expected: []string{"gt:gt-1"}},
	}
	r, err := Baseline(context.Background(), cases, 2, bd.search)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Cases) != 2 || r.ByType["change"].N != 0 {
		t.Fatalf("change cases have no bd equivalent and are skipped: %+v", r)
	}
	c := r.Cases[0]
	// gt-1 matched two keywords, so it leads; ties keep bd's first-seen order.
	if !reflect.DeepEqual(c.Got, []string{"gt:gt-1", "gt:gt-3"}) || c.Recall != 1 {
		t.Fatalf("%+v", c)
	}
	if c.Calls != 4 || c.ReadBytes != 50 || c.Results != 4 {
		t.Fatalf("an agent makes every call and reads every result: %+v", c)
	}
	if r.Cases[1].Recall != 0 || r.MeanRecall != 0.5 {
		t.Fatalf("gt-9 ranks below k=2: %+v", r)
	}
	for _, call := range bd.calls {
		if !strings.HasPrefix(call, "gt ") {
			t.Fatalf("searched outside the answer's rig: %q", call)
		}
	}
}

func TestBaselineRigComesFromTheFilterFirst(t *testing.T) {
	bd := &fakeBD{byArgs: map[string][]string{}}
	cases := []Case{{Line: 1, Query: "dolt", Expected: []string{"gt-1"}, Filters: model.Filter{Rigs: []string{"om"}}}}
	if _, err := Baseline(context.Background(), cases, 6, bd.search); err != nil {
		t.Fatal(err)
	}
	if len(bd.calls) != 2 || !strings.HasPrefix(bd.calls[0], "om ") {
		t.Fatalf("%q", bd.calls)
	}
	// Neither a filter nor a qualified expected id: there is no rig to search.
	if _, err := Baseline(context.Background(), []Case{{Line: 7, Query: "dolt", Expected: []string{"gt-1"}}}, 6, bd.search); err == nil || !strings.Contains(err.Error(), "line 7") {
		t.Fatalf("want a rig error naming the line: %v", err)
	}
}

func TestBaselineStopsOnSearchError(t *testing.T) {
	boom := func(context.Context, string, ...string) ([]string, int, error) { return nil, 0, errors.New("bd down") }
	if _, err := Baseline(context.Background(), []Case{{Line: 1, Query: "dolt", Expected: []string{"gt:gt-1"}}}, 6, boom); err == nil {
		t.Fatal("a failed search is not a miss")
	}
}

// A rig with no tracker is skipped and listed once; a case with none scores 0.
func TestBaselineSkipsRigWithNoTracker(t *testing.T) {
	search := func(_ context.Context, rig string, _ ...string) ([]string, int, error) {
		if rig == ".claude" {
			return nil, 0, fmt.Errorf("unknown rig %q: %w", rig, ErrNoTracker)
		}
		return []string{"gt-1"}, 10, nil
	}
	r, err := Baseline(context.Background(), []Case{
		{Line: 1, Query: "dolt", Expected: []string{"gt:gt-1"}, Filters: model.Filter{Rigs: []string{".claude", "gt"}}},
		{Line: 2, Query: "hang", Expected: []string{".claude:doc.md"}},
	}, 2, search)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(r.NotSearched, []string{".claude"}) || len(r.Cases) != 2 {
		t.Fatalf("NotSearched = %q, cases = %+v", r.NotSearched, r.Cases)
	}
	if r.Cases[0].Recall != 1 || r.Cases[1].Recall != 0 || r.Cases[0].Calls != 2 {
		t.Fatalf("recalls = %v, %v, calls = %d; want 1, 0, 2", r.Cases[0].Recall, r.Cases[1].Recall, r.Cases[0].Calls)
	}
}
