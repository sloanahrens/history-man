package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sloanahrens/history-man/internal/eval"
	"github.com/sloanahrens/history-man/internal/provider"
	"github.com/sloanahrens/history-man/internal/store"
)

// Each run appends one line with the eight fields, set among them, and a second run adds a second line.
func TestEvalRecordAppendsOneLinePerRun(t *testing.T) {
	seeded(t)
	golden := twoCaseGolden(t)
	set := twoCaseSet(t)
	rec := filepath.Join(t.TempDir(), "rec.jsonl")
	before := time.Now().UTC().Truncate(time.Second) // RFC 3339 keeps whole seconds
	for run := 1; run <= 2; run++ {
		var out, errb bytes.Buffer
		if code := Run([]string{"eval", "--golden", golden, "--record", rec}, &out, &errb); code != 0 {
			t.Fatalf("run %d: exit %d\n%s%s", run, code, out.String(), errb.String())
		}
	}
	b, err := os.ReadFile(rec)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("record has %d lines, want 2:\n%s", len(lines), b)
	}
	for _, line := range lines {
		var fields map[string]json.RawMessage
		var got evalRecord
		if err := json.Unmarshal([]byte(line), &fields); err != nil || len(fields) != 8 {
			t.Fatalf("line %q: want 8 fields (%v)", line, err)
		}
		if err := json.Unmarshal([]byte(line), &got); err != nil {
			t.Fatal(err)
		}
		if date, err := time.Parse(time.RFC3339, got.Date); err != nil || !strings.HasSuffix(got.Date, "Z") || date.Before(before) {
			t.Fatalf("date %q: want UTC RFC 3339 at or after %s (%v)", got.Date, before, err)
		}
		if got.Cases != 2 || got.K != 6 || got.MeanRecall != 0.75 || got.Seconds <= 0 || got.RerankPrimary != 0 || got.RerankFallback != 0 || got.Set != set {
			t.Fatalf("line %+v: want 2 cases at k 6, set %s, mean 0.75, timed, no rerank counts from the stub", got, set)
		}
	}
}

