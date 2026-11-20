package jev

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sloanahrens/history-man/internal/provider"
)

const testKey = "sk-test-0123456789"

// fixture is a Reranker pointed at srv with a key file and ledger in temp dirs.
type fixture struct {
	rr     *Reranker
	ledger string
	warn   *strings.Builder
}

func newFixture(t *testing.T, srv *httptest.Server) fixture {
	t.Helper()
	dir := t.TempDir()
	keyFile := filepath.Join(dir, "jev.env")
	if err := os.WriteFile(keyFile, []byte("JEV_API_KEY="+testKey+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f := fixture{ledger: filepath.Join(dir, "runtime", "jev", "usage.jsonl"), warn: &strings.Builder{}}
	f.rr = &Reranker{
		URL:        srv.URL,
		ModelName:  "jev-1.13.0",
		KeyPaths:   []string{keyFile},
		LedgerPath: f.ledger,
		Warnings:   f.warn,
		Wait:       func(context.Context, time.Duration) error { return nil },
	}
	return f
}

// answerAll replies with noul = (n)/100 for every question asked, so the score
// of candidate n identifies it; ids come back in map (random) order on the wire.
// answerAll runs inside an httptest handler goroutine, where t.Fatal is not
// allowed: a decode failure is reported with t.Error and the request is
// failed, which the client sees as an error.
func answerAll(t *testing.T, w http.ResponseWriter, r *http.Request, in, out int) {
	t.Helper()
	var req request
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		t.Error(err)
		http.Error(w, "decode", http.StatusBadRequest)
		return
	}
	answers := map[string]any{}
	for id := range req.Questions {
		n, _ := strconv.Atoi(id)
		answers[id] = map[string]any{"type": "noul", "noul": float64(n) / 100}
	}
	json.NewEncoder(w).Encode(map[string]any{
		"model": "jev-1.13.0", "answers": answers,
		"usage": map[string]int{"input_tokens": in, "output_tokens": out},
	})
}

// The recorded request: one POST, the model, the state with numbered
// candidates, and one noul per candidate whose instruction spells the number.
func TestRerankSendsOneNoulPerCandidateInOneRequest(t *testing.T) {
	var bodies []string
	var auth, ctype, method string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method, auth, ctype = r.Method, r.Header.Get("Authorization"), r.Header.Get("Content-Type")
		var raw json.RawMessage
		json.NewDecoder(r.Body).Decode(&raw)
		bodies = append(bodies, string(raw))
		w.Write([]byte(`{"model":"jev-1.13.0","answers":{
			"2":{"type":"noul","noul":0.75},
			"1":{"type":"noul","noul":0.125},
			"3":{"type":"noul","noul":0.5}},
			"usage":{"input_tokens":321,"output_tokens":12}}`))
	}))
	defer srv.Close()
	f := newFixture(t, srv)

	scores, err := f.rr.Rerank(context.Background(), "dolt hang", []string{"apple pie", "dolt server hung", "gc pause"})
	if err != nil {
		t.Fatal(err)
	}
	if len(scores) != 3 || scores[0] != 0.125 || scores[1] != 0.75 || scores[2] != 0.5 {
		t.Fatalf("scores = %v, want [0.125 0.75 0.5] in candidate order", scores)
	}
	if len(bodies) != 1 {
		t.Fatalf("%d requests, want 1", len(bodies))
	}
	const want = `{"state":{"query":"dolt hang","candidates":[` +
		`{"n":1,"text":"apple pie"},{"n":2,"text":"dolt server hung"},{"n":3,"text":"gc pause"}]},` +
		`"model":"jev-1.13.0","questions":{` +
		`"1":{"type":"noul","instructions":"Candidate 1 answers the query"},` +
		`"2":{"type":"noul","instructions":"Candidate 2 answers the query"},` +
		`"3":{"type":"noul","instructions":"Candidate 3 answers the query"}}}`
	if bodies[0] != want {
		t.Fatalf("request body:\n got %s\nwant %s", bodies[0], want)
	}
	if method != http.MethodPost || auth != "Bearer "+testKey || ctype != "application/json" {
		t.Fatalf("method %q auth %q content-type %q", method, auth, ctype)
	}
}

