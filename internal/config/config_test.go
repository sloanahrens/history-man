package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDefaults(t *testing.T) {
	c := Default()
	if c.DatabaseURL != "postgres://hm:hm@localhost:5433/hm" {
		t.Fatalf("db url %q", c.DatabaseURL)
	}
	if c.Embed.Model != "qwen3-embedding:4b-q8_0" || c.Embed.Dim != 2560 {
		t.Fatalf("embed %+v", c.Embed)
	}
	if c.Rerank.Provider != "jev+llamacpp" || c.Rerank.Model != "jev-1.13.0" || c.SyncInterval.String() != "15m0s" || c.MinScore != 0.05 {
		t.Fatalf("rerank %+v interval %s", c.Rerank, c.SyncInterval)
	}
	fb, ok := c.Rerank.Fallback()
	if !ok || fb != (Provider{Provider: "llamacpp", Model: "qwen3-reranker-0.6b", URL: "http://localhost:8012"}) {
		t.Fatalf("fallback %+v ok %v, want the local llamacpp reranker", fb, ok)
	}
	if c.Gate.Slots != 2 {
		t.Fatalf("gate slots %d, want 2", c.Gate.Slots)
	}
}

// The scrub switch is off unless the rerank block asks for it, and it reaches
// the jev primary of a composite block, which is the provider that posts the
// text off the machine. A local block ignores it: its resolved provider is the
// local default with the flag or without it, so the switch never leaks into a
// provider that has nowhere to send text.
func TestRerankScrubSwitch(t *testing.T) {
	local := LocalRerank()
	for name, tc := range map[string]struct {
		json string
		want Provider // the resolved primary
	}{
		"default off":          {`{}`, Provider{Provider: "jev", Model: "jev-1.13.0"}},
		"jev on":               {`{"rerank":{"provider":"jev","scrub":true}}`, Provider{Provider: "jev", Scrub: true}},
		"jev off":              {`{"rerank":{"provider":"jev","scrub":false}}`, Provider{Provider: "jev"}},
		"jev+llamacpp on":      {`{"rerank":{"provider":"jev+llamacpp","scrub":true}}`, Provider{Provider: "jev", Model: "jev-1.13.0", Scrub: true}},
		"jev+llamacpp default": {`{"rerank":{"provider":"jev+llamacpp"}}`, Provider{Provider: "jev", Model: "jev-1.13.0"}},
		// The flag in the file, and the block it resolves to: the same local
		// provider either way. A leak would show up as Scrub true here.
		"local block, no effect":        {`{"rerank":{"provider":"llamacpp","scrub":true}}`, local},
		"local block, flag not present": {`{"rerank":{"provider":"llamacpp"}}`, local},
	} {
		p := filepath.Join(t.TempDir(), "c.json")
		if err := os.WriteFile(p, []byte(tc.json), 0o644); err != nil {
			t.Fatal(err)
		}
		c, err := Load(p)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := c.Rerank.Primary(); got != tc.want {
			t.Errorf("%s: %+v primary = %+v, want %+v", name, c.Rerank, got, tc.want)
		}
	}
}

