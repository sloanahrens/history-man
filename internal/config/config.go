// Package config loads ~/.config/hm/config.json with defaults for every
// field, so a missing file is a valid configuration.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

type Provider struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
	URL      string `json:"url"`
	Dim      int    `json:"dim,omitempty"` // embed only
	// QueryPrefix (embed only) is prepended to a query — never to stored
	// chunks — before it is embedded. Instruction-tuned embedders such as
	// Qwen3-Embedding expect "Instruct: <task>\nQuery:" there.
	QueryPrefix string `json:"query_prefix,omitempty"`
}

type Config struct {
	DatabaseURL  string   `json:"database_url"`
	TownRoot     string   `json:"town_root"`
	ExtraRepos   []string `json:"extra_repos"`
	ExcludeRigs  []string `json:"exclude_rigs"`
	DocGlobs     []string `json:"doc_globs"`
	Embed        Provider `json:"embed"`
	Rerank       Provider `json:"rerank"`
	SyncInterval Duration `json:"sync_interval"`
	MinScore     float64  `json:"min_score"`
	Path         string   `json:"-"`
}

type Duration struct{ time.Duration }

func (d *Duration) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	v, err := time.ParseDuration(s)
	d.Duration = v
	return err
}

// QwenQueryPrefix is the query instruction Qwen3-Embedding is trained with.
const QwenQueryPrefix = "Instruct: Given a web search query, retrieve relevant passages that answer the query\nQuery:"

func Default() Config {
	return Config{
		DatabaseURL: "postgres://hm:hm@localhost:5433/hm",
		TownRoot:    expand("~/gt"),
		ExtraRepos:  []string{expand("~/.claude")},
		DocGlobs:    []string{"docs/**/*.md", "CONTEXT.md"},
		Embed: Provider{Provider: "ollama", Model: "qwen3-embedding:4b-q8_0", URL: "http://localhost:11434", Dim: 2560,
			// Qwen3-Embedding's documented query instruction. hm eval: recall@6
			// 0.890 -> 0.940 over the 50-case golden file (2026-09-29).
			QueryPrefix: QwenQueryPrefix},
		Rerank:       Provider{Provider: "llamacpp", Model: "qwen3-reranker-0.6b", URL: "http://localhost:8012"},
		SyncInterval: Duration{15 * time.Minute},
		MinScore:     0.05,
	}
}

func expand(p string) string {
	if strings.HasPrefix(p, "~/") {
		home, _ := os.UserHomeDir()
		return filepath.Join(home, p[2:])
	}
	return p
}

func DefaultPath() string {
	if p := os.Getenv("HM_CONFIG"); p != "" {
		return p
	}
	return expand("~/.config/hm/config.json")
}

func Load(path string) (Config, error) {
	if path == "" {
		path = DefaultPath()
	}
	c := Default()
	c.Path = path
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return c, err
	}
	// Decode over the defaults so unset sections keep their values.
	if err := json.Unmarshal(b, &c); err != nil {
		return c, err
	}
	// The default query prefix is Qwen3-Embedding's instruction. A config
	// that names another embed model without saying query_prefix must not
	// inherit it: another model would embed the instruction as query text.
	var raw struct {
		Embed map[string]json.RawMessage `json:"embed"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return c, err
	}
	if _, set := raw.Embed["query_prefix"]; !set && !strings.HasPrefix(c.Embed.Model, "qwen3-embedding") {
		c.Embed.QueryPrefix = ""
	}
	c.TownRoot = expand(c.TownRoot)
	for i, r := range c.ExtraRepos {
		c.ExtraRepos[i] = expand(r)
	}
	return c, nil
}

type Root struct {
	Name  string
	Path  string
	IsRig bool
	// GitDir is where git data for the root is read: a rig's bare
	// <town>/<rig>/.repo.git when present (the refinery writes om notes
	// there, and mayor/rig fetches only main), else the clone's own .git.
	GitDir string
}

type rigsFile struct {
	Rigs map[string]json.RawMessage `json:"rigs"`
}

func (c Config) Roots() ([]Root, error) {
	var out []Root
	b, err := os.ReadFile(filepath.Join(c.TownRoot, "rigs.json"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if err == nil {
		var rf rigsFile
		if err := json.Unmarshal(b, &rf); err != nil {
			return nil, err
		}
		excluded := map[string]bool{}
		for _, r := range c.ExcludeRigs {
			excluded[r] = true
		}
		names := make([]string, 0, len(rf.Rigs))
		for n := range rf.Rigs {
			if !excluded[n] {
				names = append(names, n)
			}
		}
		sort.Strings(names)
		for _, n := range names {
			path := filepath.Join(c.TownRoot, n, "mayor", "rig")
			gitDir := filepath.Join(c.TownRoot, n, ".repo.git")
			if _, err := os.Stat(gitDir); errors.Is(err, os.ErrNotExist) {
				gitDir = filepath.Join(path, ".git")
			} else if err != nil {
				// Not a silent fallback to the clone: its notes are stale.
				return nil, fmt.Errorf("rig %s: %w", n, err)
			}
			out = append(out, Root{Name: n, Path: path, IsRig: true, GitDir: gitDir})
		}
	}
	for _, p := range c.ExtraRepos {
		out = append(out, Root{Name: filepath.Base(p), Path: p, GitDir: filepath.Join(p, ".git")})
	}
	return out, nil
}