func TestRerankNoDocsMakesNoRequest(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls.Add(1) }))
	defer srv.Close()
	scores, err := newFixture(t, srv).rr.Rerank(context.Background(), "q", nil)
	if err != nil || len(scores) != 0 || calls.Load() != 0 {
		t.Fatalf("scores %v err %v calls %d", scores, err, calls.Load())
	}
}

// 85 candidates go out 40 + 40 + 5; candidate numbers restart in each request
// and the scores come back in input order across the requests.
func TestRerankSplitsPastTheCandidateCap(t *testing.T) {
	var sizes []int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req request
		var raw json.RawMessage
		json.NewDecoder(r.Body).Decode(&raw)
		json.Unmarshal(raw, &req)
		sizes = append(sizes, len(req.State.Candidates))
		answers := map[string]any{}
		for _, c := range req.State.Candidates {
			// The doc text carries its global index; echo it as the score.
			g, _ := strconv.Atoi(c.Text)
			answers[strconv.Itoa(c.N)] = map[string]any{"type": "noul", "noul": float64(g) / 1000}
		}
		json.NewEncoder(w).Encode(map[string]any{"answers": answers, "usage": map[string]int{"input_tokens": 1, "output_tokens": 1}})
	}))
	defer srv.Close()
	f := newFixture(t, srv)

	docs := make([]string, 85)
	for i := range docs {
		docs[i] = strconv.Itoa(i)
	}
	scores, err := f.rr.Rerank(context.Background(), "q", docs)
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(sizes) != "[40 40 5]" {
		t.Fatalf("request sizes %v, want [40 40 5]", sizes)
	}
	for i, s := range scores {
		if s != float64(i)/1000 {
			t.Fatalf("scores[%d] = %v, want %v", i, s, float64(i)/1000)
		}
	}
	if n := countLines(t, f.ledger); n != 3 {
		t.Fatalf("%d ledger lines for 3 requests", n)
	}
}

func TestRerankCutsCandidateTextToRunes(t *testing.T) {
	var texts []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req request
		json.NewDecoder(r.Body).Decode(&req)
		answers := map[string]any{}
		for _, c := range req.State.Candidates {
			texts = append(texts, c.Text)
			answers[strconv.Itoa(c.N)] = map[string]any{"type": "noul", "noul": 0.5}
		}
		json.NewEncoder(w).Encode(map[string]any{"answers": answers})
	}))
	defer srv.Close()
	long := strings.Repeat("é", MaxCandidateRunes+10) // 2 bytes a rune
	exact := strings.Repeat("é", MaxCandidateRunes)
	if _, err := newFixture(t, srv).rr.Rerank(context.Background(), "q", []string{long, exact, "short"}); err != nil {
		t.Fatal(err)
	}
	if len(texts) != 3 {
		t.Fatalf("texts %d", len(texts))
	}
	if n := len([]rune(texts[0])); n != MaxCandidateRunes {
		t.Fatalf("long text sent as %d runes, want %d", n, MaxCandidateRunes)
	}
	if texts[1] != exact || texts[2] != "short" {
		t.Fatalf("texts at or under the cap must pass unchanged")
	}
}

func TestKeyFileForms(t *testing.T) {
	for name, content := range map[string]string{
		"jev name":         "JEV_API_KEY=" + testKey + "\n",
		"typesafe name":    "TYPESAFE_API_KEY=" + testKey + "\n",
		"export and quote": "# key\nexport JEV_API_KEY=\"" + testKey + "\"\n",
		"jev wins":         "TYPESAFE_API_KEY=other\nJEV_API_KEY=" + testKey + "\n",
	} {
		var got string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			got = r.Header.Get("Authorization")
			answerAll(t, w, r, 1, 1)
		}))
		f := newFixture(t, srv)
		if err := os.WriteFile(f.rr.KeyPaths[0], []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := f.rr.Rerank(context.Background(), "q", []string{"a"}); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got != "Bearer "+testKey {
			t.Errorf("%s: authorization %q", name, got)
		}
		srv.Close()
	}
}

