package cli

import (
	"bytes"
	"context"
	"errors"
	"io"
	"regexp"
	"testing"
	"time"

	"github.com/sloanahrens/history-man/internal/config"
	"github.com/sloanahrens/history-man/internal/provider"
	"github.com/sloanahrens/history-man/internal/source"
	"github.com/sloanahrens/history-man/internal/source/beads"
	"github.com/sloanahrens/history-man/internal/source/docs"
	"github.com/sloanahrens/history-man/internal/store"
)

func runBehind(t *testing.T, args []string, roots []config.Root, srcs []source.Source, stats map[string]*store.SourceStat, statErr error, errW io.Writer) bool {
	t.Helper()
	env := newQueryEnv(&deps{cfg: config.Default(), roots: roots, sources: srcs}, func() {}, fakeRigStats{stats: stats, err: statErr})
	built := false
	env.reranker = func() (provider.Reranker, error) { built = true; return nil, errors.New("reranker down") }
	var out bytes.Buffer
	err := (&queryCommand{open: func(context.Context) (queryEnv, error) { return env, nil }}).run(context.Background(), args, &Output{W: &out, ErrW: errW})
	if err == nil || out.Len() != 0 {
		t.Fatalf("err %v, stdout %q", err, out.String())
	}
	return built
}

func TestQueryBehindOnStderr(t *testing.T) {
	t.Parallel()
	now := time.Now()
	stale := now.Add(-2 * time.Hour)
	gt := config.Root{Name: "gt", IsRig: true}
	one := []source.Source{beads.Beads{}}
	two := []source.Source{beads.Beads{}, docs.Docs{}}
	var manyRoots []config.Root
	manyStats := map[string]*store.SourceStat{}
	for _, n := range []string{"r1", "r2", "r3", "r4", "r5", "r6", "r7"} {
		manyRoots = append(manyRoots, config.Root{Name: n, IsRig: true})
		manyStats["beads/"+n] = &store.SourceStat{Source: "beads", Rig: n, RanAt: &stale}
	}
	age := `[0-9]+h[0-9]+m[0-9]+s ago`
	for _, tc := range []struct {
		name    string
		args    []string
		roots   []config.Root
		srcs    []source.Source
		stats   map[string]*store.SourceStat
		statErr error
		nilW    bool
		want    string
	}{
		{"stale and failing", []string{"dolt"}, []config.Root{gt}, two, map[string]*store.SourceStat{"beads/gt": {Source: "beads", Rig: "gt", RanAt: &stale}, "docs/gt": {Source: "docs", Rig: "gt", RanAt: &now, AttemptError: "bd list: exit 1"}},
			nil, false, `^hm: index behind: beads/gt \(last synced ` + age + `\), docs/gt \(latest sync failed\)\n$`},
		{"current is silent", []string{"dolt"}, []config.Root{gt}, two, map[string]*store.SourceStat{"beads/gt": {Source: "beads", Rig: "gt", RanAt: &now}, "docs/gt": {Source: "docs", Rig: "gt", RanAt: &now}},
			nil, false, `^$`},
		{"--rig counts only that rig", []string{"--rig", "gt", "dolt"}, []config.Root{gt, {Name: "om", IsRig: true}}, one, map[string]*store.SourceStat{"beads/gt": {Source: "beads", Rig: "gt", RanAt: &stale}, "beads/om": {Source: "beads", Rig: "om", RanAt: &stale}},
			nil, false, `^hm: index behind: beads/gt \(last synced ` + age + `\)\n$`},
		{"at most five pairs then and N more", []string{"dolt"}, manyRoots, one, manyStats, nil, false,
			`^hm: index behind: (beads/r[1-5] \(last synced ` + age + `\), ){5}and 2 more\n$`},
		{"stats error goes on", []string{"dolt"}, []config.Root{gt}, one, nil, errors.New("stats down"), false,
			`^hm: cannot tell whether the index is current: stats down\n$`},
		{"nil ErrW writes nothing", []string{"dolt"}, []config.Root{gt}, one, map[string]*store.SourceStat{"beads/gt": {Source: "beads", Rig: "gt", RanAt: &stale}}, nil, true, `^$`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var errb bytes.Buffer
			var w io.Writer = &errb
			if tc.nilW {
				w = nil
			}
			if !runBehind(t, tc.args, tc.roots, tc.srcs, tc.stats, tc.statErr, w) {
				t.Fatal("reranker not built")
			}
			if got := errb.String(); !regexp.MustCompile(tc.want).MatchString(got) {
				t.Fatalf("stderr %q; want %s", got, tc.want)
			}
		})
	}
}

func TestRunSetsErrW(t *testing.T) {
	Register("errprobe", func(_ context.Context, _ []string, out *Output) error { out.warn("probe"); return nil })
	var out, errb bytes.Buffer
	if code := Run([]string{"errprobe"}, &out, &errb); code != 0 || errb.String() != "probe\n" {
		t.Fatalf("exit %d stderr %q", code, errb.String())
	}
}
