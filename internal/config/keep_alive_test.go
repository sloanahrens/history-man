package config

import (
	"encoding/json"
	"os"
	"path/filepath"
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
		"configured":        {`{"embed":{"keep_alive":"-1"}}`, "-1"},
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