func TestKeyFromXDGConfigHome(t *testing.T) {
	xdg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", xdg)
	dir := filepath.Join(xdg, "gt")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "jev.env"), []byte("JEV_API_KEY="+testKey+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("Authorization")
		answerAll(t, w, r, 1, 1)
	}))
	defer srv.Close()
	rr := &Reranker{URL: srv.URL, LedgerPath: filepath.Join(t.TempDir(), "usage.jsonl")}
	if _, err := rr.Rerank(context.Background(), "q", []string{"a"}); err != nil {
		t.Fatal(err)
	}
	if got != "Bearer "+testKey {
		t.Fatalf("authorization %q, want the key from $XDG_CONFIG_HOME/gt/jev.env", got)
	}
}

func TestMissingKeyFileIsAClearErrorAndSendsNothing(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls.Add(1) }))
	defer srv.Close()
	missing := filepath.Join(t.TempDir(), "gt", "jev.env")
	rr := &Reranker{URL: srv.URL, KeyPaths: []string{missing}, LedgerPath: filepath.Join(t.TempDir(), "u.jsonl")}
	_, err := rr.Rerank(context.Background(), "q", []string{"a"})
	if err == nil || !strings.Contains(err.Error(), missing) || !strings.Contains(err.Error(), "JEV_API_KEY") {
		t.Fatalf("error must name the file and the variable: %v", err)
	}
	if calls.Load() != 0 {
		t.Fatal("a request went out without a key")
	}
}

func TestUnusableKeyFiles(t *testing.T) {
	for name, tc := range map[string]struct {
		content string
		mode    os.FileMode
		want    string
	}{
		"group readable": {"JEV_API_KEY=" + testKey + "\n", 0o640, "must be 600"},
		"no key line":    {"OTHER=1\n", 0o600, "JEV_API_KEY"},
		"empty value":    {"JEV_API_KEY=\n", 0o600, "JEV_API_KEY"},
	} {
		p := filepath.Join(t.TempDir(), "jev.env")
		if err := os.WriteFile(p, []byte(tc.content), tc.mode); err != nil {
			t.Fatal(err)
		}
		rr := &Reranker{KeyPaths: []string{p}}
		_, err := rr.Rerank(context.Background(), "q", []string{"a"})
		if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), testKey) {
			t.Errorf("%s: error %v, want one containing %q and not the key", name, err, tc.want)
		}
	}
}

// A server that echoes the Authorization header in its error text, and a
// transport failure whose message carries the key, must both come back redacted.
func TestKeyIsRedactedFromErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":"bad credential `+testKey+`"}`, http.StatusForbidden)
	}))
	f := newFixture(t, srv)
	_, err := f.rr.Rerank(context.Background(), "q", []string{"a"})
	srv.Close()
	if err == nil || !strings.Contains(err.Error(), "status 403") || !strings.Contains(err.Error(), "[redacted]") ||
		strings.Contains(err.Error(), testKey) {
		t.Fatalf("status error = %v", err)
	}

	f.rr.URL = "http://127.0.0.1:1/" + testKey // refused; the URL echoes into the error
	_, err = f.rr.Rerank(context.Background(), "q", []string{"a"})
	if err == nil || strings.Contains(err.Error(), testKey) {
		t.Fatalf("transport error = %v", err)
	}
}

