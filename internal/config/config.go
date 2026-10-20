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
	// RerankFallback (rerank only, provider "jev+llamacpp") is the reranker
	// that answers when jev cannot; nil means the default llamacpp one.
	RerankFallback *Provider `json:"rerank_fallback,omitempty"`
}

// JevLlamacpp is the rerank provider that tries jev and falls back to
// llamacpp.
const JevLlamacpp = "jev+llamacpp"

// Primary is the provider a composite one tries first: jev for "jev+llamacpp",
// with the block's model and url; any other provider is its own primary.
func (p Provider) Primary() Provider {
	if p.Provider != JevLlamacpp {
		return p
	}
	return Provider{Provider: "jev", Model: p.Model, URL: p.URL}
}

// Fallback is the provider a composite one falls back to, and whether it has
// one. "jev+llamacpp" without rerank_fallback falls back to the default
// llamacpp reranker.
func (p Provider) Fallback() (Provider, bool) {
	if p.Provider != JevLlamacpp {
		return Provider{}, false
	}
	fb, def := Provider{}, Default().Rerank
	if p.RerankFallback != nil {
		fb = *p.RerankFallback
	}
	// A block that names only part of the provider keeps the local default
	// for the rest, so {"model": "qwen3-reranker-4b"} still finds the server.
	if fb.Provider == "" {
		fb.Provider = def.Provider
	}
	if fb.Provider == def.Provider {
		if fb.Model == "" {
			fb.Model = def.Model
		}
		if fb.URL == "" {
			fb.URL = def.URL
		}
	}
	return fb, true
}

type Config struct {
	DatabaseURL  string     `json:"database_url"`
	TownRoot     string     `json:"town_root"`
	ExtraRepos   []string   `json:"extra_repos"`
	ExcludeRigs  []string   `json:"exclude_rigs"`
	DocGlobs     []string   `json:"doc_globs"`
	Embed        Provider   `json:"embed"`
	Rerank       Provider   `json:"rerank"`
	SyncInterval Duration   `json:"sync_interval"`
	MinScore     float64    `json:"min_score"`
	Gate         GateConfig `json:"gate"`
	Path         string     `json:"-"`
}

// GateConfig bounds how much work runs on the GPU at once. Slots 0 disables
// the gate: every caller runs at once (an escape hatch, and what tests
// without Postgres use).
type GateConfig struct {
	Slots int `json:"slots"`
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
		Gate:         GateConfig{Slots: 2},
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
		Embed  map[string]json.RawMessage `json:"embed"`
		Rerank map[string]json.RawMessage `json:"rerank"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return c, err
	}
	// Likewise the default rerank url is the local llama-server's. A config
	// that names another provider without a url (a hosted one such as jev
	// has its own endpoint) must not inherit it.
	if _, set := raw.Rerank["url"]; !set && c.Rerank.Provider != Default().Rerank.Provider {
		c.Rerank.URL = ""
	}
	// And its model name is the local reranker's: jev would be sent it.
	if _, set := raw.Rerank["model"]; !set && c.Rerank.Provider == JevLlamacpp {
		c.Rerank.Model = ""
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

// rigRegistry is the town's rigs by name. The town registry is
// mayor/town.json (registry.rigs) since the two-file town config; the old
// <town>/rigs.json is the fallback for a town that has not migrated. Neither
// file is no rigs; one that exists but does not parse is an error.
func (c Config) rigRegistry() (map[string]json.RawMessage, error) {
	b, err := os.ReadFile(filepath.Join(c.TownRoot, "mayor", "town.json"))
	if err == nil {
		var tf struct {
			Registry *rigsFile `json:"registry"`
		}
		if err := json.Unmarshal(b, &tf); err != nil {
			return nil, fmt.Errorf("mayor/town.json: %w", err)
		}
		if tf.Registry == nil {
			return nil, fmt.Errorf("mayor/town.json: no registry")
		}
		return tf.Registry.Rigs, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	b, err = os.ReadFile(filepath.Join(c.TownRoot, "rigs.json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var rf rigsFile
	if err := json.Unmarshal(b, &rf); err != nil {
		return nil, err
	}
	return rf.Rigs, nil
}

// BeadPrefixes is every registered rig's beads.prefix: the bead ids a commit
// message can name. A registry that cannot be read yields none; Roots
// reports its errors.
func (c Config) BeadPrefixes() []string {
	rigs, _ := c.rigRegistry()
	var out []string
	for _, raw := range rigs {
		var r struct {
			Beads struct {
				Prefix string `json:"prefix"`
			} `json:"beads"`
		}
		if json.Unmarshal(raw, &r) == nil && r.Beads.Prefix != "" {
			out = append(out, r.Beads.Prefix)
		}
	}
	sort.Strings(out)
	return out
}

func (c Config) Roots() ([]Root, error) {
	var out []Root
	rigs, err := c.rigRegistry()
	if err != nil {
		return nil, err
	}
	excluded := map[string]bool{}
	for _, r := range c.ExcludeRigs {
		excluded[r] = true
	}
	names := make([]string, 0, len(rigs))
	for n := range rigs {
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
	for _, p := range c.ExtraRepos {
		out = append(out, Root{Name: filepath.Base(p), Path: p, GitDir: filepath.Join(p, ".git")})
	}
	return out, nil
}
