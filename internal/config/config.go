// Package config loads ~/.config/hm/config.json with defaults for every
// field, so a missing file is a valid configuration.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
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
	// KeepAlive (ollama only) is the duration ("30m", "-1m") sent as
	// keep_alive with each request, so the model stays loaded between queries.
	// Ollama parses the string as a Go duration, so a bare number has no unit
	// and is refused: "-1" fails where "-1m" (never unload) parses. Empty sends
	// no key and Ollama's own default applies.
	KeepAlive string `json:"keep_alive,omitempty"`
	// RerankFallback (rerank only, provider "jev+llamacpp") is the reranker
	// that answers when jev cannot; nil means the default llamacpp one.
	RerankFallback *Provider `json:"rerank_fallback,omitempty"`
	// Scrub (rerank only, hosted jev) rewrites secrets in the query and the
	// passages before they leave the machine. Off by default: with it off the
	// request is what it always was.
	Scrub bool `json:"scrub,omitempty"`
	// DailyCapUSD (rerank only, hosted jev) is the ceiling, in dollars, on one
	// local day of reranking; zero keeps the reranker's own default.
	DailyCapUSD float64 `json:"daily_cap_usd,omitempty"`
	// USDPerBillionTokens (rerank only, hosted jev) is what a billion input
	// and output tokens cost; zero keeps the reranker's own default.
	USDPerBillionTokens float64 `json:"usd_per_billion_tokens,omitempty"`
}

// JevLlamacpp is the rerank provider that tries jev and falls back to
// llamacpp.
const JevLlamacpp = "jev+llamacpp"

// LocalRerank is the local llama-server reranker: what a rerank block naming
// llamacpp starts from, and what jev+llamacpp falls back to.
func LocalRerank() Provider {
	return Provider{Provider: "llamacpp", Model: "qwen3-reranker-0.6b", URL: "http://localhost:8012"}
}

// Primary is the provider a composite one tries first: jev for "jev+llamacpp",
// with the block's model, url, scrub switch, daily cap and token price; any
// other provider is its own primary. The scrub switch belongs to the hosted
// jev primary alone: a local block ignores it, so it does not carry it. The
// costs ride along on any primary but are read only by the hosted jev one.
func (p Provider) Primary() Provider {
	if p.Provider == JevLlamacpp {
		return Provider{
			Provider: "jev", Model: p.Model, URL: p.URL, Scrub: p.Scrub,
			DailyCapUSD: p.DailyCapUSD, USDPerBillionTokens: p.USDPerBillionTokens,
		}
	}
	if p.Provider != "jev" {
		p.Scrub = false
	}
	return p
}