func TestLedgerGetsOneLineInGastownShapePerCall(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { answerAll(t, w, r, 1234, 56) }))
	defer srv.Close()
	f := newFixture(t, srv)

	before := time.Now().UTC().Add(-time.Second)
	for range 2 {
		if _, err := f.rr.Rerank(context.Background(), "q", []string{"a", "b"}); err != nil {
			t.Fatal(err)
		}
	}
	data, err := os.ReadFile(f.ledger)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("%d lines, want 2:\n%s", len(lines), data)
	}
	for _, line := range lines {
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatal(err)
		}
		ts, err := time.Parse(time.RFC3339Nano, rec["ts"].(string))
		if err != nil || ts.Before(before) || !strings.HasSuffix(rec["ts"].(string), "Z") {
			t.Fatalf("ts %v err %v", rec["ts"], err)
		}
		if rec["caller"] != "hm-rerank" || rec["model"] != "jev-1.13.0" ||
			rec["input_tokens"] != float64(1234) || rec["output_tokens"] != float64(56) || len(rec) != 5 {
			t.Fatalf("record %v", rec)
		}
	}
	for _, p := range []string{f.ledger, filepath.Dir(f.ledger)} {
		info, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		want := os.FileMode(0o600)
		if info.IsDir() {
			want = 0o700
		}
		if info.Mode().Perm() != want {
			t.Errorf("%s mode %o, want %o", p, info.Mode().Perm(), want)
		}
	}
}

// A failed request costs no tokens the ledger could price; a ledger that cannot
// be written warns but still returns the scores.
func TestLedgerOnlyRecordsAnsweredCallsAndNeverFailsTheCall(t *testing.T) {
	var fail atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if fail.Load() {
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
		answerAll(t, w, r, 5, 5)
	}))
	defer srv.Close()
	f := newFixture(t, srv)

	fail.Store(true)
	if _, err := f.rr.Rerank(context.Background(), "q", []string{"a"}); err == nil {
		t.Fatal("a 500 must be an error")
	}
	if _, err := os.Stat(f.ledger); !os.IsNotExist(err) {
		t.Fatalf("a failed call wrote the ledger: %v", err)
	}

	fail.Store(false)
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	f.rr.LedgerPath = filepath.Join(blocker, "jev", "usage.jsonl") // parent is a file
	scores, err := f.rr.Rerank(context.Background(), "q", []string{"a"})
	if err != nil || len(scores) != 1 {
		t.Fatalf("scores %v err %v", scores, err)
	}
	if !strings.Contains(f.warn.String(), "usage ledger") {
		t.Fatalf("warning = %q", f.warn.String())
	}
}

// The daily cap: a call at or over today's own spend refuses with
// provider.ErrDailyCap and posts nothing; under it, the call goes out.
func TestDailyCapRefuses(t *testing.T) {
	const (
		// $2 per billion tokens: 3e8 tokens is $0.60, 2.5e8 is $0.50, and
		// 2e8 is $0.40. The cap stays at the default, $0.50.
		usdPerBillion = 2.0
		lineOverCap   = `{"ts":"2026-11-19T20:00:00Z","caller":"hm-rerank","model":"jev-1.13.0","input_tokens":200000000,"output_tokens":100000000}`
		lineAtCap     = `{"ts":"2026-11-19T20:00:00Z","caller":"hm-rerank","model":"jev-1.13.0","input_tokens":150000000,"output_tokens":100000000}`
		lineUnderCap  = `{"ts":"2026-11-19T20:00:00Z","caller":"hm-rerank","model":"jev-1.13.0","input_tokens":100000000,"output_tokens":100000000}`
	)
	cases := []struct {
		name      string
		ledger    string // "" leaves the ledger unwritten
		wantRef   bool
		wantSpend string // the error must name the spend and the cap
	}{
		{name: "over_the_default_cap_refuses", ledger: lineOverCap, wantRef: true, wantSpend: "$0.60 of $0.50"},
		{name: "at_the_default_cap_refuses", ledger: lineAtCap, wantRef: true, wantSpend: "$0.50 of $0.50"},
		{name: "under_the_default_cap_posts", ledger: lineUnderCap},
		{name: "no_ledger_posts"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				answerAll(t, w, r, 1, 1)
			}))
			defer srv.Close()
			f := newFixture(t, srv)
			f.rr.USDPerBillionTokens = usdPerBillion
			f.rr.Now = func() time.Time { return ledgerNow }
			if tc.ledger != "" {
				if err := os.MkdirAll(filepath.Dir(f.ledger), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(f.ledger, []byte(tc.ledger+"\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}

			scores, err := f.rr.Rerank(context.Background(), "q", []string{"a", "b"})
			if tc.wantRef {
				if !errors.Is(err, provider.ErrDailyCap) {
					t.Fatalf("err = %v, want one wrapping provider.ErrDailyCap", err)
				}
				if !strings.Contains(err.Error(), tc.wantSpend) {
					t.Errorf("error %q does not name the spend and the cap %q", err, tc.wantSpend)
				}
				if scores != nil {
					t.Errorf("scores %v on a refused call", scores)
				}
				if calls.Load() != 0 {
					t.Fatalf("%d requests went out past the cap", calls.Load())
				}
				return
			}
			if err != nil {
				t.Fatalf("err = %v", err)
			}
			if len(scores) != 2 || calls.Load() != 1 {
				t.Fatalf("scores %v from %d requests, want 2 scores from 1", scores, calls.Load())
			}
		})
	}
}

