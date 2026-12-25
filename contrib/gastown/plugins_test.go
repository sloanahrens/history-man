package gastown

import (
	"os"
	"strings"
	"testing"
)

const hmEvalDir = "plugins/hm-eval"

func TestHMEvalPlugin(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(hmEvalDir + "/plugin.md")
	if err != nil {
		t.Fatalf("read plugin.md: %v", err)
	}
	text := string(data)
	fm, _, ok := strings.Cut(strings.TrimPrefix(text, "+++\n"), "\n+++")
	if !ok {
		t.Fatal("plugin.md has no closing +++ fence")
	}
	for _, want := range []string{
		`type = "cooldown"`,
		`duration = "24h"`,
		`type = "script"`,
		`command = ["hm", "eval", "--record", "../../.runtime/hm-eval.jsonl"]`,
		`timeout = "30m"`,
		`allow_deferred_exit = true`,
		`notify_on_failure = true`,
		`severity = "medium"`,
	} {
		if !strings.Contains("\n"+fm+"\n", "\n"+want+"\n") {
			t.Errorf("front matter lacks line %s", want)
		}
	}
	for _, want := range []string{"exit 3", "next heartbeat", "skipped", "9 minutes", "`seconds`"} {
		if !strings.Contains(text, want) {
			t.Errorf("plugin.md lacks %q", want)
		}
	}
	entries, err := os.ReadDir(hmEvalDir)
	if err != nil {
		t.Fatalf("read %s: %v", hmEvalDir, err)
	}
	if len(entries) != 1 || entries[0].Name() != "plugin.md" || entries[0].IsDir() {
		t.Errorf("%s holds %d entries, want plugin.md only", hmEvalDir, len(entries))
	}
}