// Fallback is the provider a composite one falls back to, and whether it has
// one. "jev+llamacpp" without rerank_fallback falls back to the default
// llamacpp reranker.
func (p Provider) Fallback() (Provider, bool) {
	if p.Provider != JevLlamacpp {
		return Provider{}, false
	}
	fb, def := Provider{}, LocalRerank()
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
	local := LocalRerank()
	return Config{
		DatabaseURL: "postgres://hm:hm@localhost:5433/hm",
		TownRoot:    expand("~/gt"),
		ExtraRepos:  []string{expand("~/.claude")},
		DocGlobs:    []string{"docs/**/*.md", "CONTEXT.md"},
		Embed: Provider{Provider: "ollama", Model: "qwen3-embedding:4b-q8_0", URL: "http://localhost:11434", Dim: 2560,
			// Qwen3-Embedding's documented query instruction. hm eval: recall@6
			// 0.890 -> 0.940 over the 50-case golden file (2026-09-29).
			QueryPrefix: QwenQueryPrefix,
			// Ollama unloads an idle model after 5 minutes by default, and the
			// next query then pays a ~10 s load against an 8 s deadline (hm-xp9).
			KeepAlive: "30m"},
		// Jev first, the local reranker when jev cannot answer. Jev is hosted:
		// every query posts the query text and up to 30 candidate passages
		// (800 characters each, query.RerankCandidates and query.RerankMaxChars) to
		// TypeSafe's /v1/systemone, so this default is
		// also the one that takes text off the machine. A rerank block naming
		// llamacpp keeps everything local. hm eval -k 6 (hm-4ds, 2026-10-20):
		// recall@6 0.86 against 0.82 for llamacpp alone.
		Rerank:       Provider{Provider: JevLlamacpp, Model: "jev-1.13.0", RerankFallback: &local},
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
		Rerank json.RawMessage            `json:"rerank"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return c, err
	}
	if err := c.decodeRerank(raw.Rerank); err != nil {
		return c, err
	}
	if err := checkRerankCosts(c.Rerank); err != nil {
		return c, err
	}
	// keep_alive is sent to Ollama with every request, and Ollama refuses a
	// value it cannot parse as a duration: a bad one would fail each embed or
	// rerank, not the load. Only an ollama block is judged; another provider
	// never reads the field.
	if c.Embed.Provider == "ollama" {
		if err := checkKeepAlive("embed.keep_alive", c.Embed.KeepAlive); err != nil {
			return c, err
		}
	}
	if c.Rerank.Provider == "ollama" {
		if err := checkKeepAlive("rerank.keep_alive", c.Rerank.KeepAlive); err != nil {
			return c, err
		}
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

// checkKeepAlive returns an error naming key and value when value is a
// keep_alive Ollama cannot parse. Empty is valid: it sends no key.
func checkKeepAlive(key, value string) error {
	if value == "" {
		return nil
	}
	if _, err := time.ParseDuration(value); err != nil {
		return fmt.Errorf("%s %q is not an Ollama duration: %w", key, value, err)
	}
	return nil
}

// checkRerankCosts returns an error naming the key when the rerank block gives
// the hosted reranker a cost it cannot enforce: a negative daily cap or token
// price would make every rerank free, and a non-finite one no cap at all.
// Zero is valid and keeps the reranker's own default.
func checkRerankCosts(p Provider) error {
	for _, cost := range []struct {
		key string
		v   float64
	}{
		{"rerank.daily_cap_usd", p.DailyCapUSD},
		{"rerank.usd_per_billion_tokens", p.USDPerBillionTokens},
	} {
		if math.IsNaN(cost.v) || math.IsInf(cost.v, 0) || cost.v < 0 {
			return fmt.Errorf("%s %v must be zero or a positive finite number", cost.key, cost.v)
		}
	}
	return nil
}

// decodeRerank sets c.Rerank from the file's rerank block. The compiled
// default is jev+llamacpp, but a block is read on the base its provider
// implies, so nothing leaks from a provider it did not choose: llamacpp gets
// the local model and url (a block naming no provider is the local reranker,
// as it was before jev became the default), jev+llamacpp gets jev's model
// and the local fallback, and any other provider gets only what the block
// says (a hosted provider has its own endpoint, jev its own model).
func (c *Config) decodeRerank(raw json.RawMessage) error {
	if raw == nil || string(raw) == "null" {
		return nil
	}
	var block map[string]json.RawMessage
	if err := json.Unmarshal(raw, &block); err != nil {
		return err
	}
	var name string
	if v, ok := block["provider"]; ok {
		if err := json.Unmarshal(v, &name); err != nil {
			return err
		}
	}
	_, hasFallback := block["rerank_fallback"]
	var base Provider
	switch {
	case name == JevLlamacpp, name == "" && hasFallback:
		base = Default().Rerank
	case name == "", name == LocalRerank().Provider:
		base = LocalRerank()
	}
	if err := json.Unmarshal(raw, &base); err != nil {
		return err
	}
	c.Rerank = base
	return nil
}

type Root struct {
	Name  string
	Path  string
	IsRig bool
	// GitDir is where git data for the root is read: a rig's bare
	// <town>/<rig>/.repo.git when present (it holds the historical om
	// notes and is what the town fetches), else the clone's own .git.
	GitDir string
	// NoGit marks an extra repo with no <path>/.git, a tracker only such as
	// a beads database with no source tree; a rig is never marked.
	NoGit bool
}

// BeadsWorkDir is where bd runs: the rig root when <rig>/.beads holds a
// metadata.json and no redirect, else Path (the rule of constants.RigBeadsPath).
func (r Root) BeadsWorkDir() string {
	if !r.IsRig {
		return r.Path
	}
	rigRoot := filepath.Dir(filepath.Dir(r.Path))
	redirect, err := exists(filepath.Join(rigRoot, ".beads", "redirect"))
	if err != nil {
		return rigRoot
	}
	if redirect {
		return r.Path
	}
	meta, err := exists(filepath.Join(rigRoot, ".beads", "metadata.json"))
	if err != nil || meta {
		return rigRoot
	}
	return r.Path
}

// exists reports whether path is there. A stat error other than not-exist is
// returned, not read as absent.
func exists(path string) (bool, error) {
	_, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

type rigsFile struct {
	Rigs map[string]json.RawMessage `json:"rigs"`
}

// rigRegistry is the town's rigs by name. It reads mayor/town.json
// (registry.rigs); <town>/rigs.json is the fallback, read only when town.json
// does not exist. With neither file the town has no rigs. A file that exists
// but does not parse, or a town.json without a registry, is an error.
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
		gitDir := filepath.Join(p, ".git")
		r := Root{Name: filepath.Base(p), Path: p, GitDir: gitDir}
		// A path that is not there is an error, not a tracker only: a mistyped
		// extra repo must not pass quietly.
		if _, err := os.Stat(p); err != nil {
			return nil, fmt.Errorf("extra repo %s: %w", p, err)
		}
		// A missing .git is tracker only; any other stat error is an error.
		if _, err := os.Stat(gitDir); errors.Is(err, os.ErrNotExist) {
			r.NoGit = true
		} else if err != nil {
			return nil, fmt.Errorf("extra repo %s: %w", p, err)
		}
		out = append(out, r)
	}
	return out, nil
}
