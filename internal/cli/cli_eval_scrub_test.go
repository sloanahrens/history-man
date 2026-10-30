package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
