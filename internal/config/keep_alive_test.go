package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// keep_alive defaults to 30m so an idle embed model stays loaded. A config
// written before the key existed reads the default; a configured value, or an
// explicit empty one, replaces it.
func TestKeepAliveDefaultsAndLoads(t *testing.T) {
	if got := Default().Embed.KeepAlive; got != "30m" {
		t.Fatalf("default keep_alive = %q, want 30m", got)
	}
	for name, tc := range map[string]struct {
		json, want string
	}{
		"no file section":   {`{}`, "30m"},
		"old embed section": {`{"embed":{"model":"qwen3-embedding:4b-q8_0"}}`, "30m"},
		"configured":        {`{"embed":{"keep_alive":"-1m"}}`, "-1m"},
		"explicit empty":    {`{"embed":{"keep_alive":""}}`, ""},
	} {
		p := filepath.Join(t.TempDir(), "c.json")
		if err := os.WriteFile(p, []byte(tc.json), 0o644); err != nil {
			t.Fatal(err)
		}
		c, err := Load(p)
		if err != nil || c.Embed.KeepAlive != tc.want {
			t.Errorf("%s: keep_alive %q err %v; want %q", name, c.Embed.KeepAlive, err, tc.want)
		}
	}
}

// Ollama parses keep_alive as a Go duration, so a bare number has no unit and
// fails every request. Load refuses a value Ollama cannot parse on an ollama
// block and names the key and the value; another provider never reads the
// field, so its keep_alive is not judged.
func TestKeepAliveRejectsUnparseableValue(t *testing.T) {
	for name, tc := range map[string]struct {
		json, key, value string // key empty means the config must load
	}{
		"embed 30m":               {`{"embed":{"keep_alive":"30m"}}`, "", ""},
		"embed -1m":               {`{"embed":{"keep_alive":"-1m"}}`, "", ""},
		"embed empty":             {`{"embed":{"keep_alive":""}}`, "", ""},
		"embed bare number":       {`{"embed":{"keep_alive":"-1"}}`, "embed.keep_alive", "-1"},
		"embed bare seconds":      {`{"embed":{"keep_alive":"30"}}`, "embed.keep_alive", "30"},
		"embed no duration":       {`{"embed":{"keep_alive":"forever"}}`, "embed.keep_alive", "forever"},
		"embed other provider":    {`{"embed":{"provider":"stub","keep_alive":"forever"}}`, "", ""},
		"rerank ollama forever":   {`{"rerank":{"provider":"ollama","keep_alive":"forever"}}`, "rerank.keep_alive", "forever"},
		"rerank llamacpp forever": {`{"rerank":{"provider":"llamacpp","keep_alive":"forever"}}`, "", ""},
	} {
		p := filepath.Join(t.TempDir(), "c.json")
		if err := os.WriteFile(p, []byte(tc.json), 0o644); err != nil {
			t.Fatal(err)
		}
		_, err := Load(p)
		if tc.key == "" {
			if err != nil {
				t.Errorf("%s: %v, want it to load", name, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), tc.key) || !strings.Contains(err.Error(), tc.value) {
			t.Errorf("%s: err %v, want an error naming %s and %s", name, err, tc.key, tc.value)
		}
	}
}

// The provider config writes keep_alive under its config key, and omits it
// when empty, so a saved config reads back to the same value.
func TestKeepAliveRoundTripsThroughProviderJSON(t *testing.T) {
	b, err := json.Marshal(Provider{Provider: "ollama", KeepAlive: "45m"})
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(b, &fields); err != nil {
		t.Fatal(err)
	}
	if fields["keep_alive"] != "45m" {
		t.Fatalf("written config %s, want keep_alive 45m", b)
	}
	var back Provider
	if err := json.Unmarshal(b, &back); err != nil || back.KeepAlive != "45m" {
		t.Fatalf("read back %+v err %v, want keep_alive 45m", back, err)
	}

	b, err = json.Marshal(Provider{Provider: "ollama"})
	if err != nil {
		t.Fatal(err)
	}
	var empty map[string]any
	if err := json.Unmarshal(b, &empty); err != nil {
		t.Fatal(err)
	}
	if _, ok := empty["keep_alive"]; ok {
		t.Fatalf("empty keep_alive written: %s", b)
	}
}