// A ledger the cap check cannot read costs the rerank nothing: both calls post,
// and the cap warning is written once rather than once per call. The ledger
// path is a directory, so the same fixture also fails to append after each
// call; that write failure is recorded separately (record) and is not counted
// here.
func TestDailyCapUnreadableLedger(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		answerAll(t, w, r, 1, 1)
	}))
	defer srv.Close()
	f := newFixture(t, srv)
	if err := os.MkdirAll(f.ledger, 0o700); err != nil {
		t.Fatal(err)
	}

	for i := int32(1); i <= 2; i++ {
		scores, err := f.rr.Rerank(context.Background(), "q", []string{"a", "b"})
		if err != nil {
			t.Fatalf("rerank %d: err = %v, want it to run without the cap check", i, err)
		}
		if len(scores) != 2 {
			t.Fatalf("rerank %d: scores = %v, want 2", i, scores)
		}
		if got := calls.Load(); got != i {
			t.Fatalf("after rerank %d: %d requests, want %d", i, got, i)
		}
	}
	const prefix = "hm: jev rerank: the usage ledger could not be read for the daily cap:"
	if got := f.warn.String(); strings.Count(got, prefix) != 1 {
		t.Fatalf("cap warnings in %q, want exactly 1 after two reranks", got)
	}
	if got := f.warn.String(); !strings.Contains(got, "is not a regular file") {
		t.Fatalf("warning = %q, want it to carry the ledger's error", got)
	}
}

// A 429 waits the Retry-After once and retries; a second 429 is the error.
func TestRateLimitHonoursRetryAfterOnce(t *testing.T) {
	for name, tc := range map[string]struct {
		header, value string
		want          time.Duration
	}{
		"seconds":      {"Retry-After", "2", 2 * time.Second},
		"milliseconds": {"retry-after-ms", "250", 250 * time.Millisecond},
		"missing":      {"", "", 0},
		"capped":       {"Retry-After", "3600", 30 * time.Second},
	} {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if calls.Add(1) == 1 {
				if tc.header != "" {
					w.Header().Set(tc.header, tc.value)
				}
				w.WriteHeader(http.StatusTooManyRequests)
				return
			}
			answerAll(t, w, r, 1, 1)
		}))
		f := newFixture(t, srv)
		var waits []time.Duration
		f.rr.Wait = func(_ context.Context, d time.Duration) error { waits = append(waits, d); return nil }
		scores, err := f.rr.Rerank(context.Background(), "q", []string{"a"})
		if err != nil || len(scores) != 1 || calls.Load() != 2 {
			t.Errorf("%s: scores %v err %v calls %d", name, scores, err, calls.Load())
		}
		if len(waits) != 1 || waits[0] != tc.want {
			t.Errorf("%s: waits %v, want [%v]", name, waits, tc.want)
		}
		srv.Close()
	}

	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer srv.Close()
	_, err := newFixture(t, srv).rr.Rerank(context.Background(), "q", []string{"a"})
	if err == nil || !strings.Contains(err.Error(), "429") || calls.Load() != 2 {
		t.Fatalf("persistent 429: err %v calls %d, want an error after exactly 2 calls", err, calls.Load())
	}
}