// A change case whose commits are gone fails the run: exit 2, and the record file,
// created first, holds no line.
func TestEvalRecordQueryErrorAddsNoLine(t *testing.T) {
	seeded(t)
	gone := strings.Repeat("0", 40)
	golden := filepath.Join(t.TempDir(), "g.jsonl")
	if err := os.WriteFile(golden, []byte(`{"change":"gt:`+gone+`..`+gone+`","expected":["gt:gt-2"]}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rec := filepath.Join(t.TempDir(), "rec.jsonl")
	var out, errb bytes.Buffer
	if code := Run([]string{"eval", "--golden", golden, "--record", rec}, &out, &errb); code != 2 {
		t.Fatalf("exit %d; want 2\n%s%s", code, out.String(), errb.String())
	}
	if b, err := os.ReadFile(rec); err != nil || len(b) != 0 {
		t.Fatalf("record = %q (%v); want no line", b, err)
	}
}

// A record path that cannot be opened, and a flag the record cannot honor, exit 2
// before any case is scored: no file is created and nothing is written. These need
// no database, since they stop before the store opens.
func TestEvalRecordRefusalsExit2AndWriteNothing(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"missing directory", []string{"--record", filepath.Join(dir, "missing", "rec.jsonl")}},
		{"directory path", []string{"--record", dir}},
		{"with baseline", []string{"--record", filepath.Join(dir, "rec.jsonl"), "--baseline", "bd"}},
		{"with scrub-compare", []string{"--record", filepath.Join(dir, "rec.jsonl"), "--scrub-compare"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var out, errb bytes.Buffer
			code := Run(append([]string{"eval", "--builtin"}, tc.args...), &out, &errb)
			if code != 2 || out.Len() != 0 || !strings.Contains(errb.String(), "--record") {
				t.Fatalf("exit %d stdout %q stderr %q; want exit 2 naming --record", code, out.String(), errb.String())
			}
			if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
				t.Fatalf("%d entries in %s (%v); want none created", len(entries), dir, err)
			}
		})
	}
}

// The line takes the reranker's counts when it reports them, and 0 when it does
// not. The times are fixed, so the seconds and the date are exact.
func TestEvalRecordCountsRerankerCalls(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 25, 8, 3, 0, 0, time.UTC)
	res := eval.Result{K: 6, MeanRecall: 0.5, Cases: []eval.CaseResult{{}, {}}}
	for _, tc := range []struct {
		name      string
		rr        provider.Reranker
		primary   int
		secondary int
	}{
		{"fallback reranker", countingReranker{primary: 3, secondary: 1}, 3, 1},
		{"no counts", calledReranker{n: 4}, 0, 0},
	} {
		got := newEvalRecord(start, start.Add(1500*time.Millisecond), res, tc.rr)
		want := evalRecord{Date: "2026-12-25T08:03:00Z", Cases: 2, K: 6, MeanRecall: 0.5, Seconds: 1.5, RerankPrimary: tc.primary, RerankFallback: tc.secondary}
		if got != want {
			t.Fatalf("%s: got %+v, want %+v", tc.name, got, want)
		}
	}
}

// A run the fallback reranker answered in part exits 1 naming its calls; a run the
// primary answered alone is not mixed.
func TestEvalRecordFallbackRunExits1(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 25, 8, 3, 0, 0, time.UTC)
	res := eval.Result{K: 6, MeanRecall: 0.5, Cases: []eval.CaseResult{{}, {}}}
	line := newEvalRecord(start, start, res, countingReranker{primary: 3, secondary: 1})
	var ee ExitError
	if err := mixedRecordErr(line); !line.Mixed() || !errors.As(err, &ee) || ee.Code != 1 || !strings.Contains(err.Error(), "1 of 4 rerank calls") {
		t.Fatalf("mixed %v, err %v; want mixed, exit 1 naming 1 of 4 rerank calls", line.Mixed(), err)
	}
	if newEvalRecord(start, start, res, countingReranker{primary: 4}).Mixed() {
		t.Fatal("a run the primary answered alone is mixed; want not mixed")
	}
}

// scoredReranker scores every candidate 1 and reports the given counts, as a
// composite reranker does for the calls each provider answered.
type scoredReranker struct{ primary, secondary int }

func (scoredReranker) Model() string { return "scored" }

func (scoredReranker) Rerank(_ context.Context, _ string, docs []string) ([]float64, error) {
	scores := make([]float64, len(docs))
	for i := range scores {
		scores[i] = 1
	}
	return scores, nil
}

func (c scoredReranker) Counts() (int, int) { return c.primary, c.secondary }

// Through runEval: a run the fallback answered in no call or in some calls is
// judged as usual, and a run it answered in part or in full exits 1 naming its
// calls and returns its result. Each appends one line that is not dropped, even
// where the seeded baseline (1.0) would drop it if it were compared.
func TestEvalRecordRunEvalMixed(t *testing.T) {
	seeded(t)
	cases, err := eval.Load(twoCaseGolden(t))
	if err != nil {
		t.Fatal(err)
	}
	baseline := fmt.Sprintf(`{"date":"2026-12-24T00:00:00Z","set":%q,"k":6,"mean_recall":1.0}`+"\n", eval.SetID(cases))
	for _, tc := range []struct {
		name   string
		rr     scoredReranker
		before string // the record file before the run
		naming string // in the exit 1 message; empty for no error
	}{
		{"no fallback call", scoredReranker{primary: 4}, "", ""},
		{"one of N calls fallback", scoredReranker{primary: 3, secondary: 1}, baseline, "1 of 4 rerank calls"},
		{"all N calls fallback", scoredReranker{secondary: 4}, baseline, "4 of 4 rerank calls"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := filepath.Join(t.TempDir(), "rec.jsonl")
			if err := os.WriteFile(rec, []byte(tc.before), 0o644); err != nil {
				t.Fatal(err)
			}
			res, err := runEval(context.Background(), &Output{}, cases, 6, rec, 0.03, func(*deps) (provider.Reranker, error) { return tc.rr, nil })
			var ee ExitError
			if tc.naming == "" && err != nil || tc.naming != "" && (!errors.As(err, &ee) || ee.Code != 1 || !strings.Contains(err.Error(), tc.naming)) {
				t.Fatalf("err %v; want no error, or exit 1 naming %q", err, tc.naming)
			}
			if len(res.Cases) != 2 {
				t.Fatalf("result has %d cases; want the run's 2 returned", len(res.Cases))
			}
			b, err := os.ReadFile(rec)
			lines := strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
			var got evalRecord
			if err != nil || len(lines) != strings.Count(tc.before, "\n")+1 || json.Unmarshal([]byte(lines[len(lines)-1]), &got) != nil {
				t.Fatalf("record %q (%v); want one line appended", b, err)
			}
			if got.Dropped || got.RerankPrimary != tc.rr.primary || got.RerankFallback != tc.rr.secondary {
				t.Fatalf("line %+v; want not dropped, counts %d and %d", got, tc.rr.primary, tc.rr.secondary)
			}
		})
	}
}

// lockState says whether store.SyncLock is free, for a failure message.
func lockState() string {
	d, err := loadDeps(context.Background())
	if err != nil {
		return "unknown: " + err.Error()
	}
	defer d.store.Close()
	release, ok, err := d.store.TryLock(context.Background(), store.SyncLock)
	switch {
	case err != nil:
		return "unknown: " + err.Error()
	case !ok:
		return "held"
	}
	release()
	return "free"
}

// failure words a lock test's failed command with its exit, stderr and the lock state.
func failure(cmd []string, code int, out, errb *bytes.Buffer) string {
	return fmt.Sprintf("hm %s: exit %d\nstderr: %s\nstdout: %s\nsync lock: %s", strings.Join(cmd, " "), code, errb, out, lockState())
}

// With another session holding the sync lock, --record exits 3 and names the
// running sync or reindex, and the record file is not created: no run starts.
// A sync started meanwhile reports skipped, as it does beside another sync.
func TestEvalRecordLockHeldExits3(t *testing.T) {
	seeded(t)
	d, err := loadDeps(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer d.store.Close()
	release, ok, err := d.store.TryLock(context.Background(), store.SyncLock)
	if err != nil || !ok {
		t.Fatalf("take store.SyncLock for the test: held %v, error %v; want free and taken", ok, err)
	}
	defer release()
	rec := filepath.Join(t.TempDir(), "rec.jsonl")
	cmd := []string{"eval", "--builtin", "--record", rec}
	var out, errb bytes.Buffer
	if code := Run(cmd, &out, &errb); code != 3 || !strings.Contains(errb.String(), "sync or reindex") {
		t.Fatalf("want exit 3 naming the sync or reindex\n%s", failure(cmd, code, &out, &errb))
	}
	if _, err := os.Stat(rec); !os.IsNotExist(err) {
		t.Fatalf("record file: %v; want none created\n%s", err, failure(cmd, 3, &out, &errb))
	}
	cmd = []string{"sync", "--json"}
	out.Reset()
	errb.Reset()
	if code := Run(cmd, &out, &errb); code != 0 || !strings.Contains(out.String(), `"skipped": "another hm sync or reindex is running"`) {
		t.Fatalf("want exit 0 reporting skipped while the lock is held\n%s", failure(cmd, code, &out, &errb))
	}
}

// A successful --record run releases the sync lock, so another session can take it.
// It scores its own golden file of query cases: the built-in set has change cases
// for rig gastown, which the test town does not have.
func TestEvalRecordReleasesSyncLock(t *testing.T) {
	seeded(t)
	golden := filepath.Join(t.TempDir(), "g.jsonl")
	if err := os.WriteFile(golden, []byte("{\"query\":\"dolt hang\",\"expected\":[\"gt-1\"]}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rec := filepath.Join(t.TempDir(), "rec.jsonl")
	cmd := []string{"eval", "--golden", golden, "--record", rec}
	var out, errb bytes.Buffer
	if code := Run(cmd, &out, &errb); code != 0 {
		t.Fatalf("want exit 0\n%s", failure(cmd, code, &out, &errb))
	}
	b, err := os.ReadFile(rec)
	lines := strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
	var got evalRecord
	if err != nil || len(lines) != 1 || json.Unmarshal([]byte(lines[0]), &got) != nil || got.Cases != 1 {
		t.Fatalf("record %q (%v): want one line with cases 1\n%s", b, err, failure(cmd, 0, &out, &errb))
	}
	if s := lockState(); s != "free" {
		t.Fatalf("hm %s exited 0 but the sync lock is %s; want free\nstderr: %s", strings.Join(cmd, " "), s, errb.String())
	}
}

// Below the median baseline minus --margin records dropped and exits 1, naming the
// median, its record count and dates; at exactly that margin it exits 0.
func TestEvalRecordDropExits1AtMarginExits0(t *testing.T) {
	seeded(t)
	golden := twoCaseGolden(t)
	set := twoCaseSet(t)
	baseline := fmt.Sprintf(`{"date":"2026-12-23T00:00:00Z","set":%q,"k":6,"mean_recall":1.0}`+"\n"+
		`{"date":"2026-12-24T00:00:00Z","set":%q,"k":6,"mean_recall":1.0}`+"\n", set, set)
	for _, tc := range []struct {
		name, margin string
		code         int
		drop         bool
	}{
		{"at exactly baseline minus margin is not dropped", "0.25", 0, false},
		{"below baseline minus margin is dropped", "0.20", 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := filepath.Join(t.TempDir(), "rec.jsonl")
			if err := os.WriteFile(rec, []byte(baseline), 0o644); err != nil {
				t.Fatal(err)
			}
			cmd := []string{"eval", "--golden", golden, "--record", rec, "--margin", tc.margin}
			var out, errb bytes.Buffer
			if code := Run(cmd, &out, &errb); code != tc.code {
				t.Fatalf("want exit %d\n%s", tc.code, failure(cmd, code, &out, &errb))
			}
			b, err := os.ReadFile(rec)
			lines := strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
			var got evalRecord
			if err != nil || len(lines) != 3 || json.Unmarshal([]byte(lines[2]), &got) != nil || got.Dropped != tc.drop || got.Set != set {
				t.Fatalf("record %q (%v), dropped %v; want three lines, the last set %s and dropped %v\n%s", b, err, got.Dropped, set, tc.drop, failure(cmd, tc.code, &out, &errb))
			}
			if tc.drop {
				if !strings.Contains(out.String(), "mean recall@6 = 0.75 (n=2)") {
					t.Fatalf("stdout lacks the result\n%s", failure(cmd, tc.code, &out, &errb))
				}
				for _, want := range []string{"mean recall 0.7500 on " + got.Date, "median 1.0000 over 2 comparable records", "2026-12-23T00:00:00Z to 2026-12-24T00:00:00Z", "minus margin 0.20"} {
					if !strings.Contains(errb.String(), want) {
						t.Fatalf("stderr %q lacks %q\n%s", errb.String(), want, failure(cmd, tc.code, &out, &errb))
					}
				}
			}
		})
	}
}

// fakeLocker stands in for *store.Store, so the lock take runs without a database.
// It takes the lock when free, reports it held otherwise, or fails with err.
type fakeLocker struct {
	free     bool
	err      error
	key      int64
	released int
}

func (f *fakeLocker) TryLock(_ context.Context, key int64) (func(), bool, error) {
	f.key = key
	if f.err != nil {
		return nil, false, f.err
	}
	if !f.free {
		return nil, false, nil
	}
	return func() { f.released++ }, true, nil
}

// takeRecordLock exits 2 naming the sync lock on a database error, exits 3 when the
// lock is held, and returns a release that frees the lock when it is taken.
func TestEvalRecordLockErrorAndHeldExit(t *testing.T) {
	t.Parallel()
	t.Run("database error exits 2", func(t *testing.T) {
		t.Parallel()
		f := &fakeLocker{err: errors.New("connection refused")}
		release, err := takeRecordLock(context.Background(), f)
		var ee ExitError
		if release != nil || !errors.As(err, &ee) || ee.Code != 2 || !strings.Contains(err.Error(), "sync lock") || !strings.Contains(err.Error(), "connection refused") {
			t.Fatalf("release %v, err %v; want exit 2 naming the sync lock and the database error", release != nil, err)
		}
	})
	t.Run("held exits 3", func(t *testing.T) {
		t.Parallel()
		f := &fakeLocker{}
		release, err := takeRecordLock(context.Background(), f)
		var ee ExitError
		if release != nil || !errors.As(err, &ee) || ee.Code != 3 || !strings.Contains(err.Error(), "sync or reindex") {
			t.Fatalf("release %v, err %v; want exit 3 naming the running sync or reindex", release != nil, err)
		}
	})
	t.Run("free takes store.SyncLock and releases it", func(t *testing.T) {
		t.Parallel()
		f := &fakeLocker{free: true}
		release, err := takeRecordLock(context.Background(), f)
		if err != nil || release == nil || f.key != store.SyncLock {
			t.Fatalf("release %v, err %v, key %#x; want a release for store.SyncLock", release != nil, err, f.key)
		}
		release()
		if f.released != 1 {
			t.Fatalf("released %d times; want 1", f.released)
		}
	})
}

// twoCaseGolden writes the two query cases the stub scores at mean recall 0.75.
func twoCaseGolden(t *testing.T) string {
	t.Helper()
	golden := filepath.Join(t.TempDir(), "g.jsonl")
	if err := os.WriteFile(golden, []byte("{\"query\":\"dolt hang\",\"expected\":[\"gt-1\"]}\n{\"query\":\"witness\",\"expected\":[\"gt-2\",\"gt-9\"]}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return golden
}

// twoCaseSet is the question set of twoCaseGolden, the set a run of it records.
func twoCaseSet(t *testing.T) string {
	t.Helper()
	cases, err := eval.Load(twoCaseGolden(t))
	if err != nil {
		t.Fatal(err)
	}
	return eval.SetID(cases)
}

// A dropped run prints its JSON result as a passing run does, then exits 1.
func TestEvalRecordDropPrintsJSONExits1(t *testing.T) {
	seeded(t)
	rec := filepath.Join(t.TempDir(), "rec.jsonl")
	if err := os.WriteFile(rec, []byte(fmt.Sprintf(`{"date":"2026-12-24T00:00:00Z","set":%q,"k":6,"mean_recall":1.0}`+"\n", twoCaseSet(t))), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := []string{"eval", "--golden", twoCaseGolden(t), "--record", rec, "--margin", "0.2", "--json"}
	var out, errb bytes.Buffer
	var got eval.Result
	if code := Run(cmd, &out, &errb); code != 1 || json.Unmarshal(out.Bytes(), &got) != nil || got.MeanRecall != 0.75 || len(got.Cases) != 2 {
		t.Fatalf("want exit 1 with the result on stdout\n%s", failure(cmd, code, &out, &errb))
	}
}

// A run after a dropped line is judged against the median of the undropped 0.75, not
// the dropped 0.99 that would flag it, so it exits 0 and appends a line not dropped.
func TestEvalRecordRecoveryAfterDropExits0(t *testing.T) {
	seeded(t)
	rec := filepath.Join(t.TempDir(), "rec.jsonl")
	set := twoCaseSet(t)
	if err := os.WriteFile(rec, []byte(fmt.Sprintf(`{"set":%q,"k":6,"mean_recall":0.75}`+"\n"+`{"set":%q,"k":6,"mean_recall":0.99,"dropped":true}`+"\n", set, set)), 0o644); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	if code := Run([]string{"eval", "--golden", twoCaseGolden(t), "--record", rec}, &out, &errb); code != 0 {
		t.Fatalf("exit %d; want 0\n%s", code, errb.String())
	}
	b, err := os.ReadFile(rec)
	lines := strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
	if err != nil || len(lines) != 3 || strings.Contains(lines[2], "dropped") {
		t.Fatalf("record %q (%v); want a third line that is not dropped", b, err)
	}
}

// A record file holding only other-set records exits 0, says on stderr that nothing
// was compared, and gains a line that is not dropped. An empty file says nothing of the kind.
func TestEvalRecordNoComparableRecordSaysSo(t *testing.T) {
	seeded(t)
	const note = "no earlier record has this question set and k 6, so nothing was compared"
	set := twoCaseSet(t)
	for _, before := range []string{`{"date":"2026-12-24T00:00:00Z","set":"other","k":6,"mean_recall":1.0}` + "\n", ""} {
		rec := filepath.Join(t.TempDir(), "rec.jsonl")
		if err := os.WriteFile(rec, []byte(before), 0o644); err != nil {
			t.Fatal(err)
		}
		cmd := []string{"eval", "--golden", twoCaseGolden(t), "--record", rec}
		var out, errb bytes.Buffer
		code := Run(cmd, &out, &errb)
		b, err := os.ReadFile(rec)
		lines := strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
		var got evalRecord
		if code != 0 || strings.Contains(errb.String(), note) != (before != "") || err != nil || len(lines) != strings.Count(before, "\n")+1 || json.Unmarshal([]byte(lines[len(lines)-1]), &got) != nil || got.Dropped || got.Set != set {
			t.Fatalf("record %q (%v), stderr %q; want exit 0, the note only when the file held records, and one line appended that is not dropped\n%s", b, err, errb.String(), failure(cmd, code, &out, &errb))
		}
	}
}

// --margin NaN, a negative margin and one above 1 exit 2 naming --margin before
// any case is scored, and create no record file.
func TestEvalRecordMarginRefusalsExit2(t *testing.T) {
	t.Parallel()
	for _, margin := range []string{"NaN", "-0.1", "1.5"} {
		dir := t.TempDir()
		var out, errb bytes.Buffer
		code := Run([]string{"eval", "--builtin", "--record", filepath.Join(dir, "rec.jsonl"), "--margin", margin}, &out, &errb)
		entries, err := os.ReadDir(dir)
		if code != 2 || out.Len() != 0 || !strings.Contains(errb.String(), "--margin") || err != nil || len(entries) != 0 {
			t.Fatalf("--margin %s: exit %d, %d entries (%v); want exit 2 naming --margin and no file\n%s", margin, code, len(entries), err, errb.String())
		}
	}
}

// A --record file with a line that does not parse exits 2 naming the file and
// line 1, and the run appends nothing.
func TestEvalRecordMalformedFileExits2(t *testing.T) {
	seeded(t)
	rec := filepath.Join(t.TempDir(), "rec.jsonl")
	const content = "{not json\n"
	if err := os.WriteFile(rec, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	code := Run([]string{"eval", "--golden", twoCaseGolden(t), "--record", rec}, &out, &errb)
	if code != 2 || !strings.Contains(errb.String(), rec) || !strings.Contains(errb.String(), "record line 1") {
		t.Fatalf("exit %d; want 2 naming %s and record line 1\n%s", code, rec, errb.String())
	}
	if b, err := os.ReadFile(rec); err != nil || string(b) != content {
		t.Fatalf("record %q (%v); want unchanged", b, err)
	}
}
