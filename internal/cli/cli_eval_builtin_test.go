package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// --builtin already carries the golden cases, so naming a file too is a usage
// error, in either flag order and with either spelling.
func TestEvalBuiltinRejectsGolden(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"golden after builtin", []string{"eval", "--builtin", "--golden", "eval/golden.jsonl"}},
		{"golden before builtin", []string{"eval", "--golden=other.jsonl", "--builtin"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var out, errb bytes.Buffer
			if code := Run(tc.args, &out, &errb); code != 2 {
				t.Fatalf("exit %d, want 2; stderr %q", code, errb.String())
			}
			if out.Len() != 0 || !strings.Contains(errb.String(), "takes no --golden") {
				t.Fatalf("stdout %q stderr %q", out.String(), errb.String())
			}
		})
	}
}

// --builtin scores the embedded cases from a directory with no eval/golden.jsonl.
// The bd baseline skips change cases and needs no database, so every embedded
// query case is scored here.
func TestEvalBuiltinScoresEmbeddedCases(t *testing.T) {
	town := t.TempDir()
	rigs := `{"rigs":{".claude":{},"beads":{},"claude-beads":{},"devops":{},"gastown":{},"hm":{},"om":{}}}`
	if err := os.WriteFile(filepath.Join(town, "rigs.json"), []byte(rigs), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := json.Marshal(map[string]any{"town_root": town, "extra_repos": []string{}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(town, "config.json"), cfg, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HM_CONFIG", filepath.Join(town, "config.json"))
	bd := filepath.Join(t.TempDir(), "bd")
	if err := os.WriteFile(bd, []byte("#!/bin/sh\necho '[]'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HM_BD", bd)
	t.Chdir(t.TempDir())
	var out, errb bytes.Buffer
	if code := Run([]string{"eval", "--builtin", "--baseline", "bd"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d\n%s%s", code, out.String(), errb.String())
	}
	if !strings.Contains(out.String(), "mean recall@6 = 0.00 (n=101)") {
		t.Fatalf("stdout = %q, want all 101 embedded query cases scored", out.String())
	}
}