func TestRerankFailuresAreTheProvidersError(t *testing.T) {
	for name, tc := range map[string]struct {
		status int
		body   string
		want   string
	}{
		"server error":    {500, `{"message":"overloaded"}`, "status 500: overloaded"},
		"unauthorized":    {401, `{"detail":"bad key"}`, "status 401: bad key"},
		"not json":        {200, `<html>`, "decode"},
		"missing answer":  {200, `{"answers":{"1":{"type":"noul","noul":0.5}}}`, "no answer for candidate 2"},
		"wrong type":      {200, `{"answers":{"1":{"type":"choice"},"2":{"type":"noul","noul":0.5}}}`, "candidate 1"},
		"no noul value":   {200, `{"answers":{"1":{"type":"noul"},"2":{"type":"noul","noul":0.5}}}`, "candidate 1"},
		"noul over one":   {200, `{"answers":{"1":{"type":"noul","noul":1.5},"2":{"type":"noul","noul":0.5}}}`, "outside 0 to 1"},
		"noul under zero": {200, `{"answers":{"1":{"type":"noul","noul":-0.1},"2":{"type":"noul","noul":0.5}}}`, "outside 0 to 1"},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(tc.status)
			w.Write([]byte(tc.body))
		}))
		f := newFixture(t, srv)
		scores, err := f.rr.Rerank(context.Background(), "q", []string{"a", "b"})
		if err == nil || scores != nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: scores %v err %v, want an error containing %q", name, scores, err, tc.want)
		}
		if _, statErr := os.Stat(f.ledger); !os.IsNotExist(statErr) {
			t.Errorf("%s: an unusable answer was ledgered", name)
		}
		srv.Close()
	}
}

func TestModelDefaultsToThePinnedJev(t *testing.T) {
	if got := (&Reranker{}).Model(); got != "jev-1.13.0" {
		t.Fatalf("model = %q", got)
	}
	if got := (&Reranker{ModelName: "jev-2"}).Model(); got != "jev-2" {
		t.Fatalf("model = %q", got)
	}
}

// The spend settings the daily cap is checked against: a Reranker left unset
// answers the documented defaults, and one with fields set answers them.
func TestDailyCapSettings(t *testing.T) {
	tests := []struct {
		name      string
		rr        *Reranker
		wantCap   float64
		wantPrice float64
	}{
		{"zero_uses_the_defaults", &Reranker{}, 0.5, 42},
		{"set_fields_are_answered", &Reranker{DailyCapUSD: 2.5, USDPerBillionTokens: 7.5}, 2.5, 7.5},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.rr.dailyCap(); got != tt.wantCap {
				t.Errorf("dailyCap() = %v, want %v", got, tt.wantCap)
			}
			if got := tt.rr.usdPerBillion(); got != tt.wantPrice {
				t.Errorf("usdPerBillion() = %v, want %v", got, tt.wantPrice)
			}
		})
	}

	t.Run("zero_uses_the_wall_clock", func(t *testing.T) {
		before := time.Now()
		got := (&Reranker{}).now()
		after := time.Now()
		if got.Before(before) || got.After(after) {
			t.Errorf("now() = %v, outside the wall clock [%v, %v]", got, before, after)
		}
	})

	t.Run("clock_uses_Now", func(t *testing.T) {
		fixed := time.Date(2026, 11, 20, 13, 45, 0, 0, time.UTC)
		if got := (&Reranker{Now: func() time.Time { return fixed }}).now(); !got.Equal(fixed) {
			t.Errorf("now() = %v, want the Now clock's %v", got, fixed)
		}
	})
}

func countLines(t *testing.T, path string) int {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(string(data), "\n")
}
