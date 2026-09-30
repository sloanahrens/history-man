package cli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/sloanahrens/history-man/internal/config"
)

func TestRunNoArgsPrintsUsageExit2(t *testing.T) {
	var out, errb bytes.Buffer
	if code := Run(nil, &out, &errb); code != 2 {
		t.Fatalf("code = %d, want 2", code)
	}
	if !strings.Contains(errb.String(), "usage: hm") {
		t.Fatalf("stderr = %q", errb.String())
	}
}

func TestRunVersion(t *testing.T) {
	var out, errb bytes.Buffer
	if code := Run([]string{"version"}, &out, &errb); code != 0 {
		t.Fatalf("code = %d, stderr %s", code, errb.String())
	}
	if !strings.HasPrefix(out.String(), "hm ") {
		t.Fatalf("stdout = %q", out.String())
	}
}

func TestRunVersionJSON(t *testing.T) {
	var out, errb bytes.Buffer
	Run([]string{"version", "--json"}, &out, &errb)
	if !strings.Contains(out.String(), `"version"`) {
		t.Fatalf("stdout = %q", out.String())
	}
}

func TestRegisteredCommandExitErrorMapsToCode(t *testing.T) {
	Register("boom", func(ctx context.Context, args []string, out *Output) error {
		return ExitError{Code: 1, Err: context.Canceled}
	})
	var out, errb bytes.Buffer
	if code := Run([]string{"boom"}, &out, &errb); code != 1 {
		t.Fatalf("code = %d, want 1", code)
	}
}

func TestBeadPrefixesComeFromRigsJSONPlusHQAndClaude(t *testing.T) {
	dir := t.TempDir()
	rigs := `{"version":1,"rigs":{"gastown":{"beads":{"repo":"","prefix":"gt"}},"hm":{"beads":{"prefix":"hm"}},"bare":{}}}`
	if err := os.WriteFile(filepath.Join(dir, "rigs.json"), []byte(rigs), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.TownRoot = dir
	if got, want := beadPrefixes(cfg), []string{"claude", "gt", "hm", "hq"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("%v; want %v", got, want)
	}
	cfg.TownRoot = t.TempDir() // no rigs.json
	if got, want := beadPrefixes(cfg), []string{"claude", "hq"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("%v; want %v", got, want)
	}
}
