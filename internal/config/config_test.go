package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDefaults(t *testing.T) {
	c := Default()
	if c.DatabaseURL != "postgres://hm:hm@localhost:5433/hm" {
		t.Fatalf("db url %q", c.DatabaseURL)
	}
	if c.Embed.Model != "qwen3-embedding:0.6b" || c.Embed.Dim != 1024 {
		t.Fatalf("embed %+v", c.Embed)
	}
	if c.Rerank.Provider != "llamacpp" || c.Rerank.URL != "http://localhost:8012" || c.SyncInterval.String() != "15m0s" || c.MinScore != 0.05 {
		t.Fatalf("rerank %+v interval %s", c.Rerank, c.SyncInterval)
	}
}

func TestLoadMissingFileIsDefaults(t *testing.T) {
	c, err := Load(filepath.Join(t.TempDir(), "nope.json"))
	if err != nil {
		t.Fatal(err)
	}
	if c.DatabaseURL != Default().DatabaseURL {
		t.Fatal("expected defaults")
	}
}

func TestLoadOverridesAndExpandsTilde(t *testing.T) {
	p := filepath.Join(t.TempDir(), "c.json")
	os.WriteFile(p, []byte(`{"town_root":"~/town","extra_repos":["~/x"],"exclude_rigs":["om"],"embed":{"provider":"stub","model":"m","dim":8}}`), 0o644)
	c, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	home, _ := os.UserHomeDir()
	if c.TownRoot != filepath.Join(home, "town") {
		t.Fatalf("town root %q", c.TownRoot)
	}
	if c.Embed.Provider != "stub" || c.Embed.Dim != 8 {
		t.Fatalf("embed %+v", c.Embed)
	}
	if c.Rerank.Model != "qwen3-reranker-0.6b" {
		t.Fatal("unset sections keep defaults")
	}
}

func TestRootsFromRigsJSON(t *testing.T) {
	town := t.TempDir()
	os.WriteFile(filepath.Join(town, "rigs.json"), []byte(`{"version":1,"rigs":{"beads":{},"om":{},"gastown":{}}}`), 0o644)
	extra := t.TempDir()
	c := Default()
	c.TownRoot, c.ExtraRepos, c.ExcludeRigs = town, []string{extra}, []string{"om"}
	roots, err := c.Roots()
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"beads":              filepath.Join(town, "beads", "mayor", "rig"),
		"gastown":            filepath.Join(town, "gastown", "mayor", "rig"),
		filepath.Base(extra): extra,
	}
	if len(roots) != 3 {
		t.Fatalf("roots %+v", roots)
	}
	for _, r := range roots {
		if want[r.Name] != r.Path {
			t.Fatalf("root %+v", r)
		}
	}
}
