package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sloanahrens/history-man/internal/provider"
	"github.com/sloanahrens/history-man/internal/provider/stub"
)

// --scrub-compare measures text leaving the machine, so a local reranker is
// refused instead of measured: two identical runs would print "0 of N cases
// changed rank" and read as a free switch. The refusal comes before Postgres,
// so this needs neither a database nor a container.
func TestEvalScrubCompareRefusesALocalReranker(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "config.json")
	if err := os.WriteFile(cfg, []byte(`{"rerank": {"provider": "llamacpp"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HM_CONFIG", cfg)
	golden := filepath.Join(dir, "golden.jsonl")
	if err := os.WriteFile(golden, []byte(`{"query":"dolt hang","expected":["gt-1"]}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	code := Run([]string{"eval", "--scrub-compare", "--golden", golden}, &out, &errb)
	if code != 2 {
		t.Fatalf("code = %d, want 2; stdout %q stderr %q", code, out.String(), errb.String())
	}
	if !strings.Contains(errb.String(), `rerank provider is "llamacpp", which is local`) {
		t.Fatalf("stderr = %q, want the local-reranker refusal", errb.String())
	}
	if out.Len() != 0 {
		t.Fatalf("stdout = %q, want nothing measured", out.String())
	}
}

// The flag and --baseline are two different measurements over the same golden
// file; naming both is a usage error, not a silently dropped flag.
func TestEvalScrubCompareTakesNoBaseline(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "config.json")
	if err := os.WriteFile(cfg, []byte(`{}`), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HM_CONFIG", cfg)
	golden := filepath.Join(dir, "golden.jsonl")
	if err := os.WriteFile(golden, []byte(`{"query":"dolt hang","expected":["gt-1"]}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	if code := Run([]string{"eval", "--scrub-compare", "--baseline", "bd", "--golden", golden}, &out, &errb); code != 2 {
		t.Fatalf("code = %d, want 2; stderr %q", code, errb.String())
	}
	if !strings.Contains(errb.String(), "takes no --baseline") {
		t.Fatalf("stderr = %q", errb.String())
	}
}

// jevEnv gives the hosted client a key and a ledger outside the real home, so
// a compare test neither reads ~/.config/gt nor writes ~/gt.
func jevEnv(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "gt"), 0o700); err != nil {
		t.Fatal(err)
	}
	key := filepath.Join(dir, "gt", "jev.env")
	if err := os.WriteFile(key, []byte("JEV_API_KEY=sk-test-0123456789\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("GT_TOWN_ROOT", t.TempDir())
}

// setRerank replaces the town config's rerank block.
func setRerank(t *testing.T, block map[string]any) {
	t.Helper()
	path := os.Getenv("HM_CONFIG")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	cfg := map[string]any{}
	if err := json.Unmarshal(b, &cfg); err != nil {
		t.Fatal(err)
	}
	cfg["rerank"] = block
	b, err = json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Clean(path), b, 0o644); err != nil {
		t.Fatal(err)
	}
}

// jevAnswers replies to every Noul question with 0.9, so both compare runs
// score every candidate alike and no case changes rank.
func jevAnswers(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Questions map[string]any `json:"questions"`
	}
	json.NewDecoder(r.Body).Decode(&req)
	answers := map[string]any{}
	for id := range req.Questions {
		answers[id] = map[string]any{"type": "noul", "noul": 0.9}
	}
	json.NewEncoder(w).Encode(map[string]any{
		"answers": answers,
		"usage":   map[string]int{"input_tokens": 1, "output_tokens": 1},
	})
}

// llamaAnswers replies to /v1/rerank with 0.9 in document order.
func llamaAnswers(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Documents []string `json:"documents"`
	}
	json.NewDecoder(r.Body).Decode(&req)
	results := make([]map[string]any, len(req.Documents))
	for i := range req.Documents {
		results[i] = map[string]any{"index": i, "relevance_score": 0.9}
	}
	json.NewEncoder(w).Encode(map[string]any{"results": results})
}

// The successful compare: both runs are answered by the hosted reranker (an
// httptest server standing in for it), and the command prints both recalls and
// the changed count — as text and as JSON — with no query text in either.
func TestEvalScrubCompareReportsBothRuns(t *testing.T) {
	seeded(t)
	jevEnv(t)
	srv := httptest.NewServer(http.HandlerFunc(jevAnswers))
	defer srv.Close()
	setRerank(t, map[string]any{"provider": "jev", "model": "jev-1.13.0", "url": srv.URL})
	golden := filepath.Join(t.TempDir(), "golden.jsonl")
	// The second word is in no passage, so finding it in the output would mean
	// the query was printed.
	const query = "dolt zqxjvsc"
	if err := os.WriteFile(golden, []byte(`{"query":"`+query+`","expected":["gt-1"]}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	var out, errb bytes.Buffer
	if code := Run([]string{"eval", "--scrub-compare", "--golden", golden}, &out, &errb); code != 0 {
		t.Fatalf("exit %d stderr %q", code, errb.String())
	}
	text := out.String()
	for _, want := range []string{"unscrubbed: mean recall@6 = ", "scrubbed:   mean recall@6 = ", "0 of 1 cases changed rank"} {
		if !strings.Contains(text, want) {
			t.Fatalf("summary lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "zqxjvsc") {
		t.Fatalf("the summary printed the query:\n%s", text)
	}

	out.Reset()
	errb.Reset()
	if code := Run([]string{"eval", "--scrub-compare", "--json", "--golden", golden}, &out, &errb); code != 0 {
		t.Fatalf("json exit %d stderr %q", code, errb.String())
	}
	var got map[string]any
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("json %q: %v", out.String(), err)
	}
	wantKeys := map[string]bool{"k": true, "unscrubbed_mean_recall": true, "scrubbed_mean_recall": true, "cases": true, "changed": true}
	for k := range got {
		if !wantKeys[k] {
			t.Fatalf("json key %q: the report carries per-case data, not just the figures:\n%s", k, out.String())
		}
	}
	if len(got) != len(wantKeys) {
		t.Fatalf("json keys %v, want the figures only:\n%s", got, out.String())
	}
	if got["cases"] != float64(1) || got["changed"] != float64(0) {
		t.Fatalf("json %v, want 1 case and 0 changed", got)
	}
	if got["unscrubbed_mean_recall"] != got["scrubbed_mean_recall"] {
		t.Fatalf("json %v: the same answer for both runs must score alike", got)
	}
	if strings.Contains(out.String(), "zqxjvsc") {
		t.Fatalf("the json report printed the query:\n%s", out.String())
	}
}

// Under jev+llamacpp a jev failure is answered by the local fallback, which
// never sees the switch. A comparison whose calls all came from the fallback
// is refused instead of printed: it would read as "scrubbing costs nothing"
// when jev measured neither run.
func TestEvalScrubCompareRefusesAFallback(t *testing.T) {
	seeded(t)
	jevEnv(t)
	llama := httptest.NewServer(http.HandlerFunc(llamaAnswers))
	defer llama.Close()
	// A server that is closed before the run: its address is real and nothing
	// listens on it, so the jev primary fails at connect on every call and the
	// fallback answers them all. No fixed port, so no other process can be
	// there instead.
	dead := httptest.NewServer(http.HandlerFunc(jevAnswers))
	deadURL := dead.URL
	dead.Close()
	setRerank(t, map[string]any{
		"provider": "jev+llamacpp", "model": "jev-1.13.0", "url": deadURL,
		"rerank_fallback": map[string]any{"provider": "llamacpp", "model": "qwen3-reranker-0.6b", "url": llama.URL},
	})
	golden := filepath.Join(t.TempDir(), "golden.jsonl")
	if err := os.WriteFile(golden, []byte(`{"query":"dolt","expected":["gt-1"]}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	if code := Run([]string{"eval", "--scrub-compare", "--golden", golden}, &out, &errb); code != 2 {
		t.Fatalf("exit %d, want 2; stdout %q stderr %q", code, out.String(), errb.String())
	}
	if !strings.Contains(errb.String(), "from the fallback reranker") {
		t.Fatalf("stderr %q, want the fallback refusal", errb.String())
	}
	if out.Len() != 0 {
		t.Fatalf("stdout %q, want nothing measured", out.String())
	}
}

// countingReranker stands in for a composite reranker: it reports how many
// calls each provider answered.
type countingReranker struct{ primary, secondary int }

func (countingReranker) Model() string { return "counts" }

func (countingReranker) Rerank(context.Context, string, []string) ([]float64, error) {
	return nil, nil
}

func (c countingReranker) Counts() (int, int) { return c.primary, c.secondary }

// calledReranker is the bare hosted reranker's shape: no fallback, so it reports
// only how many calls it answered.
type calledReranker struct{ n int }

func (calledReranker) Model() string { return "called" }

func (calledReranker) Rerank(context.Context, string, []string) ([]float64, error) {
	return nil, nil
}

func (c calledReranker) Calls() int { return c.n }

// scrubCompareAnswered is the refusal boundary: a run the primary carried is
// fine, a run the fallback carried or shared is refused with its counts, and a
// run that reranked nothing at all is refused too — two empty runs print the
// same numbers and read as "scrubbing costs nothing".
func TestScrubCompareAnswered(t *testing.T) {
	for _, c := range []struct {
		name            string
		plain, scrubbed provider.Reranker
		wantErr         string
	}{
		{name: "primary carried both", plain: countingReranker{4, 0}, scrubbed: countingReranker{5, 0}},
		{name: "scrubbed run mixed", plain: countingReranker{4, 0}, scrubbed: countingReranker{3, 2}, wantErr: "2 of 5 rerank calls"},
		{name: "unscrubbed run all fallback", plain: countingReranker{0, 4}, scrubbed: countingReranker{4, 0}, wantErr: "all 4 rerank calls"},
		{name: "composite made no calls", plain: countingReranker{0, 0}, scrubbed: countingReranker{4, 0}, wantErr: "the unscrubbed run made no rerank calls"},
		{name: "hosted made no calls", plain: calledReranker{3}, scrubbed: calledReranker{0}, wantErr: "the scrubbed run made no rerank calls"},
		{name: "hosted answered both", plain: calledReranker{3}, scrubbed: calledReranker{3}},
		{name: "no counts to read", plain: stub.Reranker{}, scrubbed: stub.Reranker{}},
	} {
		t.Run(c.name, func(t *testing.T) {
			err := scrubCompareAnswered(c.plain, c.scrubbed)
			switch {
			case c.wantErr == "":
				if err != nil {
					t.Fatalf("%v, want no refusal", err)
				}
			case err == nil || !strings.Contains(err.Error(), c.wantErr):
				t.Fatalf("err %v, want one naming %q", err, c.wantErr)
			}
		})
	}
}