// gate.slots 0 is the documented escape hatch: it must read as 0, not fall
// back to the default 2.
func TestGateSlotsZeroDisables(t *testing.T) {
	p := filepath.Join(t.TempDir(), "c.json")
	if err := os.WriteFile(p, []byte(`{"gate":{"slots":0}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	c, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if c.Gate.Slots != 0 {
		t.Fatalf("gate slots %d, want 0", c.Gate.Slots)
	}
}

// The rerank block carries the hosted reranker's daily cap and token price, so
// the operator moves them without a code change. A block that leaves either
// key out keeps 0 on the Provider, which the reranker reads as its own default.
// A negative value, and an exponent too large to be finite, is a config error
// that names the key.
func TestRerankDailyCapConfig(t *testing.T) {
	for name, tc := range map[string]struct {
		json       string
		cap, price float64
		errKey     string // the key the error must name; "" means Load succeeds
	}{
		"cap set":         {`{"rerank":{"provider":"jev","daily_cap_usd":2}}`, 2, 0, ""},
		"price set":       {`{"rerank":{"provider":"jev","usd_per_billion_tokens":50}}`, 0, 50, ""},
		"cap and price":   {`{"rerank":{"provider":"jev","daily_cap_usd":2,"usd_per_billion_tokens":50}}`, 2, 50, ""},
		"composite":       {`{"rerank":{"provider":"jev+llamacpp","daily_cap_usd":3}}`, 3, 0, ""},
		"absent is zero":  {`{"rerank":{"provider":"jev"}}`, 0, 0, ""},
		"default config":  {`{}`, 0, 0, ""},
		"negative cap":    {`{"rerank":{"provider":"jev","daily_cap_usd":-1}}`, 0, 0, "daily_cap_usd"},
		"negative price":  {`{"rerank":{"provider":"jev","usd_per_billion_tokens":-0.5}}`, 0, 0, "usd_per_billion_tokens"},
		"unbounded cap":   {`{"rerank":{"provider":"jev","daily_cap_usd":1e400}}`, 0, 0, "daily_cap_usd"},
		"unbounded price": {`{"rerank":{"provider":"jev","usd_per_billion_tokens":1e400}}`, 0, 0, "usd_per_billion_tokens"},
	} {
		p := filepath.Join(t.TempDir(), "c.json")
		if err := os.WriteFile(p, []byte(tc.json), 0o644); err != nil {
			t.Fatal(err)
		}
		c, err := Load(p)
		if tc.errKey != "" {
			if err == nil || !strings.Contains(err.Error(), tc.errKey) {
				t.Errorf("%s: err %v, want one naming %s", name, err, tc.errKey)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if c.Rerank.DailyCapUSD != tc.cap || c.Rerank.USDPerBillionTokens != tc.price {
			t.Errorf("%s: cap %v price %v, want %v and %v", name, c.Rerank.DailyCapUSD, c.Rerank.USDPerBillionTokens, tc.cap, tc.price)
		}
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
	if c.Rerank.Provider != "jev+llamacpp" || c.Rerank.Model != "jev-1.13.0" {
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

func TestQueryPrefixDefaultsOnlyForQwen3Embedding(t *testing.T) {
	for name, tc := range map[string]struct {
		json, want string
	}{
		"no file section":       {`{}`, QwenQueryPrefix},
		"other qwen3 size":      {`{"embed":{"model":"qwen3-embedding:4b"}}`, QwenQueryPrefix},
		"another model":         {`{"embed":{"model":"nomic-embed-text"}}`, ""},
		"explicit empty":        {`{"embed":{"query_prefix":""}}`, ""},
		"explicit, other model": {`{"embed":{"model":"bge-m3","query_prefix":"query: "}}`, "query: "},
	} {
		p := filepath.Join(t.TempDir(), "c.json")
		if err := os.WriteFile(p, []byte(tc.json), 0o644); err != nil {
			t.Fatal(err)
		}
		c, err := Load(p)
		if err != nil || c.Embed.QueryPrefix != tc.want {
			t.Errorf("%s: prefix %q err %v; want %q", name, c.Embed.QueryPrefix, err, tc.want)
		}
	}
}

// A config that names llamacpp, or a rerank block that names no provider,
// loads as the local llama-server reranker exactly as it did before jev became
// the default; a provider that is not llamacpp must not be sent to its url or
// model.
func TestRerankBlocksLoadOnTheirOwnProvider(t *testing.T) {
	local := LocalRerank()
	for name, tc := range map[string]struct {
		json string
		want Provider
	}{
		"no file section":    {`{}`, Default().Rerank},
		"llamacpp by name":   {`{"rerank":{"provider":"llamacpp"}}`, local},
		"llamacpp full":      {`{"rerank":{"provider":"llamacpp","model":"qwen3-reranker-0.6b","url":"http://localhost:8012"}}`, local},
		"llamacpp other url": {`{"rerank":{"provider":"llamacpp","url":"http://localhost:9"}}`, Provider{Provider: "llamacpp", Model: local.Model, URL: "http://localhost:9"}},
		"model only":         {`{"rerank":{"model":"qwen3-reranker-4b"}}`, Provider{Provider: "llamacpp", Model: "qwen3-reranker-4b", URL: local.URL}},
		"explicit empty url": {`{"rerank":{"url":""}}`, Provider{Provider: "llamacpp", Model: local.Model}},
		"jev without url":    {`{"rerank":{"provider":"jev","model":"jev-1.13.0"}}`, Provider{Provider: "jev", Model: "jev-1.13.0"}},
		"jev with url":       {`{"rerank":{"provider":"jev","url":"http://localhost:9"}}`, Provider{Provider: "jev", URL: "http://localhost:9"}},
		"ollama":             {`{"rerank":{"provider":"ollama","model":"qwen3-reranker:0.6b","url":"http://localhost:11434"}}`, Provider{Provider: "ollama", Model: "qwen3-reranker:0.6b", URL: "http://localhost:11434"}},
		"null section":       {`{"rerank":null}`, Default().Rerank},
	} {
		p := filepath.Join(t.TempDir(), "c.json")
		if err := os.WriteFile(p, []byte(tc.json), 0o644); err != nil {
			t.Fatal(err)
		}
		c, err := Load(p)
		if err != nil || c.Rerank.Provider != tc.want.Provider || c.Rerank.Model != tc.want.Model || c.Rerank.URL != tc.want.URL {
			t.Errorf("%s: rerank %+v err %v; want %+v", name, c.Rerank, err, tc.want)
		}
		if _, ok := c.Rerank.Fallback(); ok != (tc.want.Provider == JevLlamacpp) {
			t.Errorf("%s: fallback present = %v for provider %q", name, ok, c.Rerank.Provider)
		}
	}
}

// A rig's git dir is the town's bare .repo.git when it has one (the refinery
// writes om notes there), else the clone's own .git; an extra repo's is its own.
func TestRootsGitDir(t *testing.T) {
	town := t.TempDir()
	if err := os.WriteFile(filepath.Join(town, "rigs.json"), []byte(`{"rigs":{"bare":{},"plain":{}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(town, "bare", ".repo.git"), 0o755); err != nil {
		t.Fatal(err)
	}
	extra := t.TempDir()
	c := Default()
	c.TownRoot, c.ExtraRepos = town, []string{extra}
	roots, err := c.Roots()
	if err != nil || len(roots) != 3 {
		t.Fatalf("roots %+v, err %v", roots, err)
	}
	want := map[string]string{
		"bare":               filepath.Join(town, "bare", ".repo.git"),
		"plain":              filepath.Join(town, "plain", "mayor", "rig", ".git"),
		filepath.Base(extra): filepath.Join(extra, ".git"),
	}
	for _, r := range roots {
		if want[r.Name] != r.GitDir {
			t.Fatalf("%s: git dir %q, want %q", r.Name, r.GitDir, want[r.Name])
		}
	}
}

// A .repo.git that cannot be checked is an error, not a quiet fallback to the
// clone, whose notes are stale.
func TestRootsGitDirUnreadableIsAnError(t *testing.T) {
	town := t.TempDir()
	if err := os.WriteFile(filepath.Join(town, "rigs.json"), []byte(`{"rigs":{"locked":{}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	locked := filepath.Join(town, "locked")
	if err := os.MkdirAll(locked, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(locked, 0o755) })
	c := Default()
	c.TownRoot, c.ExtraRepos = town, nil
	if roots, err := c.Roots(); err == nil {
		t.Fatalf("want an error, got %+v", roots)
	}
}

// An extra repo with no .git is tracker only (NoGit); a rig and a repo with
// .git are not, and a path that is missing or whose .git cannot be checked is
// an error naming the repo.
func TestRootsNoGit(t *testing.T) {
	town := t.TempDir()
	os.WriteFile(filepath.Join(town, "rigs.json"), []byte(`{"rigs":{"plain":{}}}`), 0o644)
	tracker, withGit := t.TempDir(), t.TempDir()
	os.MkdirAll(filepath.Join(withGit, ".git"), 0o755)
	c := Default()
	c.TownRoot, c.ExtraRepos = town, []string{tracker, withGit}
	roots, err := c.Roots()
	if err != nil || len(roots) != 3 {
		t.Fatalf("roots %+v, err %v", roots, err)
	}
	want := map[string]bool{"plain": false, filepath.Base(tracker): true, filepath.Base(withGit): false}
	for _, r := range roots {
		if r.NoGit != want[r.Name] {
			t.Fatalf("%s: NoGit %v, want %v", r.Name, r.NoGit, want[r.Name])
		}
	}

	missing := filepath.Join(t.TempDir(), "gone")
	c.ExtraRepos = []string{missing}
	if roots, err := c.Roots(); err == nil || !strings.Contains(err.Error(), missing) {
		t.Fatalf("roots %+v, err %v: want an error naming %s", roots, err, missing)
	}

	locked := t.TempDir()
	os.Chmod(locked, 0)
	t.Cleanup(func() { os.Chmod(locked, 0o755) })
	c.ExtraRepos = []string{locked}
	if roots, err := c.Roots(); err == nil || !strings.Contains(err.Error(), locked) {
		t.Fatalf("roots %+v, err %v: want an error naming %s", roots, err, locked)
	}
}

// Since the two-file town config the registry lives in mayor/town.json
// (registry.rigs) and rigs.json is gone; it wins when both exist.
func TestRootsFromTownJSONRegistry(t *testing.T) {
	town := t.TempDir()
	if err := os.MkdirAll(filepath.Join(town, "mayor"), 0o755); err != nil {
		t.Fatal(err)
	}
	reg := `{"version":2,"registry":{"version":1,"rigs":{"gastown":{"beads":{"prefix":"gt"}},"hm":{}}}}`
	if err := os.WriteFile(filepath.Join(town, "mayor", "town.json"), []byte(reg), 0o644); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(town, "rigs.json"), []byte(`{"rigs":{"stale":{}}}`), 0o644)
	c := Default()
	c.TownRoot, c.ExtraRepos = town, nil
	roots, err := c.Roots()
	if err != nil {
		t.Fatal(err)
	}
	if len(roots) != 2 || roots[0].Name != "gastown" || roots[1].Name != "hm" {
		t.Fatalf("roots %+v", roots)
	}
	if got := c.BeadPrefixes(); len(got) != 1 || got[0] != "gt" {
		t.Fatalf("prefixes %v", got)
	}
}

func TestRootsMalformedTownJSONIsAnError(t *testing.T) {
	town := t.TempDir()
	os.MkdirAll(filepath.Join(town, "mayor"), 0o755)
	os.WriteFile(filepath.Join(town, "mayor", "town.json"), []byte(`{not json`), 0o644)
	c := Default()
	c.TownRoot, c.ExtraRepos = town, nil
	if _, err := c.Roots(); err == nil {
		t.Fatal("a corrupt registry must fail loudly, not read as no rigs")
	}
}

func TestRootsTownJSONWithoutRegistryIsAnError(t *testing.T) {
	town := t.TempDir()
	os.MkdirAll(filepath.Join(town, "mayor"), 0o755)
	os.WriteFile(filepath.Join(town, "mayor", "town.json"), []byte(`{"version":2}`), 0o644)
	c := Default()
	c.TownRoot, c.ExtraRepos = town, nil
	if _, err := c.Roots(); err == nil {
		t.Fatal("a town.json with no registry must not read as no rigs")
	}
}

func TestRerankFallbackBlock(t *testing.T) {
	load := func(json string) Config {
		p := filepath.Join(t.TempDir(), "c.json")
		if err := os.WriteFile(p, []byte(json), 0o644); err != nil {
			t.Fatal(err)
		}
		c, err := Load(p)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	def := LocalRerank()

	c := load(`{"rerank":{"provider":"jev+llamacpp"}}`)
	primary := c.Rerank.Primary()
	fb, ok := c.Rerank.Fallback()
	if !ok || primary.Provider != "jev" || primary.URL != "" || primary.Model != "jev-1.13.0" {
		t.Fatalf("primary %+v: jev must not inherit the local url or model", primary)
	}
	if fb != (Provider{Provider: def.Provider, Model: def.Model, URL: def.URL}) {
		t.Fatalf("fallback %+v, want the default llamacpp reranker", fb)
	}

	c = load(`{"rerank":{"provider":"jev+llamacpp","model":"jev-1.13.0","rerank_fallback":{"model":"qwen3-reranker-4b"}}}`)
	if fb, _ := c.Rerank.Fallback(); fb != (Provider{Provider: def.Provider, Model: "qwen3-reranker-4b", URL: def.URL}) {
		t.Fatalf("partial block gave %+v, want the named model on the default server", fb)
	}
	if got := c.Rerank.Primary().Model; got != "jev-1.13.0" {
		t.Fatalf("primary model %q", got)
	}

	if _, ok := load(`{"rerank":{"provider":"llamacpp"}}`).Rerank.Fallback(); ok {
		t.Fatal("the llamacpp provider has no fallback")
	}

	// A block naming only a fallback keeps jev as the primary.
	c = load(`{"rerank":{"rerank_fallback":{"model":"qwen3-reranker-4b"}}}`)
	if c.Rerank.Provider != JevLlamacpp || c.Rerank.Primary().Model != "jev-1.13.0" {
		t.Fatalf("rerank %+v, want the default jev+llamacpp", c.Rerank)
	}
	if fb, _ := c.Rerank.Fallback(); fb != (Provider{Provider: def.Provider, Model: "qwen3-reranker-4b", URL: def.URL}) {
		t.Fatalf("fallback %+v", fb)
	}
}

func TestRootBeadsWorkDir(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		isRig     bool
		files     []string // regular files; ".beads" as a file makes stat fail
		selfLinks []string // symlinks to themselves: stat answers ELOOP
		rigRoot   bool
	}{
		{"metadata without redirect", true, []string{".beads/metadata.json"}, nil, true},
		{"redirect without metadata", true, []string{".beads/redirect"}, nil, false},
		{"redirect wins over metadata", true, []string{".beads/metadata.json", ".beads/redirect"}, nil, false},
		{"neither", true, nil, nil, false},
		{"not a rig", false, []string{".beads/metadata.json"}, nil, false},
		{"toolbox shape", true, []string{".beads/metadata.json", "mayor/rig/.beads/redirect", "mayor/rig/.beads/metadata.json"}, nil, true},
		{"beads is a file", true, []string{".beads"}, nil, true},
		{"metadata stat error", true, nil, []string{".beads/metadata.json"}, true},
		{"redirect stat error", true, []string{".beads/metadata.json"}, []string{".beads/redirect"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := t.TempDir()
			path := filepath.Join(rig, "mayor", "rig")
			must := func(err error) {
				if err != nil {
					t.Fatal(err)
				}
			}
			for _, f := range tc.files {
				p := filepath.Join(rig, filepath.FromSlash(f))
				must(os.MkdirAll(filepath.Dir(p), 0o755))
				must(os.WriteFile(p, []byte("{}"), 0o644))
			}
			for _, f := range tc.selfLinks {
				p := filepath.Join(rig, filepath.FromSlash(f))
				must(os.MkdirAll(filepath.Dir(p), 0o755))
				must(os.Symlink(p, p))
			}
			want := path
			if tc.rigRoot {
				want = rig
			}
			if got := (Root{Name: "hm", Path: path, IsRig: tc.isRig}).BeadsWorkDir(); got != want {
				t.Fatalf("BeadsWorkDir %q, want %q", got, want)
			}
		})
	}
}
