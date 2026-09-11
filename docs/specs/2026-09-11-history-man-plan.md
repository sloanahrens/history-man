# history-man (hm) v1 Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking. In the gastown town each task below is one rig bead; a polecat sees only its bead, so every task restates the names it consumes.

**Goal:** Ship history-man M1 — a Go CLI that syncs beads and docs from every rig into Postgres/pgvector and answers `hm query` / `hm related` with reranked, provenance-tagged parents.

**Architecture:** Sources (`bd` CLI, filesystem) → chunker → provider (Ollama embed/rerank behind an interface) → Postgres (pgvector + tsvector). Query = SQL metadata prefilter → hybrid vector + FTS top-30 → RRF → reranker → top-6 parents. The CLI is the contract; the gastown plugin and om are callers.

**Tech Stack:** Go 1.27, stdlib `flag` CLI, `jackc/pgx/v5`, `pgvector/pgvector-go`, `testcontainers-go` (tests), Docker (`pgvector/pgvector:pg17`), native Ollama.

**Spec:** `~/.claude/docs/specs/2026-09-11-history-man-design.md` — executors read both.

## Global Constraints

- Go `1.27` minimum; module `github.com/sloanahrens/history-man`; binary `hm`.
- Runtime dependencies limited to `github.com/jackc/pgx/v5` and `github.com/pgvector/pgvector-go`; `github.com/testcontainers/testcontainers-go` (+ its `modules/postgres`) is test-only. No CLI framework, no migration framework, no tokenizer.
- Makefile targets `build`, `test`, `lint`, `install`, `clean`; `lint` = `go vet ./...` + `gofmt -l` must print nothing.
- The Go library is never public: everything under `internal/`.
- Every command accepts `--json`. Exit codes: 0 success (empty result is success), 2 execution error; only `status` returns 1 (unhealthy/stale).
- Tests never call a model: the `stub` provider is the only provider in tests. Tests that need Postgres use testcontainers; the suite is Docker-backed and runs under the town container slot.
- Postgres host port `5433`, compose project `hm`, container `hm-postgres`, volume `hm-pgdata`, image `pgvector/pgvector:pg17`.
- Chunk limits: child ≤ 1600 chars, overlap 200 chars, parent cap 8000 chars. Token counts are chars/4, never a tokenizer.
- Default embed model `qwen3-embedding:0.6b` (dim 1024, verified) via Ollama at `http://localhost:11434`; default reranker provider `llamacpp` at `http://localhost:8012` (`llama-server --reranking`, model `qwen3-reranker-0.6b`) — the 2026-09-11 probe showed Ollama cannot rank with the reranker GGUFs it can pull (flat logprobs). Both runtimes native on the host, never in compose.
- Commit messages: no AI attribution. Conventional prefixes (`feat:`, `test:`, `docs:`, `chore:`).

---

## File Structure

```
cmd/hm/main.go                       entry; calls cli.Run(os.Args[1:], os.Stdout, os.Stderr) and exits with its code
internal/cli/cli.go                  subcommand switch, --json plumbing, exit-code mapping
internal/cli/cmd_*.go                one file per command (up, down, sync, reindex, query, related, status, eval)
internal/config/config.go            Config struct, Load(path) with defaults, HM_CONFIG, ~ expansion
internal/compose/compose.go          embedded docker-compose.yml; Up(ctx, w) / Down(ctx, w) shelling to docker compose
internal/compose/docker-compose.yml  the embedded file (also copied to repo root)
internal/store/store.go              Store: Open(dsn), Migrate(), Close()
internal/store/migrations/0001_init.sql
internal/store/documents.go          UpsertDocument, Tombstone, ListSourceIDs, GetDocument
internal/store/chunks.go             ReplaceChunks, ChunksMissingEmbedding, PutEmbedding, EnsureIndex
internal/store/cursors.go            GetCursor, PutCursor
internal/store/search.go             VectorTopK, TextTopK (both take a Filter), NeighborsOf
internal/store/testdb/testdb.go      test helper: testcontainers Postgres → *Store (skips if no Docker)
internal/model/model.go              Document, Chunk, Provenance, Hit, Filter — shared value types
internal/chunk/chunk.go              Split(units []Unit) []Chunk; Window(body, childText string) (string, bool)
internal/provider/provider.go        Embedder, Reranker, Generator interfaces; New(cfg) registry
internal/provider/stub/stub.go       deterministic embedder + reranker
internal/provider/ollama/ollama.go   Embedder + Reranker over Ollama HTTP
internal/provider/llamacpp/llamacpp.go Reranker over llama-server /v1/rerank
internal/source/source.go            Source interface: Name(), Roots(cfg), Scan(ctx, root) ([]RawDoc, ids, error)
internal/source/beads/beads.go       bd list/show invocation, Render(Issue) → Document + Units
internal/source/docs/docs.go         doc walk, heading units, HEAD commit
internal/sync/sync.go                Run(ctx, deps, opts) Report — cursor diff, upsert, embed
internal/rank/rrf.go                 Fuse(lists ...[]Scored, k int) []Scored
internal/query/query.go              Query(ctx, deps, text, filter, limit) []Hit; Related(ctx, deps, beadID) []Hit
internal/status/status.go            Collect(ctx, deps) Report; Report.Healthy() bool
internal/eval/eval.go                Load(path) []Case; Run(ctx, deps, cases) Result (recall@6)
contrib/gastown/plugins/hm-sync/plugin.md, run.sh
contrib/gastown/deploy.sh, deploy_test.sh
.github/workflows/ci.yml
docs/adr/0001-pgvector-over-sqlite.md, CONTEXT.md, README.md, Makefile, .om.json, eval/golden.jsonl
```

Shared value types (`internal/model/model.go`) — every task consumes these exactly:

```go
package model

import "time"

type Kind string

const (
	KindBead    Kind = "bead"
	KindDoc     Kind = "doc"
	KindVerdict Kind = "verdict" // M2
	KindCommit  Kind = "commit"  // M2
)

// Provenance is the typed reference from a hit back to its origin. Only the
// fields for the document's Kind are set; the rest stay empty and are omitted.
type Provenance struct {
	Rig       string   `json:"rig,omitempty"`
	ID        string   `json:"id,omitempty"`        // bead id
	Field     string   `json:"field,omitempty"`     // description | acceptance | notes:<section> | comment:<n>
	UpdatedAt string   `json:"updated_at,omitempty"`
	Repo      string   `json:"repo,omitempty"`
	Path      string   `json:"path,omitempty"`
	Heading   string   `json:"heading,omitempty"`
	Commit    string   `json:"commit,omitempty"`
	MR        string   `json:"mr,omitempty"`
	ReviewedSHA string `json:"reviewed_sha,omitempty"`
	FindingID string   `json:"finding_id,omitempty"`
	SHA       string   `json:"sha,omitempty"`
	Paths     []string `json:"paths,omitempty"`
}

// Metadata is the prefilter shape stored in documents.metadata.
type Metadata struct {
	Status    string   `json:"status,omitempty"`
	Type      string   `json:"type,omitempty"`
	Priority  *int     `json:"priority,omitempty"`
	Labels    []string `json:"labels,omitempty"`
	Paths     []string `json:"paths,omitempty"`
	Deps      []string `json:"deps,omitempty"`      // bead ids this bead depends on (beads only)
	UpdatedAt string   `json:"updated_at,omitempty"` // RFC3339
}

// Unit is a natural boundary inside a document before size splitting.
type Unit struct {
	Text       string
	Provenance Provenance // child-level fields only (Field / Heading / FindingID)
}

type Document struct {
	Kind            Kind
	Rig             string
	SourceID        string
	Title           string
	Body            string
	Metadata        Metadata
	Provenance      Provenance
	ContentHash     string
	SourceUpdatedAt *time.Time
	Units           []Unit // input to the chunker; not stored as-is
}

type Chunk struct {
	Ordinal    int
	Text       string
	Provenance Provenance
}

type Filter struct {
	Rigs, Kinds, Statuses, Labels, Paths, Types []string
	Priority        *int
	Since, Until    *time.Time
	IncludeDeleted  bool
}

type Hit struct {
	Rank            int        `json:"rank"`
	Score           float64    `json:"score"`
	Kind            Kind       `json:"kind"`
	Rig             string     `json:"rig"`
	ID              string     `json:"id"`
	Title           string     `json:"title"`
	Body            string     `json:"body"`
	Truncated       bool       `json:"truncated"`
	Provenance      Provenance `json:"provenance"`
	ChildProvenance Provenance `json:"child_provenance"`
	Via             string     `json:"via,omitempty"` // related only: semantic | dep+semantic | dep
	docID           int64
	chunkID         int64
}
```

Task dependency graph (for bead deps): 1 → {2, 3, 4, 5}; 6 needs {2, 5}; 7 needs {2, 5}; 8 needs {3, 4, 6, 7}; 9 needs 8; 10 needs {8, 9}; 11 needs 10; 12 needs 8; 13 needs 10; 14 needs 4; 15 needs 12; 16 needs {10, 14, 15}. M2/M3 tasks are blocked on 16.

---

### Task 1: Repo scaffold, CLI dispatcher, ADR, CONTEXT.md

**Files:**
- Create: `go.mod`, `cmd/hm/main.go`, `internal/cli/cli.go`, `internal/cli/cli_test.go`, `internal/model/model.go`, `Makefile`, `.gitignore`, `README.md`, `CONTEXT.md`, `docs/adr/0001-pgvector-over-sqlite.md`

**Interfaces:**
- Produces: `cli.Run(args []string, stdout, stderr io.Writer) int`; `cli.Command` registry `cli.Register(name string, fn func(ctx context.Context, args []string, out *Output) error)`; `cli.Output{JSON bool; W io.Writer}` with `out.Print(v any)` (JSON when `--json`, else `fmt.Fprintln` of `v`); error type `cli.ExitError{Code int; Err error}`.
- Produces: `internal/model` exactly as listed under File Structure.

- [ ] **Step 1: Initialise the module and write the failing dispatcher test**

```bash
git init -b main && go mod init github.com/sloanahrens/history-man
```

`internal/cli/cli_test.go`:
```go
package cli

import (
	"bytes"
	"context"
	"strings"
	"testing"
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
```

- [ ] **Step 2: Run to verify it fails**

Run: `go test ./internal/cli/ -run TestRun -v`
Expected: FAIL — `undefined: Run`

- [ ] **Step 3: Implement the dispatcher**

`internal/cli/cli.go`:
```go
// Package cli is hm's command surface. Every command is registered by name,
// receives already-split args, and reports failure through ExitError so the
// exit code is the contract, never a printed string.
package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
)

// Version is stamped at build time via -ldflags "-X ...cli.Version=".
var Version = "dev"

type Output struct {
	JSON bool
	W    io.Writer
}

func (o *Output) Print(v any) error {
	if o.JSON {
		enc := json.NewEncoder(o.W)
		enc.SetIndent("", "  ")
		return enc.Encode(v)
	}
	_, err := fmt.Fprintln(o.W, v)
	return err
}

type ExitError struct {
	Code int
	Err  error
}

func (e ExitError) Error() string { return e.Err.Error() }
func (e ExitError) Unwrap() error { return e.Err }

type Func func(ctx context.Context, args []string, out *Output) error

var commands = map[string]Func{}

func Register(name string, fn Func) { commands[name] = fn }

func usage(w io.Writer) {
	names := make([]string, 0, len(commands))
	for n := range commands {
		names = append(names, n)
	}
	sort.Strings(names)
	fmt.Fprintf(w, "usage: hm <command> [--json] [flags]\ncommands: %s\n", strings.Join(names, " "))
}

// stripJSON removes --json from anywhere in args so subcommands need not
// declare it.
func stripJSON(args []string) ([]string, bool) {
	rest := args[:0:0]
	found := false
	for _, a := range args {
		if a == "--json" {
			found = true
			continue
		}
		rest = append(rest, a)
	}
	return rest, found
}

func Run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		usage(stderr)
		return 2
	}
	name, rest := args[0], args[1:]
	fn, ok := commands[name]
	if !ok {
		fmt.Fprintf(stderr, "hm: unknown command %q\n", name)
		usage(stderr)
		return 2
	}
	rest, jsonOut := stripJSON(rest)
	out := &Output{JSON: jsonOut, W: stdout}
	err := fn(context.Background(), rest, out)
	if err == nil {
		return 0
	}
	var ee ExitError
	if errors.As(err, &ee) {
		fmt.Fprintf(stderr, "hm %s: %v\n", name, ee.Err)
		return ee.Code
	}
	fmt.Fprintf(stderr, "hm %s: %v\n", name, err)
	return 2
}

func init() {
	Register("version", func(ctx context.Context, args []string, out *Output) error {
		if out.JSON {
			return out.Print(map[string]string{"version": Version})
		}
		return out.Print("hm " + Version)
	})
}
```

`cmd/hm/main.go`:
```go
package main

import (
	"os"

	"github.com/sloanahrens/history-man/internal/cli"
)

func main() { os.Exit(cli.Run(os.Args[1:], os.Stdout, os.Stderr)) }
```

Write `internal/model/model.go` verbatim from the File Structure section (add the `time` import).

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test ./... -v`
Expected: PASS (4 tests)

- [ ] **Step 5: Makefile, .gitignore, docs**

`Makefile`:
```make
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -X github.com/sloanahrens/history-man/internal/cli.Version=$(VERSION)

.PHONY: build test lint install clean
build:
	go build -ldflags "$(LDFLAGS)" -o bin/hm ./cmd/hm
test:
	go test ./... -count=1
lint:
	go vet ./...
	@test -z "$$(gofmt -l . | tee /dev/stderr)"
install:
	go install -ldflags "$(LDFLAGS)" ./cmd/hm
clean:
	rm -rf bin
```

`.gitignore`: `bin/`, `*.test`, `coverage.out`.

`docs/adr/0001-pgvector-over-sqlite.md`: copy Appendix A of the spec verbatim (title `# ADR 0001: pgvector in Postgres over SQLite + sqlite-vec`, then Status/Context/Decision/Consequences).

`CONTEXT.md`: the Glossary block from the spec's Further Notes as a definition list, headed `# history-man — domain vocabulary`, one term per `**Term** — definition` line: Source, Document, Child, Provenance, Recall, Sync, Tombstone, Kind.

`README.md`: name, one-paragraph purpose, `make build`, `hm up`, `hm sync`, `hm query "text"`, link to the spec path and to `docs/adr/`.

- [ ] **Step 6: Lint and commit**

Run: `make lint && make test`
Expected: no gofmt output, PASS

```bash
git add -A && git commit -m "chore: scaffold hm module, CLI dispatcher, ADR 0001, CONTEXT.md"
```

---

### Task 2: Config loading

**Files:**
- Create: `internal/config/config.go`, `internal/config/config_test.go`

**Interfaces:**
- Produces: `config.Config` (fields below), `config.Load(path string) (Config, error)` (empty path → `$HM_CONFIG` → `~/.config/hm/config.json`; a missing file yields defaults), `config.Default() Config`, `(Config).Roots() []Root` where `Root{Name, Path string; IsRig bool}` — rig roots resolve to `<town_root>/<name>/mayor/rig`; extra repos to themselves; `exclude_rigs` removed.

- [ ] **Step 1: Write the failing tests**

```go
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
		"beads":   filepath.Join(town, "beads", "mayor", "rig"),
		"gastown": filepath.Join(town, "gastown", "mayor", "rig"),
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
```

- [ ] **Step 2: Run to verify failure**

Run: `go test ./internal/config/ -v`
Expected: FAIL — `undefined: Default`

- [ ] **Step 3: Implement**

```go
// Package config loads ~/.config/hm/config.json with defaults for every
// field, so a missing file is a valid configuration.
package config

import (
	"encoding/json"
	"errors"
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

func Default() Config {
	return Config{
		DatabaseURL:  "postgres://hm:hm@localhost:5433/hm",
		TownRoot:     expand("~/gt"),
		ExtraRepos:   []string{expand("~/.claude")},
		DocGlobs:     []string{"docs/**/*.md", "CONTEXT.md"},
		Embed:        Provider{Provider: "ollama", Model: "qwen3-embedding:0.6b", URL: "http://localhost:11434", Dim: 1024},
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
			out = append(out, Root{Name: n, Path: filepath.Join(c.TownRoot, n, "mayor", "rig"), IsRig: true})
		}
	}
	for _, p := range c.ExtraRepos {
		out = append(out, Root{Name: filepath.Base(p), Path: p})
	}
	return out, nil
}
```

Note: `Embed.Dim` is only used when the provider cannot report its own dimension (stub uses it); the Ollama provider reports the dimension from its first embedding.

- [ ] **Step 4: Run tests, lint, commit**

Run: `go test ./internal/config/ -v && make lint`
Expected: PASS

```bash
git add internal/config && git commit -m "feat: config loading with defaults, HM_CONFIG, rig roots"
```

---

### Task 3: Store, migrations, compose lifecycle, testcontainers harness

**Files:**
- Create: `internal/store/store.go`, `internal/store/migrations/0001_init.sql`, `internal/store/migrate.go`, `internal/store/store_test.go`, `internal/store/testdb/testdb.go`, `internal/compose/compose.go`, `internal/compose/docker-compose.yml`, `internal/compose/compose_test.go`, `internal/cli/cmd_up.go`, `docker-compose.yml` (repo root, identical copy)

**Interfaces:**
- Consumes: `config.Load`, `cli.Register`, `cli.ExitError`.
- Produces: `store.Open(ctx, dsn) (*Store, error)`, `(*Store).Migrate(ctx) (applied []int, err)`, `(*Store).Close()`, `(*Store).Pool() *pgxpool.Pool`, `(*Store).SchemaVersion(ctx) (int, error)`; `testdb.New(t *testing.T) *store.Store` (starts `pgvector/pgvector:pg17` via testcontainers, migrates, `t.Skip` if Docker is unavailable); `compose.Up(ctx, w io.Writer) error`, `compose.Down(ctx, w) error`, `compose.File() []byte`.

- [ ] **Step 1: Write the failing store test**

```go
package store_test

import (
	"context"
	"testing"

	"github.com/sloanahrens/history-man/internal/store/testdb"
)

func TestMigrateCreatesSchemaAndIsIdempotent(t *testing.T) {
	s := testdb.New(t)
	ctx := context.Background()
	v, err := s.SchemaVersion(ctx)
	if err != nil || v != 1 {
		t.Fatalf("version %d err %v", v, err)
	}
	applied, err := s.Migrate(ctx)
	if err != nil || len(applied) != 0 {
		t.Fatalf("second migrate applied %v err %v", applied, err)
	}
	for _, tbl := range []string{"documents", "chunks", "chunk_embeddings", "sync_cursors"} {
		var n int
		if err := s.Pool().QueryRow(ctx, `select count(*) from information_schema.tables where table_name=$1`, tbl).Scan(&n); err != nil || n != 1 {
			t.Fatalf("table %s missing (n=%d err=%v)", tbl, n, err)
		}
	}
	var ext int
	s.Pool().QueryRow(ctx, `select count(*) from pg_extension where extname='vector'`).Scan(&ext)
	if ext != 1 {
		t.Fatal("vector extension not installed")
	}
}
```

- [ ] **Step 2: Run to verify failure**

Run: `go test ./internal/store/ -v`
Expected: FAIL — package `testdb` not found

- [ ] **Step 3: Migration SQL**

`internal/store/migrations/0001_init.sql`:
```sql
create extension if not exists vector;

create table documents (
  id bigserial primary key,
  kind text not null,
  rig text not null,
  source_id text not null,
  title text not null,
  body text not null,
  metadata jsonb not null default '{}',
  provenance jsonb not null default '{}',
  content_hash text not null,
  source_updated_at timestamptz,
  synced_at timestamptz not null default now(),
  deleted_at timestamptz,
  unique (kind, rig, source_id)
);
create index documents_metadata_gin on documents using gin (metadata jsonb_path_ops);
create index documents_kind_rig on documents (kind, rig);

create table chunks (
  id bigserial primary key,
  document_id bigint not null references documents(id) on delete cascade,
  ordinal int not null,
  text text not null,
  tsv tsvector generated always as (to_tsvector('english', text)) stored,
  provenance jsonb not null default '{}',
  unique (document_id, ordinal)
);
create index chunks_tsv_gin on chunks using gin (tsv);

create table chunk_embeddings (
  chunk_id bigint not null references chunks(id) on delete cascade,
  model text not null,
  dim int not null,
  embedding vector not null,
  primary key (chunk_id, model)
);

create table sync_cursors (
  source text not null,
  rig text not null,
  cursor jsonb not null,
  ran_at timestamptz not null,
  primary key (source, rig)
);
```

- [ ] **Step 4: Store and migrator**

`internal/store/store.go`:
```go
// Package store is the only package that speaks SQL. Everything above it
// works in model types.
package store

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"
)

type Store struct{ pool *pgxpool.Pool }

func Open(ctx context.Context, dsn string) (*Store, error) {
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return nil, err
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, err
	}
	return &Store{pool: pool}, nil
}

func (s *Store) Pool() *pgxpool.Pool { return s.pool }
func (s *Store) Close()              { s.pool.Close() }
```

`internal/store/migrate.go`:
```go
package store

import (
	"context"
	"embed"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

//go:embed migrations/*.sql
var migrations embed.FS

// Migrate applies every migrations/NNNN_*.sql whose NNNN is above the
// recorded schema version, in order, each in its own transaction.
func (s *Store) Migrate(ctx context.Context) ([]int, error) {
	if _, err := s.pool.Exec(ctx, `create table if not exists schema_migrations (version int primary key, applied_at timestamptz not null default now())`); err != nil {
		return nil, err
	}
	current, err := s.SchemaVersion(ctx)
	if err != nil {
		return nil, err
	}
	entries, err := migrations.ReadDir("migrations")
	if err != nil {
		return nil, err
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	var applied []int
	for _, e := range entries {
		v, err := strconv.Atoi(strings.SplitN(e.Name(), "_", 2)[0])
		if err != nil {
			return applied, fmt.Errorf("bad migration name %q", e.Name())
		}
		if v <= current {
			continue
		}
		sqlb, _ := migrations.ReadFile("migrations/" + e.Name())
		tx, err := s.pool.Begin(ctx)
		if err != nil {
			return applied, err
		}
		if _, err := tx.Exec(ctx, string(sqlb)); err != nil {
			tx.Rollback(ctx)
			return applied, fmt.Errorf("migration %d: %w", v, err)
		}
		if _, err := tx.Exec(ctx, `insert into schema_migrations(version) values ($1)`, v); err != nil {
			tx.Rollback(ctx)
			return applied, err
		}
		if err := tx.Commit(ctx); err != nil {
			return applied, err
		}
		applied = append(applied, v)
	}
	return applied, nil
}

func (s *Store) SchemaVersion(ctx context.Context) (int, error) {
	var v *int
	err := s.pool.QueryRow(ctx, `select max(version) from schema_migrations`).Scan(&v)
	if err != nil {
		if strings.Contains(err.Error(), "does not exist") {
			return 0, nil
		}
		return 0, err
	}
	if v == nil {
		return 0, nil
	}
	return *v, nil
}
```

`internal/store/testdb/testdb.go`:
```go
// Package testdb starts a throwaway pgvector Postgres for tests. Docker-backed:
// in the gastown town this suite runs under the container slot.
package testdb

import (
	"context"
	"os/exec"
	"testing"
	"time"

	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/sloanahrens/history-man/internal/store"
)

func New(t *testing.T) *store.Store {
	t.Helper()
	if err := exec.Command("docker", "info").Run(); err != nil {
		t.Skip("docker unavailable: " + err.Error())
	}
	ctx := context.Background()
	c, err := postgres.Run(ctx, "pgvector/pgvector:pg17",
		postgres.WithDatabase("hm"), postgres.WithUsername("hm"), postgres.WithPassword("hm"),
		testcontainers.WithWaitStrategy(wait.ForLog("database system is ready to accept connections").WithOccurrence(2).WithStartupTimeout(60*time.Second)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Terminate(ctx) })
	dsn, err := c.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	if _, err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	return s
}
```

Run: `go get github.com/jackc/pgx/v5 github.com/pgvector/pgvector-go github.com/testcontainers/testcontainers-go github.com/testcontainers/testcontainers-go/modules/postgres && go mod tidy`

- [ ] **Step 5: Run the store test**

Run: `go test ./internal/store/ -v`
Expected: PASS (container starts; ~10 s)

- [ ] **Step 6: Compose package and `hm up` / `hm down`**

`internal/compose/docker-compose.yml` (copy identically to repo-root `docker-compose.yml`):
```yaml
name: hm
services:
  postgres:
    image: pgvector/pgvector:pg17
    container_name: hm-postgres
    environment:
      POSTGRES_USER: hm
      POSTGRES_PASSWORD: hm
      POSTGRES_DB: hm
    ports:
      - "5433:5432"
    volumes:
      - hm-pgdata:/var/lib/postgresql/data
    healthcheck:
      test: ["CMD-SHELL", "pg_isready -U hm -d hm"]
      interval: 2s
      timeout: 2s
      retries: 30
volumes:
  hm-pgdata:
```

`internal/compose/compose.go`:
```go
// Package compose owns the Postgres container. The compose file is embedded
// so `hm up` works from any cwd; the same file sits at the repo root for
// hand use.
package compose

import (
	"bytes"
	"context"
	_ "embed"
	"io"
	"os/exec"
)

//go:embed docker-compose.yml
var file []byte

func File() []byte { return file }

func run(ctx context.Context, w io.Writer, args ...string) error {
	cmd := exec.CommandContext(ctx, "docker", append([]string{"compose", "-p", "hm", "-f", "-"}, args...)...)
	cmd.Stdin = bytes.NewReader(file)
	cmd.Stdout, cmd.Stderr = w, w
	return cmd.Run()
}

func Up(ctx context.Context, w io.Writer) error   { return run(ctx, w, "up", "-d", "--wait") }
func Down(ctx context.Context, w io.Writer) error { return run(ctx, w, "stop") }
```

`internal/compose/compose_test.go`:
```go
package compose

import (
	"strings"
	"testing"
)

func TestEmbeddedFileMatchesContract(t *testing.T) {
	f := string(File())
	for _, want := range []string{"pgvector/pgvector:pg17", "hm-postgres", `"5433:5432"`, "hm-pgdata", "pg_isready"} {
		if !strings.Contains(f, want) {
			t.Fatalf("compose file lacks %q", want)
		}
	}
}
```

`internal/cli/cmd_up.go`:
```go
package cli

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"time"

	"github.com/sloanahrens/history-man/internal/compose"
	"github.com/sloanahrens/history-man/internal/config"
	"github.com/sloanahrens/history-man/internal/store"
)

func init() {
	Register("up", cmdUp)
	Register("down", func(ctx context.Context, args []string, out *Output) error {
		if err := compose.Down(ctx, os.Stderr); err != nil {
			return ExitError{2, fmt.Errorf("docker compose stop: %w", err)}
		}
		return out.Print(map[string]string{"status": "stopped"})
	})
}

func cmdUp(ctx context.Context, args []string, out *Output) error {
	cfg, err := config.Load("")
	if err != nil {
		return ExitError{2, err}
	}
	if err := compose.Up(ctx, os.Stderr); err != nil {
		return ExitError{2, fmt.Errorf("docker compose up: %w", err)}
	}
	s, err := store.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return ExitError{2, fmt.Errorf("postgres at %s: %w", cfg.DatabaseURL, err)}
	}
	defer s.Close()
	applied, err := s.Migrate(ctx)
	if err != nil {
		return ExitError{2, err}
	}
	report := map[string]any{"postgres": "ready", "migrations_applied": applied, "embed": "ok", "rerank": "ok"}
	c := &http.Client{Timeout: 2 * time.Second}
	if _, err := c.Get(cfg.Embed.URL + "/api/tags"); err != nil {
		report["embed"] = "unreachable at " + cfg.Embed.URL + " (brew services start ollama)"
	}
	if cfg.Rerank.Provider != "stub" {
		if _, err := c.Get(cfg.Rerank.URL + "/health"); err != nil {
			report["rerank"] = "unreachable at " + cfg.Rerank.URL + " (see docs/spikes/2026-09-rerank-runtime.md)"
		}
	}
	return out.Print(report)
}
```

- [ ] **Step 7: Test, lint, commit**

Run: `go test ./... && make lint`
Expected: PASS

```bash
git add -A && git commit -m "feat: store with embedded migrations, testcontainers harness, compose up/down"
```

---

### Task 4: Provider seam and stub provider

**Files:**
- Create: `internal/provider/provider.go`, `internal/provider/stub/stub.go`, `internal/provider/stub/stub_test.go`, `internal/provider/provider_test.go`

**Interfaces:**
- Consumes: `config.Provider`.
- Produces:
  ```go
  type Embedder interface { Embed(ctx context.Context, texts []string) ([][]float32, error); Model() string; Dim() int }
  type Reranker interface { Rerank(ctx context.Context, query string, docs []string) ([]float64, error); Model() string }
  type Generator interface { Generate(ctx context.Context, prompt string) (string, error) }
  func NewEmbedder(p config.Provider) (Embedder, error)   // "stub" | "ollama"
  func NewReranker(p config.Provider) (Reranker, error)   // "stub" | "ollama" | "llamacpp"
  ```
  `stub.Embedder{Dimension int; ModelName string}` and `stub.Reranker{}`. Ollama/llamacpp constructors are registered by Task 14 through `provider.RegisterEmbedder(name, func(config.Provider) (Embedder, error))` / `RegisterReranker`.

- [ ] **Step 1: Failing tests**

`internal/provider/stub/stub_test.go`:
```go
package stub

import (
	"context"
	"math"
	"testing"
)

func TestEmbedDeterministicUnitLength(t *testing.T) {
	e := Embedder{Dimension: 16, ModelName: "stub"}
	a, _ := e.Embed(context.Background(), []string{"hello world", "hello world"})
	if len(a) != 2 || len(a[0]) != 16 {
		t.Fatalf("shape %d x %d", len(a), len(a[0]))
	}
	for i := range a[0] {
		if a[0][i] != a[1][i] {
			t.Fatal("same text must embed identically")
		}
	}
	var norm float64
	for _, v := range a[0] {
		norm += float64(v * v)
	}
	if math.Abs(norm-1) > 1e-3 {
		t.Fatalf("norm %f", norm)
	}
}

func TestEmbedSharedWordsAreCloser(t *testing.T) {
	e := Embedder{Dimension: 64, ModelName: "stub"}
	v, _ := e.Embed(context.Background(), []string{"dolt server hang", "dolt server crash", "unrelated poetry"})
	if cos(v[0], v[1]) <= cos(v[0], v[2]) {
		t.Fatal("overlapping texts must be closer than disjoint ones")
	}
}

func cos(a, b []float32) float64 {
	var s float64
	for i := range a {
		s += float64(a[i] * b[i])
	}
	return s
}

func TestRerankScoresLexicalOverlap(t *testing.T) {
	r := Reranker{}
	s, _ := r.Rerank(context.Background(), "dolt hang", []string{"the dolt server hang", "gardening"})
	if s[0] <= s[1] {
		t.Fatalf("scores %v", s)
	}
}
```

`internal/provider/provider_test.go`:
```go
package provider

import (
	"testing"

	"github.com/sloanahrens/history-man/internal/config"
)

func TestNewStubByName(t *testing.T) {
	e, err := NewEmbedder(config.Provider{Provider: "stub", Model: "stub", Dim: 8})
	if err != nil || e.Dim() != 8 {
		t.Fatalf("err %v", err)
	}
	if _, err := NewReranker(config.Provider{Provider: "stub"}); err != nil {
		t.Fatal(err)
	}
	if _, err := NewEmbedder(config.Provider{Provider: "nope"}); err == nil {
		t.Fatal("unknown provider must error")
	}
}
```

- [ ] **Step 2: Run to verify failure**

Run: `go test ./internal/provider/... -v`
Expected: FAIL — undefined types

- [ ] **Step 3: Implement**

`internal/provider/stub/stub.go`:
```go
// Package stub is the test-only provider: embeddings are hash-bucketed word
// counts (so shared words mean nearby vectors), rerank is lexical overlap.
// It is deterministic and needs no network.
package stub

import (
	"context"
	"hash/fnv"
	"math"
	"strings"
)

type Embedder struct {
	Dimension int
	ModelName string
}

func (e Embedder) Model() string { return e.ModelName }
func (e Embedder) Dim() int      { return e.Dimension }

func words(s string) []string {
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9')
	})
}

func (e Embedder) Embed(_ context.Context, texts []string) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for i, t := range texts {
		v := make([]float32, e.Dimension)
		for _, w := range words(t) {
			h := fnv.New32a()
			h.Write([]byte(w))
			v[int(h.Sum32()%uint32(e.Dimension))] += 1
		}
		var n float64
		for _, x := range v {
			n += float64(x * x)
		}
		if n == 0 {
			v[0] = 1
			n = 1
		}
		n = math.Sqrt(n)
		for j := range v {
			v[j] = float32(float64(v[j]) / n)
		}
		out[i] = v
	}
	return out, nil
}

type Reranker struct{}

func (Reranker) Model() string { return "stub" }

func (Reranker) Rerank(_ context.Context, query string, docs []string) ([]float64, error) {
	q := map[string]bool{}
	for _, w := range words(query) {
		q[w] = true
	}
	scores := make([]float64, len(docs))
	for i, d := range docs {
		seen, hits := map[string]bool{}, 0
		for _, w := range words(d) {
			if q[w] && !seen[w] {
				hits++
				seen[w] = true
			}
		}
		if len(q) > 0 {
			scores[i] = float64(hits) / float64(len(q))
		}
	}
	return scores, nil
}
```

`internal/provider/provider.go`:
```go
// Package provider is the model seam. Nothing above it knows which backend
// is loaded; backends register themselves by config name.
package provider

import (
	"context"
	"fmt"

	"github.com/sloanahrens/history-man/internal/config"
	"github.com/sloanahrens/history-man/internal/provider/stub"
)

type Embedder interface {
	Embed(ctx context.Context, texts []string) ([][]float32, error)
	Model() string
	Dim() int
}

type Reranker interface {
	Rerank(ctx context.Context, query string, docs []string) ([]float64, error)
	Model() string
}

type Generator interface {
	Generate(ctx context.Context, prompt string) (string, error)
}

var (
	embedders = map[string]func(config.Provider) (Embedder, error){}
	rerankers = map[string]func(config.Provider) (Reranker, error){}
)

func RegisterEmbedder(name string, f func(config.Provider) (Embedder, error)) { embedders[name] = f }
func RegisterReranker(name string, f func(config.Provider) (Reranker, error)) { rerankers[name] = f }

func init() {
	RegisterEmbedder("stub", func(p config.Provider) (Embedder, error) {
		d := p.Dim
		if d == 0 {
			d = 64
		}
		return stub.Embedder{Dimension: d, ModelName: "stub"}, nil
	})
	RegisterReranker("stub", func(config.Provider) (Reranker, error) { return stub.Reranker{}, nil })
}

func NewEmbedder(p config.Provider) (Embedder, error) {
	f, ok := embedders[p.Provider]
	if !ok {
		return nil, fmt.Errorf("unknown embed provider %q", p.Provider)
	}
	return f(p)
}

func NewReranker(p config.Provider) (Reranker, error) {
	f, ok := rerankers[p.Provider]
	if !ok {
		return nil, fmt.Errorf("unknown rerank provider %q", p.Provider)
	}
	return f(p)
}
```

- [ ] **Step 4: Test, lint, commit**

Run: `go test ./internal/provider/... -v && make lint`
Expected: PASS

```bash
git add internal/provider && git commit -m "feat: provider seam with deterministic stub embedder and reranker"
```

---

### Task 5: Chunker

**Files:**
- Create: `internal/chunk/chunk.go`, `internal/chunk/chunk_test.go`, `internal/chunk/testdata/long_notes.txt`, `internal/chunk/testdata/long_notes.golden.json`

**Interfaces:**
- Consumes: `model.Unit`, `model.Chunk`, `model.Provenance`.
- Produces: `chunk.Split(units []model.Unit) []model.Chunk` (ordinal assigned 0..n, provenance copied from the unit; units over `MaxChild=1600` chars split at `\n\n`, then sentence ends `. `, then hard at 1600, with `Overlap=200` chars carried from the previous piece); `chunk.Window(body, child string) (text string, truncated bool)` (returns `body` unchanged when `len(body) <= MaxParent=8000`; else the 8000-char window centred on the first occurrence of `child`, snapped outward to paragraph boundaries where possible, `truncated=true`); constants `MaxChild`, `Overlap`, `MaxParent`.

- [ ] **Step 1: Failing tests**

```go
package chunk

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/sloanahrens/history-man/internal/model"
)

func TestShortUnitsPassThrough(t *testing.T) {
	cs := Split([]model.Unit{
		{Text: "one", Provenance: model.Provenance{Field: "description"}},
		{Text: "two", Provenance: model.Provenance{Field: "comment:1"}},
	})
	if len(cs) != 2 || cs[0].Ordinal != 0 || cs[1].Ordinal != 1 || cs[1].Provenance.Field != "comment:1" {
		t.Fatalf("%+v", cs)
	}
}

func TestLongUnitSplitsWithOverlap(t *testing.T) {
	para := strings.Repeat("word ", 300) // 1500 chars
	text := para + "\n\n" + para + "\n\n" + para
	cs := Split([]model.Unit{{Text: text, Provenance: model.Provenance{Field: "notes:Log"}}})
	if len(cs) < 3 {
		t.Fatalf("got %d chunks", len(cs))
	}
	for i, c := range cs {
		if len(c.Text) > MaxChild+Overlap+2 { // tail + "\n\n" separator + a full segment
			t.Fatalf("chunk %d is %d chars", i, len(c.Text))
		}
		if c.Provenance.Field != "notes:Log" {
			t.Fatal("provenance must carry to every piece")
		}
		if i > 0 && !strings.HasPrefix(c.Text, cs[i-1].Text[len(cs[i-1].Text)-Overlap:][:50]) {
			t.Fatalf("chunk %d does not start with the previous tail", i)
		}
	}
}

func TestEmptyUnitsDropped(t *testing.T) {
	if cs := Split([]model.Unit{{Text: "  \n"}, {Text: "x"}}); len(cs) != 1 {
		t.Fatalf("%+v", cs)
	}
}

func TestWindowShortBodyUnchanged(t *testing.T) {
	w, tr := Window("short body", "body")
	if w != "short body" || tr {
		t.Fatal("must not window short bodies")
	}
}

func TestWindowCentresOnChild(t *testing.T) {
	body := strings.Repeat("a", 6000) + "\n\nNEEDLE paragraph\n\n" + strings.Repeat("b", 6000)
	w, tr := Window(body, "NEEDLE paragraph")
	if !tr || len(w) > MaxParent || !strings.Contains(w, "NEEDLE") {
		t.Fatalf("truncated=%v len=%d", tr, len(w))
	}
}

func TestGolden(t *testing.T) {
	in, _ := os.ReadFile("testdata/long_notes.txt")
	got := Split([]model.Unit{{Text: string(in), Provenance: model.Provenance{Field: "notes"}}})
	if os.Getenv("UPDATE_GOLDEN") != "" {
		b, _ := json.MarshalIndent(got, "", "  ")
		os.WriteFile("testdata/long_notes.golden.json", b, 0o644)
	}
	want, _ := os.ReadFile("testdata/long_notes.golden.json")
	b, _ := json.MarshalIndent(got, "", "  ")
	if string(b) != string(want) {
		t.Fatal("golden mismatch; run with UPDATE_GOLDEN=1 after reviewing the diff")
	}
}
```

`testdata/long_notes.txt`: ~6000 chars of markdown with `##` headings, paragraphs, a bullet list, and one 2500-char paragraph with no blank lines (forces sentence splitting). Generate the golden with `UPDATE_GOLDEN=1` once the implementation is reviewed, and commit it.

- [ ] **Step 2: Run to verify failure**

Run: `go test ./internal/chunk/ -v`
Expected: FAIL — undefined `Split`

- [ ] **Step 3: Implement**

```go
// Package chunk splits documents into children at natural boundaries and
// then by size. Limits are characters (tokens ≈ chars/4); no tokenizer.
package chunk

import (
	"strings"

	"github.com/sloanahrens/history-man/internal/model"
)

const (
	MaxChild  = 1600
	Overlap   = 200
	MaxParent = 8000
)

func Split(units []model.Unit) []model.Chunk {
	var out []model.Chunk
	for _, u := range units {
		text := strings.TrimSpace(u.Text)
		if text == "" {
			continue
		}
		for _, piece := range splitSize(text) {
			out = append(out, model.Chunk{Ordinal: len(out), Text: piece, Provenance: u.Provenance})
		}
	}
	return out
}

// splitSize returns pieces ≤ MaxChild (+Overlap of carried tail), preferring
// paragraph breaks, then sentence ends, then a hard cut.
func splitSize(text string) []string {
	if len(text) <= MaxChild {
		return []string{text}
	}
	var pieces []string
	var cur strings.Builder
	flush := func() {
		if s := strings.TrimSpace(cur.String()); s != "" {
			pieces = append(pieces, s)
		}
		cur.Reset()
	}
	for _, para := range strings.Split(text, "\n\n") {
		for _, seg := range splitHard(para) {
			if cur.Len()+len(seg)+2 > MaxChild && cur.Len() > 0 {
				// Carry the tail of the TRIMMED piece so the next piece starts with
				// exactly the text the previous one ended with (the test asserts this).
				tail := lastN(strings.TrimSpace(cur.String()), Overlap)
				flush()
				cur.WriteString(tail)
				cur.WriteString("\n\n")
			}
			cur.WriteString(seg)
			cur.WriteString("\n\n")
		}
	}
	flush()
	return pieces
}

// splitHard breaks a paragraph over MaxChild at sentence ends, else hard.
func splitHard(p string) []string {
	if len(p) <= MaxChild {
		return []string{p}
	}
	var out []string
	for len(p) > MaxChild {
		cut := strings.LastIndex(p[:MaxChild], ". ")
		if cut < MaxChild/2 {
			cut = MaxChild
		} else {
			cut += 1
		}
		out = append(out, strings.TrimSpace(p[:cut]))
		p = strings.TrimSpace(p[cut:])
	}
	if p != "" {
		out = append(out, p)
	}
	return out
}

func lastN(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[len(s)-n:]
}

// Window returns body when it fits MaxParent; otherwise the MaxParent-char
// window around the first occurrence of child, widened to paragraph
// boundaries when that does not exceed the cap.
func Window(body, child string) (string, bool) {
	if len(body) <= MaxParent {
		return body, false
	}
	at := strings.Index(body, child)
	if at < 0 {
		at = 0
	}
	start := at + len(child)/2 - MaxParent/2
	if start < 0 {
		start = 0
	}
	end := start + MaxParent
	if end > len(body) {
		end = len(body)
		start = end - MaxParent
	}
	if i := strings.LastIndex(body[:start+1], "\n\n"); i >= 0 && at-i < MaxParent-len(child) {
		start = i + 2
	}
	if j := strings.Index(body[end-1:], "\n\n"); j >= 0 && end-1+j-start <= MaxParent {
		end = end - 1 + j
	}
	return body[start:end], true
}
```

- [ ] **Step 4: Test, generate golden, lint, commit**

Run: `go test ./internal/chunk/ -v` then `UPDATE_GOLDEN=1 go test ./internal/chunk/ -run TestGolden` then `go test ./internal/chunk/ -v && make lint`
Expected: PASS; review `long_notes.golden.json` by eye (pieces ≤1800 chars, overlap visible).

```bash
git add internal/chunk && git commit -m "feat: chunker with boundary, paragraph, sentence splitting and parent windowing"
```

---

### Task 6: Beads source

**Files:**
- Create: `internal/source/source.go`, `internal/source/beads/beads.go`, `internal/source/beads/render.go`, `internal/source/beads/beads_test.go`, `internal/source/beads/testdata/fakebd` (executable shell script), `internal/source/beads/testdata/list.json`, `internal/source/beads/testdata/show_gt-1.json`

**Interfaces:**
- Consumes: `model.*`, `config.Root`.
- Produces:
  ```go
  // internal/source
  type Listing struct{ ID string; UpdatedAt time.Time }
  type Source interface {
      Name() string                                                   // "beads" | "docs"
      List(ctx context.Context, root config.Root) ([]Listing, error)  // cheap id+updated_at scan
      Fetch(ctx context.Context, root config.Root, id string) (model.Document, error)
  }
  // internal/source/beads
  type Beads struct{ BD string }   // path to bd binary, default "bd"
  func Render(iss Issue) model.Document   // exported for the chunker golden
  type Issue struct { ID, Title, Status, IssueType, Description, AcceptanceCriteria, Notes string; Priority int; Labels []string; CreatedAt, UpdatedAt string; Comments []Comment; Dependencies []Dep }
  type Comment struct{ Author, CreatedAt, Text string }
  type Dep struct{ IssueID, DependsOnID, Type string }
  ```
  `Render` sets `Kind=bead`, `Rig=root.Name` (set by caller), `SourceID=ID`, `Title`, `Body` (header line, description, acceptance, notes, comments, deps), `Metadata{Status, Type, Priority, Labels, Deps, UpdatedAt}` (`Deps` = ids this bead depends on, from `Dependencies` where `IssueID == ID`), `Provenance{Rig, ID, UpdatedAt}`, `ContentHash=sha256(body)`, and `Units` with `Field` ∈ `description`, `acceptance`, `notes:<section>` (split on `## `; unsectioned notes get `notes`), `comment:<n>` (1-based).

- [ ] **Step 1: Fixture fake `bd` and failing tests**

`testdata/fakebd` (chmod +x):
```bash
#!/usr/bin/env bash
# Fake bd: answers `bd -C <dir> list --json ...` and `bd -C <dir> show <id> --json --include-comments`
# from files in the directory named by $FAKEBD_DIR. Records every argv line to $FAKEBD_LOG.
set -euo pipefail
echo "$*" >> "${FAKEBD_LOG:-/dev/null}"
while [[ $# -gt 0 ]]; do case "$1" in -C) shift 2;; *) break;; esac; done
case "$1" in
  list) cat "$FAKEBD_DIR/list.json";;
  show) cat "$FAKEBD_DIR/show_$2.json";;
  *) echo "fakebd: unsupported $*" >&2; exit 1;;
esac
```

`testdata/list.json`: `[{"id":"gt-1","updated_at":"2026-09-10T10:00:00Z"},{"id":"gt-2","updated_at":"2026-09-11T10:00:00Z"}]`

`testdata/show_gt-1.json` (the `bd show --json` array shape):
```json
[{"id":"gt-1","title":"Dolt hang on push","status":"closed","issue_type":"bug","priority":1,
  "labels":["dolt","incident"],"description":"Push hung for 3h.\n\nRoot cause: LOCK file.",
  "acceptance_criteria":"push completes under 60s","notes":"## Log\nfirst\n## Fix\nremoved wait",
  "created_at":"2026-09-01T00:00:00Z","updated_at":"2026-09-10T10:00:00Z",
  "comments":[{"author":"Sloan Ahrens","created_at":"2026-09-02T00:00:00Z","text":"commit: abc123 — fix"}],
  "dependencies":[{"issue_id":"gt-1","depends_on_id":"gt-0","type":"blocks"}]}]
```

`beads_test.go`:
```go
package beads

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sloanahrens/history-man/internal/config"
	"github.com/sloanahrens/history-man/internal/model"
)

func fake(t *testing.T) (Beads, config.Root, string) {
	t.Helper()
	wd, _ := os.Getwd()
	log := filepath.Join(t.TempDir(), "argv.log")
	t.Setenv("FAKEBD_DIR", filepath.Join(wd, "testdata"))
	t.Setenv("FAKEBD_LOG", log)
	return Beads{BD: filepath.Join(wd, "testdata", "fakebd")}, config.Root{Name: "gastown", Path: "/town/gastown/mayor/rig", IsRig: true}, log
}

func TestListUsesLimitZeroAndAllStatuses(t *testing.T) {
	b, root, log := fake(t)
	ls, err := b.List(context.Background(), root)
	if err != nil || len(ls) != 2 || ls[1].ID != "gt-2" {
		t.Fatalf("%v %v", ls, err)
	}
	argv, _ := os.ReadFile(log)
	for _, want := range []string{"-C /town/gastown/mayor/rig", "list", "--json", "--limit 0", "--status open,in_progress,blocked,deferred,closed"} {
		if !strings.Contains(string(argv), want) {
			t.Fatalf("argv %q lacks %q", argv, want)
		}
	}
}

func TestFetchRendersDocument(t *testing.T) {
	b, root, log := fake(t)
	d, err := b.Fetch(context.Background(), root, "gt-1")
	if err != nil {
		t.Fatal(err)
	}
	argv, _ := os.ReadFile(log)
	if !strings.Contains(string(argv), "show gt-1 --json --include-comments") {
		t.Fatalf("argv %q", argv)
	}
	if d.Kind != model.KindBead || d.Rig != "gastown" || d.SourceID != "gt-1" || d.Title != "Dolt hang on push" {
		t.Fatalf("%+v", d)
	}
	if d.Metadata.Status != "closed" || d.Metadata.Type != "bug" || *d.Metadata.Priority != 1 || d.Metadata.Labels[0] != "dolt" || d.Metadata.Deps[0] != "gt-0" {
		t.Fatalf("metadata %+v", d.Metadata)
	}
	for _, want := range []string{"Dolt hang on push", "[closed bug P1]", "Root cause", "push completes", "## Fix", "commit: abc123", "depends on: gt-0"} {
		if !strings.Contains(d.Body, want) {
			t.Fatalf("body lacks %q:\n%s", want, d.Body)
		}
	}
	fields := []string{}
	for _, u := range d.Units {
		fields = append(fields, u.Provenance.Field)
	}
	want := []string{"description", "acceptance", "notes:Log", "notes:Fix", "comment:1"}
	if strings.Join(fields, ",") != strings.Join(want, ",") {
		t.Fatalf("fields %v", fields)
	}
	if d.ContentHash == "" || d.Provenance.ID != "gt-1" || d.SourceUpdatedAt == nil {
		t.Fatalf("%+v", d)
	}
}

func TestRenderHashStableAcrossCalls(t *testing.T) {
	iss := Issue{ID: "x", Title: "t", Description: "d"}
	if Render(iss).ContentHash != Render(iss).ContentHash {
		t.Fatal("hash must be deterministic")
	}
}
```

- [ ] **Step 2: Run to verify failure**

Run: `go test ./internal/source/beads/ -v`
Expected: FAIL — undefined

- [ ] **Step 3: Implement**

`internal/source/source.go`:
```go
// Package source defines what every ingestion source provides: a cheap
// listing for cursor diffs and a fetch for changed items.
package source

import (
	"context"
	"time"

	"github.com/sloanahrens/history-man/internal/config"
	"github.com/sloanahrens/history-man/internal/model"
)

type Listing struct {
	ID        string
	UpdatedAt time.Time
}

type Source interface {
	Name() string
	List(ctx context.Context, root config.Root) ([]Listing, error)
	Fetch(ctx context.Context, root config.Root, id string) (model.Document, error)
}
```

`internal/source/beads/beads.go`:
```go
// Package beads ingests work beads through the bd CLI only — never Dolt —
// so it survives schema migrations.
package beads

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"time"

	"github.com/sloanahrens/history-man/internal/config"
	"github.com/sloanahrens/history-man/internal/model"
	"github.com/sloanahrens/history-man/internal/source"
)

type Beads struct{ BD string }

func (b Beads) Name() string { return "beads" }

func (b Beads) bin() string {
	if b.BD == "" {
		return "bd"
	}
	return b.BD
}

func (b Beads) run(ctx context.Context, root config.Root, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, b.bin(), append([]string{"-C", root.Path}, args...)...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("bd %v in %s: %w: %s", args, root.Path, err, errb.String())
	}
	return out.Bytes(), nil
}

func (b Beads) List(ctx context.Context, root config.Root) ([]source.Listing, error) {
	raw, err := b.run(ctx, root, "list", "--json", "--limit", "0", "--status", "open,in_progress,blocked,deferred,closed")
	if err != nil {
		return nil, err
	}
	var rows []struct {
		ID        string    `json:"id"`
		UpdatedAt time.Time `json:"updated_at"`
	}
	if err := json.Unmarshal(raw, &rows); err != nil {
		return nil, fmt.Errorf("bd list json: %w", err)
	}
	out := make([]source.Listing, len(rows))
	for i, r := range rows {
		out[i] = source.Listing{ID: r.ID, UpdatedAt: r.UpdatedAt}
	}
	return out, nil
}

func (b Beads) Fetch(ctx context.Context, root config.Root, id string) (model.Document, error) {
	raw, err := b.run(ctx, root, "show", id, "--json", "--include-comments")
	if err != nil {
		return model.Document{}, err
	}
	var arr []Issue
	if err := json.Unmarshal(raw, &arr); err != nil || len(arr) == 0 {
		return model.Document{}, fmt.Errorf("bd show %s: bad json (%v)", id, err)
	}
	d := Render(arr[0])
	d.Rig = root.Name
	d.Provenance.Rig = root.Name
	return d, nil
}
```

`internal/source/beads/render.go`:
```go
package beads

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	"github.com/sloanahrens/history-man/internal/model"
)

type Comment struct {
	Author    string `json:"author"`
	CreatedAt string `json:"created_at"`
	Text      string `json:"text"`
}

type Dep struct {
	IssueID     string `json:"issue_id"`
	DependsOnID string `json:"depends_on_id"`
	Type        string `json:"type"`
}

type Issue struct {
	ID                 string    `json:"id"`
	Title              string    `json:"title"`
	Status             string    `json:"status"`
	IssueType          string    `json:"issue_type"`
	Priority           int       `json:"priority"`
	Labels             []string  `json:"labels"`
	Description        string    `json:"description"`
	AcceptanceCriteria string    `json:"acceptance_criteria"`
	Notes              string    `json:"notes"`
	CreatedAt          string    `json:"created_at"`
	UpdatedAt          string    `json:"updated_at"`
	Comments           []Comment `json:"comments"`
	Dependencies       []Dep     `json:"dependencies"`
}

// Render produces the parent body and the units the chunker splits. Body
// order: header, description, acceptance, notes, comments, deps.
func Render(iss Issue) model.Document {
	var b strings.Builder
	var units []model.Unit
	fmt.Fprintf(&b, "# %s (%s) [%s %s P%d]", iss.Title, iss.ID, iss.Status, iss.IssueType, iss.Priority)
	if len(iss.Labels) > 0 {
		fmt.Fprintf(&b, " labels: %s", strings.Join(iss.Labels, ", "))
	}
	b.WriteString("\n\n")
	add := func(field, heading, text string) {
		if strings.TrimSpace(text) == "" {
			return
		}
		fmt.Fprintf(&b, "## %s\n\n%s\n\n", heading, strings.TrimSpace(text))
		units = append(units, model.Unit{Text: iss.Title + "\n" + text, Provenance: model.Provenance{Field: field}})
	}
	add("description", "Description", iss.Description)
	add("acceptance", "Acceptance", iss.AcceptanceCriteria)
	for _, sec := range noteSections(iss.Notes) {
		add("notes:"+sec.name, "Notes: "+sec.name, sec.text)
	}
	for i, c := range iss.Comments {
		add(fmt.Sprintf("comment:%d", i+1), fmt.Sprintf("Comment %d (%s, %s)", i+1, c.Author, c.CreatedAt), c.Text)
	}
	var deps []string
	for _, d := range iss.Dependencies {
		if d.IssueID == iss.ID {
			deps = append(deps, d.DependsOnID)
		}
	}
	if len(deps) > 0 {
		fmt.Fprintf(&b, "depends on: %s\n", strings.Join(deps, ", "))
	}
	body := b.String()
	sum := sha256.Sum256([]byte(body))
	var upd *time.Time
	if t, err := time.Parse(time.RFC3339, iss.UpdatedAt); err == nil {
		upd = &t
	}
	p := iss.Priority
	return model.Document{
		Kind: model.KindBead, SourceID: iss.ID, Title: iss.Title, Body: body,
		Metadata:        model.Metadata{Status: iss.Status, Type: iss.IssueType, Priority: &p, Labels: iss.Labels, Deps: deps, UpdatedAt: iss.UpdatedAt},
		Provenance:      model.Provenance{ID: iss.ID, UpdatedAt: iss.UpdatedAt},
		ContentHash:     hex.EncodeToString(sum[:]),
		SourceUpdatedAt: upd,
		Units:           units,
	}
}

type section struct{ name, text string }

// noteSections splits notes on "## " headings; text before the first
// heading (or all of it, when there are none) is the unnamed section.
func noteSections(notes string) []section {
	if strings.TrimSpace(notes) == "" {
		return nil
	}
	var out []section
	cur := section{name: ""}
	for _, line := range strings.Split(notes, "\n") {
		if strings.HasPrefix(line, "## ") {
			if strings.TrimSpace(cur.text) != "" {
				out = append(out, cur)
			}
			cur = section{name: strings.TrimSpace(line[3:])}
			continue
		}
		cur.text += line + "\n"
	}
	if strings.TrimSpace(cur.text) != "" {
		out = append(out, cur)
	}
	return out
}
```

The unit text is prefixed with the title so a child embeds with its subject (a chunk of notes with no context ranks poorly). The `notes:` field for the unnamed section is `notes` (empty name → `"notes:"` trimmed to `notes` — handle: `if sec.name == "" { field = "notes" }`; apply that in `add`'s caller).

- [ ] **Step 4: Test, lint, commit**

Run: `go test ./internal/source/... -v && make lint`
Expected: PASS

```bash
git add internal/source && git commit -m "feat: beads source via bd list/show with rendered parents and field units"
```

---

### Task 7: Docs source

**Files:**
- Create: `internal/source/docs/docs.go`, `internal/source/docs/docs_test.go`

**Interfaces:**
- Consumes: `source.Source`, `source.Listing`, `model.*`, `config.Root`.
- Produces: `docs.Docs{Globs []string}` implementing `source.Source` with `Name()="docs"`; `List` walks `root.Path` for files matching any glob (`docs/**/*.md` means every `.md` under `docs/` recursively; `CONTEXT.md` the root file), returning `Listing{ID: relpath, UpdatedAt: mtime}`; `Fetch` reads the file, sets `Kind=doc`, `Rig=root.Name`, `SourceID=relpath`, `Title` = first `# ` heading or the filename, `Body` = file text, `Metadata{Paths: [relpath], UpdatedAt}`, `Provenance{Repo: root.Name, Path: relpath, Commit: git rev-parse HEAD of root.Path or "" when not a repo}`, units per `## `/`### ` section with `Provenance.Heading`, `ContentHash = sha256(body)`.

- [ ] **Step 1: Failing tests**

```go
package docs

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/sloanahrens/history-man/internal/config"
)

func fixture(t *testing.T) config.Root {
	t.Helper()
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "docs", "specs"), 0o755)
	os.MkdirAll(filepath.Join(dir, "src"), 0o755)
	os.WriteFile(filepath.Join(dir, "docs", "specs", "a.md"), []byte("# Spec A\n\nintro\n\n## Problem\n\nbad\n\n### Detail\n\nmore\n\n## Solution\n\ngood\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "docs", "readme.txt"), []byte("not markdown"), 0o644)
	os.WriteFile(filepath.Join(dir, "CONTEXT.md"), []byte("**Source** — a system\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "src", "x.md"), []byte("# outside globs"), 0o644)
	exec.Command("git", "-C", dir, "init", "-q").Run()
	exec.Command("git", "-C", dir, "-c", "user.email=t@t", "-c", "user.name=t", "add", ".").Run()
	exec.Command("git", "-C", dir, "-c", "user.email=t@t", "-c", "user.name=t", "commit", "-qm", "init").Run()
	return config.Root{Name: "om", Path: dir}
}

func TestListMatchesGlobsOnly(t *testing.T) {
	d := Docs{Globs: []string{"docs/**/*.md", "CONTEXT.md"}}
	ls, err := d.List(context.Background(), fixture(t))
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]bool{}
	for _, l := range ls {
		ids[l.ID] = true
	}
	if len(ls) != 2 || !ids["docs/specs/a.md"] || !ids["CONTEXT.md"] {
		t.Fatalf("%+v", ls)
	}
}

func TestFetchSectionsAndProvenance(t *testing.T) {
	root := fixture(t)
	d := Docs{Globs: []string{"docs/**/*.md"}}
	doc, err := d.Fetch(context.Background(), root, "docs/specs/a.md")
	if err != nil {
		t.Fatal(err)
	}
	if doc.Title != "Spec A" || doc.Rig != "om" || doc.Provenance.Path != "docs/specs/a.md" || len(doc.Provenance.Commit) != 40 {
		t.Fatalf("%+v", doc)
	}
	heads := []string{}
	for _, u := range doc.Units {
		heads = append(heads, u.Provenance.Heading)
	}
	want := []string{"Spec A", "Problem", "Detail", "Solution"}
	for i := range want {
		if i >= len(heads) || heads[i] != want[i] {
			t.Fatalf("headings %v want %v", heads, want)
		}
	}
	if doc.Metadata.Paths[0] != "docs/specs/a.md" {
		t.Fatalf("metadata %+v", doc.Metadata)
	}
}
```

- [ ] **Step 2: Run to verify failure**

Run: `go test ./internal/source/docs/ -v`
Expected: FAIL

- [ ] **Step 3: Implement**

```go
// Package docs ingests markdown from each repo: docs/**, CONTEXT.md, and
// anything else the configured globs name.
package docs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/sloanahrens/history-man/internal/config"
	"github.com/sloanahrens/history-man/internal/model"
	"github.com/sloanahrens/history-man/internal/source"
)

type Docs struct{ Globs []string }

func (Docs) Name() string { return "docs" }

// match implements "dir/**/*.md" (any depth under dir) and plain globs.
func (d Docs) match(rel string) bool {
	for _, g := range d.Globs {
		if i := strings.Index(g, "**/"); i >= 0 {
			prefix, suffix := g[:i], g[i+3:]
			if strings.HasPrefix(rel, prefix) {
				if ok, _ := path.Match(suffix, path.Base(rel)); ok {
					return true
				}
			}
			continue
		}
		if ok, _ := path.Match(g, rel); ok {
			return true
		}
	}
	return false
}

func (d Docs) List(_ context.Context, root config.Root) ([]source.Listing, error) {
	var out []source.Listing
	err := filepath.WalkDir(root.Path, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return nil // unreadable subtree: skip, never abort the rig
		}
		if e.IsDir() {
			if e.Name() == ".git" || e.Name() == "node_modules" || e.Name() == ".worktrees" {
				return filepath.SkipDir
			}
			return nil
		}
		rel, _ := filepath.Rel(root.Path, p)
		rel = filepath.ToSlash(rel)
		if !d.match(rel) {
			return nil
		}
		info, err := e.Info()
		if err != nil {
			return nil
		}
		out = append(out, source.Listing{ID: rel, UpdatedAt: info.ModTime().UTC()})
		return nil
	})
	return out, err
}

func headCommit(dir string) string {
	out, err := exec.Command("git", "-C", dir, "rev-parse", "HEAD").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func (d Docs) Fetch(_ context.Context, root config.Root, rel string) (model.Document, error) {
	full := filepath.Join(root.Path, filepath.FromSlash(rel))
	st, err := os.Stat(full)
	if err != nil {
		return model.Document{}, err
	}
	b, err := os.ReadFile(full)
	if err != nil {
		return model.Document{}, err
	}
	body := string(b)
	mtime := st.ModTime().UTC()
	title := path.Base(rel)
	var units []model.Unit
	cur := model.Unit{Provenance: model.Provenance{}}
	flush := func() {
		if strings.TrimSpace(cur.Text) != "" {
			units = append(units, cur)
		}
	}
	for _, line := range strings.Split(body, "\n") {
		switch {
		case strings.HasPrefix(line, "# ") && title == path.Base(rel):
			title = strings.TrimSpace(line[2:])
			flush()
			cur = model.Unit{Provenance: model.Provenance{Heading: title}}
		case strings.HasPrefix(line, "## ") || strings.HasPrefix(line, "### "):
			flush()
			h := strings.TrimSpace(strings.TrimLeft(line, "#"))
			cur = model.Unit{Text: title + " / " + h + "\n", Provenance: model.Provenance{Heading: h}}
		default:
			cur.Text += line + "\n"
		}
	}
	flush()
	if len(units) == 0 {
		units = []model.Unit{{Text: body, Provenance: model.Provenance{Heading: title}}}
	}
	sum := sha256.Sum256(b)
	return model.Document{
		Kind: model.KindDoc, Rig: root.Name, SourceID: rel, Title: title, Body: body,
		Metadata:        model.Metadata{Paths: []string{rel}, UpdatedAt: mtime.Format(time.RFC3339)},
		Provenance:      model.Provenance{Repo: root.Name, Path: rel, Commit: headCommit(root.Path)},
		ContentHash:     hex.EncodeToString(sum[:]),
		SourceUpdatedAt: &mtime,
		Units:           units,
	}, nil
}
```

- [ ] **Step 4: Test, lint, commit**

Run: `go test ./internal/source/docs/ -v && make lint`
Expected: PASS

```bash
git add internal/source/docs && git commit -m "feat: docs source with glob walk, heading units, HEAD provenance"
```

---

### Task 8: Sync pipeline and `hm sync`

**Files:**
- Create: `internal/store/documents.go`, `internal/store/chunks.go`, `internal/store/cursors.go`, `internal/store/documents_test.go`, `internal/sync/sync.go`, `internal/sync/sync_test.go`, `internal/cli/deps.go`, `internal/cli/cmd_sync.go`, `internal/cli/cli_sync_test.go`

**Interfaces:**
- Consumes: `store.Store`, `testdb.New`, `chunk.Split`, `provider.Embedder`, `source.Source`, `beads.Beads`, `docs.Docs`, `config.Config/Root`, `cli.Register`.
- Produces:
  ```go
  // store
  func (s *Store) UpsertDocument(ctx, d model.Document, chunks []model.Chunk) (docID int64, changed bool, err error)  // no-op when content_hash matches and deleted_at is null; on change replaces chunks (cascade deletes embeddings)
  func (s *Store) Tombstone(ctx, kind model.Kind, rig, sourceID string) error
  func (s *Store) SourceIDs(ctx, kind model.Kind, rig string) (map[string]string /*id→hash*/, error)  // live docs only
  func (s *Store) ChunksMissingEmbedding(ctx, model string, limit int) ([]ChunkRow, error)  // ChunkRow{ID int64; Text string}
  func (s *Store) PutEmbeddings(ctx, model string, dim int, ids []int64, vecs [][]float32) error
  func (s *Store) GetCursor(ctx, source, rig string) (Cursor, error)  // Cursor{IDs map[string]time.Time; RanAt time.Time}; zero when absent
  func (s *Store) PutCursor(ctx, source, rig string, c Cursor) error
  // sync
  type Deps struct { Store *store.Store; Embedder provider.Embedder; Sources []source.Source; Roots []config.Root; Log io.Writer }
  type Options struct { Rig, Source string }   // empty = all
  type Report struct { Rigs []RigReport; Embedded int; EmbedFailed int }
  type RigReport struct { Rig, Source string; Listed, Fetched, Changed, Tombstoned int; Err string }
  func Run(ctx, d Deps, o Options) (Report, error)   // error only when every (source,rig) failed
  // cli
  func loadDeps(ctx) (deps, error)  // config → store, embedder, reranker, sources, roots; ExitError{2} on unreachable db
  ```

- [ ] **Step 1: Failing store tests**

`internal/store/documents_test.go`:
```go
package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/sloanahrens/history-man/internal/model"
	"github.com/sloanahrens/history-man/internal/store"
	"github.com/sloanahrens/history-man/internal/store/testdb"
)

func doc(id, hash string) model.Document {
	return model.Document{Kind: model.KindBead, Rig: "gt", SourceID: id, Title: "t " + id, Body: "body " + id, ContentHash: hash,
		Metadata: model.Metadata{Status: "open"}, Provenance: model.Provenance{Rig: "gt", ID: id}}
}

func TestUpsertIsIdempotentByHashAndReplacesChunks(t *testing.T) {
	s := testdb.New(t)
	ctx := context.Background()
	id, changed, err := s.UpsertDocument(ctx, doc("gt-1", "h1"), []model.Chunk{{Ordinal: 0, Text: "a"}, {Ordinal: 1, Text: "b"}})
	if err != nil || !changed || id == 0 {
		t.Fatalf("%d %v %v", id, changed, err)
	}
	if _, changed, _ = s.UpsertDocument(ctx, doc("gt-1", "h1"), nil); changed {
		t.Fatal("same hash must not change")
	}
	if _, changed, _ = s.UpsertDocument(ctx, doc("gt-1", "h2"), []model.Chunk{{Ordinal: 0, Text: "c"}}); !changed {
		t.Fatal("new hash must change")
	}
	var n int
	s.Pool().QueryRow(ctx, `select count(*) from chunks where document_id=$1`, id).Scan(&n)
	if n != 1 {
		t.Fatalf("chunks after replace = %d", n)
	}
}

func TestTombstoneAndSourceIDs(t *testing.T) {
	s := testdb.New(t)
	ctx := context.Background()
	s.UpsertDocument(ctx, doc("gt-1", "h1"), nil)
	s.UpsertDocument(ctx, doc("gt-2", "h2"), nil)
	if err := s.Tombstone(ctx, model.KindBead, "gt", "gt-2"); err != nil {
		t.Fatal(err)
	}
	ids, _ := s.SourceIDs(ctx, model.KindBead, "gt")
	if len(ids) != 1 || ids["gt-1"] != "h1" {
		t.Fatalf("%v", ids)
	}
	// Re-upserting a tombstoned doc revives it.
	if _, changed, _ := s.UpsertDocument(ctx, doc("gt-2", "h2"), nil); !changed {
		t.Fatal("revive must count as change")
	}
}

func TestEmbeddingsAndCursor(t *testing.T) {
	s := testdb.New(t)
	ctx := context.Background()
	s.UpsertDocument(ctx, doc("gt-1", "h1"), []model.Chunk{{Ordinal: 0, Text: "a"}, {Ordinal: 1, Text: "b"}})
	rows, _ := s.ChunksMissingEmbedding(ctx, "m1", 10)
	if len(rows) != 2 {
		t.Fatalf("%v", rows)
	}
	if err := s.PutEmbeddings(ctx, "m1", 2, []int64{rows[0].ID}, [][]float32{{0.6, 0.8}}); err != nil {
		t.Fatal(err)
	}
	rows, _ = s.ChunksMissingEmbedding(ctx, "m1", 10)
	if len(rows) != 1 {
		t.Fatalf("%v", rows)
	}
	c, _ := s.GetCursor(ctx, "beads", "gt")
	if len(c.IDs) != 0 {
		t.Fatal("cursor must start empty")
	}
	now := time.Now().UTC().Truncate(time.Second)
	s.PutCursor(ctx, "beads", "gt", store.Cursor{IDs: map[string]time.Time{"gt-1": now}, RanAt: now})
	c, _ = s.GetCursor(ctx, "beads", "gt")
	if !c.IDs["gt-1"].Equal(now) || !c.RanAt.Equal(now) {
		t.Fatalf("%+v", c)
	}
}
```

- [ ] **Step 2: Run to verify failure**

Run: `go test ./internal/store/ -run 'Upsert|Tombstone|Embeddings' -v`
Expected: FAIL — undefined methods

- [ ] **Step 3: Implement store methods**

`internal/store/documents.go`:
```go
package store

import (
	"context"
	"encoding/json"

	"github.com/sloanahrens/history-man/internal/model"
)

func (s *Store) UpsertDocument(ctx context.Context, d model.Document, chunks []model.Chunk) (int64, bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, false, err
	}
	defer tx.Rollback(ctx)
	var id int64
	var oldHash *string
	var deleted *bool
	err = tx.QueryRow(ctx, `select id, content_hash, deleted_at is not null from documents where kind=$1 and rig=$2 and source_id=$3`,
		d.Kind, d.Rig, d.SourceID).Scan(&id, &oldHash, &deleted)
	if err == nil && *oldHash == d.ContentHash && !*deleted {
		return id, false, nil
	}
	meta, _ := json.Marshal(d.Metadata)
	prov, _ := json.Marshal(d.Provenance)
	err = tx.QueryRow(ctx, `
		insert into documents (kind, rig, source_id, title, body, metadata, provenance, content_hash, source_updated_at, synced_at, deleted_at)
		values ($1,$2,$3,$4,$5,$6,$7,$8,$9,now(),null)
		on conflict (kind, rig, source_id) do update set
		  title=excluded.title, body=excluded.body, metadata=excluded.metadata, provenance=excluded.provenance,
		  content_hash=excluded.content_hash, source_updated_at=excluded.source_updated_at, synced_at=now(), deleted_at=null
		returning id`, d.Kind, d.Rig, d.SourceID, d.Title, d.Body, meta, prov, d.ContentHash, d.SourceUpdatedAt).Scan(&id)
	if err != nil {
		return 0, false, err
	}
	if _, err := tx.Exec(ctx, `delete from chunks where document_id=$1`, id); err != nil {
		return 0, false, err
	}
	for _, c := range chunks {
		cp, _ := json.Marshal(c.Provenance)
		if _, err := tx.Exec(ctx, `insert into chunks (document_id, ordinal, text, provenance) values ($1,$2,$3,$4)`, id, c.Ordinal, c.Text, cp); err != nil {
			return 0, false, err
		}
	}
	return id, true, tx.Commit(ctx)
}

func (s *Store) Tombstone(ctx context.Context, kind model.Kind, rig, sourceID string) error {
	_, err := s.pool.Exec(ctx, `update documents set deleted_at=now() where kind=$1 and rig=$2 and source_id=$3 and deleted_at is null`, kind, rig, sourceID)
	return err
}

func (s *Store) SourceIDs(ctx context.Context, kind model.Kind, rig string) (map[string]string, error) {
	rows, err := s.pool.Query(ctx, `select source_id, content_hash from documents where kind=$1 and rig=$2 and deleted_at is null`, kind, rig)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var id, h string
		if err := rows.Scan(&id, &h); err != nil {
			return nil, err
		}
		out[id] = h
	}
	return out, rows.Err()
}
```

`internal/store/chunks.go`:
```go
package store

import (
	"context"
	"fmt"

	"github.com/pgvector/pgvector-go"
)

type ChunkRow struct {
	ID   int64
	Text string
}

func (s *Store) ChunksMissingEmbedding(ctx context.Context, model string, limit int) ([]ChunkRow, error) {
	rows, err := s.pool.Query(ctx, `
		select c.id, c.text from chunks c
		join documents d on d.id = c.document_id and d.deleted_at is null
		where not exists (select 1 from chunk_embeddings e where e.chunk_id = c.id and e.model = $1)
		order by c.id limit $2`, model, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ChunkRow
	for rows.Next() {
		var r ChunkRow
		if err := rows.Scan(&r.ID, &r.Text); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) PutEmbeddings(ctx context.Context, model string, dim int, ids []int64, vecs [][]float32) error {
	if len(ids) != len(vecs) {
		return fmt.Errorf("ids/vecs length mismatch")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	for i, id := range ids {
		if _, err := tx.Exec(ctx, `insert into chunk_embeddings (chunk_id, model, dim, embedding) values ($1,$2,$3,$4)
			on conflict (chunk_id, model) do update set embedding=excluded.embedding, dim=excluded.dim`,
			id, model, dim, pgvector.NewVector(vecs[i])); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}
```

`internal/store/cursors.go`:
```go
package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

type Cursor struct {
	IDs   map[string]time.Time `json:"ids"`
	RanAt time.Time            `json:"ran_at"`
}

func (s *Store) GetCursor(ctx context.Context, source, rig string) (Cursor, error) {
	var raw []byte
	var ranAt time.Time
	err := s.pool.QueryRow(ctx, `select cursor, ran_at from sync_cursors where source=$1 and rig=$2`, source, rig).Scan(&raw, &ranAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Cursor{IDs: map[string]time.Time{}}, nil
	}
	if err != nil {
		return Cursor{}, err
	}
	var c Cursor
	if err := json.Unmarshal(raw, &c); err != nil {
		return Cursor{}, err
	}
	if c.IDs == nil {
		c.IDs = map[string]time.Time{}
	}
	c.RanAt = ranAt
	return c, nil
}

func (s *Store) PutCursor(ctx context.Context, source, rig string, c Cursor) error {
	raw, _ := json.Marshal(c)
	_, err := s.pool.Exec(ctx, `insert into sync_cursors (source, rig, cursor, ran_at) values ($1,$2,$3,$4)
		on conflict (source, rig) do update set cursor=excluded.cursor, ran_at=excluded.ran_at`, source, rig, raw, c.RanAt)
	return err
}
```

Run: `go test ./internal/store/ -v` — Expected: PASS.

- [ ] **Step 4: Failing sync test (CLI boundary, fake bd + fixture docs)**

`internal/sync/sync_test.go`:
```go
package sync_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/sloanahrens/history-man/internal/config"
	"github.com/sloanahrens/history-man/internal/model"
	"github.com/sloanahrens/history-man/internal/provider/stub"
	"github.com/sloanahrens/history-man/internal/source"
	"github.com/sloanahrens/history-man/internal/source/beads"
	"github.com/sloanahrens/history-man/internal/source/docs"
	"github.com/sloanahrens/history-man/internal/store/testdb"
	hmsync "github.com/sloanahrens/history-man/internal/sync"
)

func fakeBD(t *testing.T, dir string) beads.Beads {
	t.Helper()
	wd, _ := os.Getwd()
	t.Setenv("FAKEBD_DIR", dir)
	return beads.Beads{BD: filepath.Join(wd, "..", "source", "beads", "testdata", "fakebd")}
}

func write(t *testing.T, dir, name, content string) {
	t.Helper()
	os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755)
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

const showA = `[{"id":"gt-1","title":"Dolt hang","status":"open","issue_type":"bug","priority":1,"description":"push hung","updated_at":"2026-09-10T10:00:00Z"}]`

func TestSyncIngestsThenSkipsThenTombstones(t *testing.T) {
	s := testdb.New(t)
	bdDir := t.TempDir()
	write(t, bdDir, "list.json", `[{"id":"gt-1","updated_at":"2026-09-10T10:00:00Z"}]`)
	write(t, bdDir, "show_gt-1.json", showA)
	repo := t.TempDir()
	write(t, repo, "docs/a.md", "# A\n\n## S\n\ntext\n")
	deps := hmsync.Deps{Store: s, Embedder: stub.Embedder{Dimension: 8, ModelName: "stub"},
		Sources: []source.Source{fakeBD(t, bdDir), docs.Docs{Globs: []string{"docs/**/*.md"}}},
		Roots:   []config.Root{{Name: "gt", Path: repo}}, Log: &bytes.Buffer{}}
	ctx := context.Background()

	r, err := hmsync.Run(ctx, deps, hmsync.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if r.Rigs[0].Changed != 1 || r.Rigs[1].Changed != 1 || r.Embedded < 2 || r.EmbedFailed != 0 {
		t.Fatalf("%+v", r)
	}

	r, _ = hmsync.Run(ctx, deps, hmsync.Options{})
	if r.Rigs[0].Fetched != 0 || r.Rigs[0].Changed != 0 || r.Embedded != 0 {
		t.Fatalf("second run must be a no-op: %+v", r)
	}

	// bead disappears, doc changes
	write(t, bdDir, "list.json", `[]`)
	write(t, repo, "docs/a.md", "# A\n\n## S\n\nchanged\n")
	r, _ = hmsync.Run(ctx, deps, hmsync.Options{})
	if r.Rigs[0].Tombstoned != 1 || r.Rigs[1].Changed != 1 {
		t.Fatalf("%+v", r)
	}
	ids, _ := s.SourceIDs(ctx, model.KindBead, "gt")
	if len(ids) != 0 {
		t.Fatal("tombstoned bead must not be live")
	}
}

func TestSyncOneRigFailureDoesNotAbortOthers(t *testing.T) {
	s := testdb.New(t)
	bdDir := t.TempDir()
	write(t, bdDir, "list.json", `not json`)
	repo := t.TempDir()
	write(t, repo, "docs/a.md", "# A\n\ntext\n")
	deps := hmsync.Deps{Store: s, Embedder: stub.Embedder{Dimension: 8, ModelName: "stub"},
		Sources: []source.Source{fakeBD(t, bdDir), docs.Docs{Globs: []string{"docs/**/*.md"}}},
		Roots:   []config.Root{{Name: "gt", Path: repo}}, Log: &bytes.Buffer{}}
	r, err := hmsync.Run(context.Background(), deps, hmsync.Options{})
	if err != nil {
		t.Fatalf("partial failure must not be an error: %v", err)
	}
	if r.Rigs[0].Err == "" || r.Rigs[1].Changed != 1 {
		t.Fatalf("%+v", r)
	}
}
```

- [ ] **Step 5: Implement sync**

```go
// Package sync runs incremental ingestion: list → diff against cursor →
// fetch changed → chunk → upsert → tombstone missing → embed pending.
package sync

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/sloanahrens/history-man/internal/chunk"
	"github.com/sloanahrens/history-man/internal/config"
	"github.com/sloanahrens/history-man/internal/model"
	"github.com/sloanahrens/history-man/internal/provider"
	"github.com/sloanahrens/history-man/internal/source"
	"github.com/sloanahrens/history-man/internal/store"
)

type Deps struct {
	Store    *store.Store
	Embedder provider.Embedder
	Sources  []source.Source
	Roots    []config.Root
	Log      io.Writer
}

type Options struct{ Rig, Source string }

type RigReport struct {
	Rig, Source                            string
	Listed, Fetched, Changed, Tombstoned   int
	Err                                    string
}

type Report struct {
	Rigs        []RigReport
	Embedded    int
	EmbedFailed int
}

const embedBatch = 32

func kindOf(src string) model.Kind {
	if src == "docs" {
		return model.KindDoc
	}
	return model.KindBead
}

func Run(ctx context.Context, d Deps, o Options) (Report, error) {
	var rep Report
	failures := 0
	for _, src := range d.Sources {
		if o.Source != "" && src.Name() != o.Source {
			continue
		}
		for _, root := range d.Roots {
			if o.Rig != "" && root.Name != o.Rig {
				continue
			}
			rr := syncOne(ctx, d, src, root)
			if rr.Err != "" {
				failures++
				fmt.Fprintf(d.Log, "sync %s/%s: %s\n", src.Name(), root.Name, rr.Err)
			}
			rep.Rigs = append(rep.Rigs, rr)
		}
	}
	if len(rep.Rigs) > 0 && failures == len(rep.Rigs) {
		return rep, fmt.Errorf("every source/rig failed; first: %s", rep.Rigs[0].Err)
	}
	emb, failed := embedPending(ctx, d)
	rep.Embedded, rep.EmbedFailed = emb, failed
	return rep, nil
}

func syncOne(ctx context.Context, d Deps, src source.Source, root config.Root) RigReport {
	rr := RigReport{Rig: root.Name, Source: src.Name()}
	kind := kindOf(src.Name())
	listing, err := src.List(ctx, root)
	if err != nil {
		rr.Err = err.Error()
		return rr
	}
	rr.Listed = len(listing)
	cur, err := d.Store.GetCursor(ctx, src.Name(), root.Name)
	if err != nil {
		rr.Err = err.Error()
		return rr
	}
	seen := map[string]time.Time{}
	for _, l := range listing {
		seen[l.ID] = l.UpdatedAt
		if prev, ok := cur.IDs[l.ID]; ok && !l.UpdatedAt.After(prev) {
			continue
		}
		doc, err := src.Fetch(ctx, root, l.ID)
		if err != nil {
			fmt.Fprintf(d.Log, "fetch %s/%s/%s: %v\n", src.Name(), root.Name, l.ID, err)
			delete(seen, l.ID) // retry next run
			continue
		}
		rr.Fetched++
		_, changed, err := d.Store.UpsertDocument(ctx, doc, chunk.Split(doc.Units))
		if err != nil {
			rr.Err = err.Error()
			return rr
		}
		if changed {
			rr.Changed++
		}
	}
	live, err := d.Store.SourceIDs(ctx, kind, root.Name)
	if err != nil {
		rr.Err = err.Error()
		return rr
	}
	for id := range live {
		if _, ok := seen[id]; !ok {
			if err := d.Store.Tombstone(ctx, kind, root.Name, id); err == nil {
				rr.Tombstoned++
			}
		}
	}
	if err := d.Store.PutCursor(ctx, src.Name(), root.Name, store.Cursor{IDs: seen, RanAt: time.Now().UTC()}); err != nil {
		rr.Err = err.Error()
	}
	return rr
}

func embedPending(ctx context.Context, d Deps) (int, int) {
	done, failed := 0, 0
	for {
		rows, err := d.Store.ChunksMissingEmbedding(ctx, d.Embedder.Model(), embedBatch)
		if err != nil || len(rows) == 0 {
			return done, failed
		}
		texts := make([]string, len(rows))
		ids := make([]int64, len(rows))
		for i, r := range rows {
			texts[i], ids[i] = r.Text, r.ID
		}
		vecs, err := d.Embedder.Embed(ctx, texts)
		if err != nil {
			fmt.Fprintf(d.Log, "embed batch of %d: %v\n", len(rows), err)
			return done, failed + len(rows)
		}
		if err := d.Store.PutEmbeddings(ctx, d.Embedder.Model(), d.Embedder.Dim(), ids, vecs); err != nil {
			fmt.Fprintf(d.Log, "store embeddings: %v\n", err)
			return done, failed + len(rows)
		}
		done += len(rows)
	}
}
```

Note the embed-failure rule from the spec: a failed batch stops embedding for this run (the chunks stay pending and count as stale in `status`); the sync itself succeeds.

- [ ] **Step 6: CLI wiring**

`internal/cli/deps.go`:
```go
package cli

import (
	"context"
	"fmt"
	"os"

	"github.com/sloanahrens/history-man/internal/config"
	"github.com/sloanahrens/history-man/internal/provider"
	"github.com/sloanahrens/history-man/internal/source"
	"github.com/sloanahrens/history-man/internal/source/beads"
	"github.com/sloanahrens/history-man/internal/source/docs"
	"github.com/sloanahrens/history-man/internal/store"
)

type deps struct {
	cfg      config.Config
	store    *store.Store
	embedder provider.Embedder
	reranker provider.Reranker
	sources  []source.Source
	roots    []config.Root
}

func loadDeps(ctx context.Context) (*deps, error) {
	cfg, err := config.Load("")
	if err != nil {
		return nil, ExitError{2, err}
	}
	s, err := store.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return nil, ExitError{2, fmt.Errorf("postgres unreachable at %s (run `hm up`): %w", cfg.DatabaseURL, err)}
	}
	e, err := provider.NewEmbedder(cfg.Embed)
	if err != nil {
		return nil, ExitError{2, err}
	}
	r, err := provider.NewReranker(cfg.Rerank)
	if err != nil {
		return nil, ExitError{2, err}
	}
	roots, err := cfg.Roots()
	if err != nil {
		return nil, ExitError{2, err}
	}
	bd := os.Getenv("HM_BD")
	return &deps{cfg: cfg, store: s, embedder: e, reranker: r, roots: roots,
		sources: []source.Source{beads.Beads{BD: bd}, docs.Docs{Globs: cfg.DocGlobs}}}, nil
}
```

`internal/cli/cmd_sync.go`:
```go
package cli

import (
	"context"
	"flag"
	"fmt"
	"os"

	hmsync "github.com/sloanahrens/history-man/internal/sync"
)

func init() { Register("sync", cmdSync) }

func cmdSync(ctx context.Context, args []string, out *Output) error {
	fs := flag.NewFlagSet("sync", flag.ContinueOnError)
	rig := fs.String("rig", "", "only this rig")
	src := fs.String("source", "", "only this source (beads|docs)")
	if err := fs.Parse(args); err != nil {
		return ExitError{2, err}
	}
	d, err := loadDeps(ctx)
	if err != nil {
		return err
	}
	defer d.store.Close()
	rep, err := hmsync.Run(ctx, hmsync.Deps{Store: d.store, Embedder: d.embedder, Sources: d.sources, Roots: d.roots, Log: os.Stderr},
		hmsync.Options{Rig: *rig, Source: *src})
	if err != nil {
		return ExitError{2, err}
	}
	if out.JSON {
		return out.Print(rep)
	}
	for _, r := range rep.Rigs {
		status := "ok"
		if r.Err != "" {
			status = "ERR " + r.Err
		}
		fmt.Fprintf(out.W, "%-6s %-10s listed=%d fetched=%d changed=%d tombstoned=%d %s\n", r.Source, r.Rig, r.Listed, r.Fetched, r.Changed, r.Tombstoned, status)
	}
	fmt.Fprintf(out.W, "embedded=%d failed=%d\n", rep.Embedded, rep.EmbedFailed)
	return nil
}
```

`internal/cli/cli_sync_test.go` — the CLI-boundary test the spec calls for. It writes a config file pointing at the testcontainers DSN and `stub` providers, sets `HM_CONFIG`, `HM_BD` (fake bd) and `FAKEBD_DIR`, then calls `Run([]string{"sync","--json"}, …)` and asserts exit 0 and `"Changed": 1` in the JSON. Add `testdb.DSN(t) string` to the harness (returns the connection string alongside `New`) so the CLI can open its own pool; expose it by having `New` store the DSN in a package variable read by `DSN`.

- [ ] **Step 7: Test, lint, commit**

Run: `go test ./... && make lint`
Expected: PASS

```bash
git add -A && git commit -m "feat: incremental sync with cursors, tombstones, embedding, and hm sync"
```

---

### Task 9: Reindex and per-model HNSW index

**Files:**
- Create: `internal/store/index.go`, `internal/store/index_test.go`, `internal/cli/cmd_reindex.go`

**Interfaces:**
- Consumes: `store.Store`, `sync.embedPending` (export it as `sync.EmbedPending(ctx, d Deps) (done, failed int)`).
- Produces: `(*Store).EnsureIndex(ctx, model string, dim int) (created bool, err)` (index name `chunk_embeddings_hnsw_<sanitised model>`; `create index if not exists … using hnsw ((embedding::vector(<dim>)) vector_cosine_ops) where model = '<model>'`), `(*Store).HasIndex(ctx, model) (bool, error)`, `(*Store).EmbeddingCounts(ctx) (map[string]int, error)` (rows per model), `(*Store).ChunkCount(ctx) (int, error)`.

- [ ] **Step 1: Failing test**

```go
func TestEnsureIndexIsIdempotentAndVisible(t *testing.T) {
	s := testdb.New(t)
	ctx := context.Background()
	created, err := s.EnsureIndex(ctx, "stub", 8)
	if err != nil || !created {
		t.Fatalf("%v %v", created, err)
	}
	if created, _ = s.EnsureIndex(ctx, "stub", 8); created {
		t.Fatal("second call must be a no-op")
	}
	if ok, _ := s.HasIndex(ctx, "stub"); !ok {
		t.Fatal("index must be visible")
	}
	if ok, _ := s.HasIndex(ctx, "other:1b"); ok {
		t.Fatal("other model must not have an index")
	}
}
```

- [ ] **Step 2: Run to verify failure** — `go test ./internal/store/ -run Index -v` → FAIL.

- [ ] **Step 3: Implement**

```go
package store

import (
	"context"
	"fmt"
	"regexp"
)

var unsafe = regexp.MustCompile(`[^a-z0-9_]`)

func indexName(model string) string {
	return "chunk_embeddings_hnsw_" + unsafe.ReplaceAllString(model, "_")
}

func (s *Store) HasIndex(ctx context.Context, model string) (bool, error) {
	var n int
	err := s.pool.QueryRow(ctx, `select count(*) from pg_indexes where indexname=$1`, indexName(model)).Scan(&n)
	return n > 0, err
}

func (s *Store) EnsureIndex(ctx context.Context, model string, dim int) (bool, error) {
	if ok, err := s.HasIndex(ctx, model); err != nil || ok {
		return false, err
	}
	// Model name is validated into the index name; the predicate uses a
	// literal because CREATE INDEX cannot take parameters.
	q := fmt.Sprintf(`create index if not exists %s on chunk_embeddings using hnsw ((embedding::vector(%d)) vector_cosine_ops) where model = %s`,
		indexName(model), dim, quoteLiteral(model))
	_, err := s.pool.Exec(ctx, q)
	return err == nil, err
}

func quoteLiteral(s string) string {
	out := []byte{'\''}
	for i := 0; i < len(s); i++ {
		if s[i] == '\'' {
			out = append(out, '\'')
		}
		out = append(out, s[i])
	}
	return string(append(out, '\''))
}

func (s *Store) EmbeddingCounts(ctx context.Context) (map[string]int, error) {
	rows, err := s.pool.Query(ctx, `select model, count(*) from chunk_embeddings group by model`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var m string
		var n int
		if err := rows.Scan(&m, &n); err != nil {
			return nil, err
		}
		out[m] = n
	}
	return out, rows.Err()
}

func (s *Store) ChunkCount(ctx context.Context) (int, error) {
	var n int
	err := s.pool.QueryRow(ctx, `select count(*) from chunks c join documents d on d.id=c.document_id where d.deleted_at is null`).Scan(&n)
	return n, err
}
```

`internal/cli/cmd_reindex.go`: registers `reindex`; loads deps; `EnsureIndex(model, dim)`; then `sync.EmbedPending`; prints `{index_created, embedded, failed}`; exit 2 on error.

- [ ] **Step 4: Test, lint, commit**

Run: `go test ./... && make lint` → PASS.

```bash
git add -A && git commit -m "feat: per-model partial HNSW index and hm reindex"
```

---

### Task 10: Query path — filters, hybrid search, RRF, rerank, `hm query`

**Files:**
- Create: `internal/store/search.go`, `internal/store/search_test.go`, `internal/rank/rrf.go`, `internal/rank/rrf_test.go`, `internal/query/query.go`, `internal/query/query_test.go`, `internal/cli/cmd_query.go`, `internal/cli/cli_query_test.go`

**Interfaces:**
- Consumes: `store.Store`, `provider.Embedder/Reranker`, `chunk.Window`, `model.Filter/Hit`.
- Produces:
  ```go
  // store
  type Scored struct { ChunkID, DocID int64; Score float64 }
  func (s *Store) VectorTopK(ctx, model string, vec []float32, f model.Filter, k int) ([]Scored, error)
  func (s *Store) TextTopK(ctx, text string, f model.Filter, k int) ([]Scored, error)
  func (s *Store) LoadHits(ctx, chunkIDs []int64) (map[int64]model.Hit, error)  // fills Kind/Rig/ID/Title/Body/Provenance/ChildProvenance; body uncapped
  func (s *Store) NeighborIDs(ctx, rig, beadID string) ([]string, error)  // 1-hop: ids in the bead's metadata.deps ∪ beads whose metadata.deps contain it
  // rank
  func Fuse(k int, lists ...[]store.Scored) []store.Scored  // RRF by ChunkID, then best-per-DocID, sorted desc
  // query
  type Deps struct { Store *store.Store; Embedder provider.Embedder; Reranker provider.Reranker; MinScore float64 }
  const Candidates = 30; const RRFK = 60
  // Vector top-K has no distance cut; MinScore (config min_score, default 0.05) applied AFTER rerank is what makes
  // an unrelated query return [] — with the stub reranker, zero lexical overlap scores 0.0 and is dropped.
  func Query(ctx, d Deps, text string, f model.Filter, limit int) ([]model.Hit, error)
  ```
  Dependency neighbours come from `documents.metadata->'deps'`, which Task 6's `Render` fills.

- [ ] **Step 1: Failing RRF test**

```go
package rank

import (
	"testing"

	"github.com/sloanahrens/history-man/internal/store"
)

func TestFuseRewardsAgreementAndDedupesByDoc(t *testing.T) {
	a := []store.Scored{{ChunkID: 1, DocID: 10}, {ChunkID: 2, DocID: 20}, {ChunkID: 3, DocID: 30}}
	b := []store.Scored{{ChunkID: 2, DocID: 20}, {ChunkID: 4, DocID: 10}}
	got := Fuse(60, a, b)
	if got[0].ChunkID != 2 {
		t.Fatalf("chunk in both lists must rank first: %+v", got)
	}
	docs := map[int64]int{}
	for _, g := range got {
		docs[g.DocID]++
	}
	if docs[10] != 1 {
		t.Fatalf("doc 10 must appear once: %+v", got)
	}
	if len(got) != 3 {
		t.Fatalf("%+v", got)
	}
}
```

- [ ] **Step 2: Implement RRF**

```go
// Package rank fuses ranked lists with reciprocal rank fusion.
package rank

import (
	"sort"

	"github.com/sloanahrens/history-man/internal/store"
)

func Fuse(k int, lists ...[]store.Scored) []store.Scored {
	score := map[int64]float64{}
	doc := map[int64]int64{}
	for _, l := range lists {
		for i, s := range l {
			score[s.ChunkID] += 1.0 / float64(k+i+1)
			doc[s.ChunkID] = s.DocID
		}
	}
	best := map[int64]store.Scored{}
	for cid, sc := range score {
		d := doc[cid]
		if cur, ok := best[d]; !ok || sc > cur.Score {
			best[d] = store.Scored{ChunkID: cid, DocID: d, Score: sc}
		}
	}
	out := make([]store.Scored, 0, len(best))
	for _, s := range best {
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Score == out[j].Score {
			return out[i].ChunkID < out[j].ChunkID
		}
		return out[i].Score > out[j].Score
	})
	return out
}
```

Run: `go test ./internal/rank/ -v` → PASS.

- [ ] **Step 3: Failing search tests (store)**

```go
func seed(t *testing.T, s *store.Store) {
	t.Helper()
	ctx := context.Background()
	docs := []struct{ id, status, label, text string }{
		{"gt-1", "closed", "dolt", "dolt server hang on push lock file"},
		{"gt-2", "open", "witness", "witness patrol idle loop"},
		{"gt-3", "open", "dolt", "dolt cleanup orphan databases"},
	}
	e := stub.Embedder{Dimension: 16, ModelName: "stub"}
	for _, d := range docs {
		doc := model.Document{Kind: model.KindBead, Rig: "gt", SourceID: d.id, Title: d.text, Body: d.text, ContentHash: d.id,
			Metadata: model.Metadata{Status: d.status, Labels: []string{d.label}, UpdatedAt: "2026-09-10T00:00:00Z"}, Provenance: model.Provenance{Rig: "gt", ID: d.id}}
		id, _, _ := s.UpsertDocument(ctx, doc, []model.Chunk{{Ordinal: 0, Text: d.text, Provenance: model.Provenance{Field: "description"}}})
		rows, _ := s.ChunksMissingEmbedding(ctx, "stub", 10)
		for _, r := range rows {
			if r.ID > 0 {
				v, _ := e.Embed(ctx, []string{r.Text})
				s.PutEmbeddings(ctx, "stub", 16, []int64{r.ID}, v)
			}
		}
		_ = id
	}
}

func TestTextAndVectorTopKHonourFilters(t *testing.T) {
	s := testdb.New(t)
	seed(t, s)
	ctx := context.Background()
	txt, err := s.TextTopK(ctx, "dolt", model.Filter{}, 10)
	if err != nil || len(txt) != 2 {
		t.Fatalf("%v %v", txt, err)
	}
	txt, _ = s.TextTopK(ctx, "dolt", model.Filter{Statuses: []string{"open"}}, 10)
	if len(txt) != 1 {
		t.Fatalf("status filter: %v", txt)
	}
	e := stub.Embedder{Dimension: 16, ModelName: "stub"}
	q, _ := e.Embed(ctx, []string{"dolt server hang"})
	vec, err := s.VectorTopK(ctx, "stub", q[0], model.Filter{Labels: []string{"dolt"}}, 10)
	if err != nil || len(vec) != 2 {
		t.Fatalf("%v %v", vec, err)
	}
	hits, _ := s.LoadHits(ctx, []int64{vec[0].ChunkID})
	h := hits[vec[0].ChunkID]
	if h.ID != "gt-1" || h.ChildProvenance.Field != "description" {
		t.Fatalf("%+v", h)
	}
	if v, _ := s.VectorTopK(ctx, "stub", q[0], model.Filter{Since: ptr(time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC))}, 10); len(v) != 0 {
		t.Fatal("since filter must exclude old docs")
	}
	s.Tombstone(ctx, model.KindBead, "gt", "gt-1")
	if v, _ := s.TextTopK(ctx, "dolt", model.Filter{}, 10); len(v) != 1 {
		t.Fatal("tombstones excluded by default")
	}
	if v, _ := s.TextTopK(ctx, "dolt", model.Filter{IncludeDeleted: true}, 10); len(v) != 2 {
		t.Fatal("--include-deleted must include them")
	}
}
```

- [ ] **Step 4: Implement search**

```go
package store

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/pgvector/pgvector-go"

	"github.com/sloanahrens/history-man/internal/model"
)

type Scored struct {
	ChunkID, DocID int64
	Score          float64
}

// where compiles a Filter into SQL over documents d. Args start at $n.
func where(f model.Filter, n int) (string, []any) {
	var conds []string
	var args []any
	add := func(cond string, v any) {
		args = append(args, v)
		conds = append(conds, fmt.Sprintf(cond, len(args)+n-1))
	}
	if !f.IncludeDeleted {
		conds = append(conds, "d.deleted_at is null")
	}
	if len(f.Rigs) > 0 {
		add("d.rig = any($%d)", f.Rigs)
	}
	if len(f.Kinds) > 0 {
		add("d.kind = any($%d)", f.Kinds)
	}
	if len(f.Statuses) > 0 {
		add("d.metadata->>'status' = any($%d)", f.Statuses)
	}
	if len(f.Types) > 0 {
		add("d.metadata->>'type' = any($%d)", f.Types)
	}
	if len(f.Labels) > 0 {
		add("d.metadata->'labels' ?| $%d", f.Labels)
	}
	if len(f.Paths) > 0 {
		add("d.metadata->'paths' ?| $%d", f.Paths)
	}
	if f.Priority != nil {
		add("(d.metadata->>'priority')::int = $%d", *f.Priority)
	}
	if f.Since != nil {
		add("(d.metadata->>'updated_at')::timestamptz >= $%d", *f.Since)
	}
	if f.Until != nil {
		add("(d.metadata->>'updated_at')::timestamptz <= $%d", *f.Until)
	}
	if len(conds) == 0 {
		return "true", args
	}
	return strings.Join(conds, " and "), args
}

func scan(rows interface {
	Next() bool
	Scan(...any) error
	Close()
	Err() error
}) ([]Scored, error) {
	defer rows.Close()
	var out []Scored
	for rows.Next() {
		var s Scored
		if err := rows.Scan(&s.ChunkID, &s.DocID, &s.Score); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

func (s *Store) VectorTopK(ctx context.Context, mdl string, vec []float32, f model.Filter, k int) ([]Scored, error) {
	// The model is inlined as a validated literal (quoteLiteral, index.go) rather than
	// bound: pgx prepares statements, and a generic plan cannot prove the partial
	// index predicate `where model = '<literal>'` against a parameter — it would fall
	// back to a sequential scan over chunk_embeddings.
	cond, args := where(f, 3)
	q := fmt.Sprintf(`select c.id, d.id, 1 - (e.embedding::vector(%d) <=> $1) as score
		from chunk_embeddings e join chunks c on c.id = e.chunk_id join documents d on d.id = c.document_id
		where e.model = %s and %s order by e.embedding::vector(%d) <=> $1 limit $2`, len(vec), quoteLiteral(mdl), cond, len(vec))
	rows, err := s.pool.Query(ctx, q, append([]any{pgvector.NewVector(vec), k}, args...)...)
	if err != nil {
		return nil, err
	}
	return scan(rows)
}

func (s *Store) TextTopK(ctx context.Context, text string, f model.Filter, k int) ([]Scored, error) {
	cond, args := where(f, 3)
	q := fmt.Sprintf(`select c.id, d.id, ts_rank_cd(c.tsv, q) as score
		from chunks c join documents d on d.id = c.document_id, websearch_to_tsquery('english', $1) q
		where c.tsv @@ q and %s order by score desc limit $2`, cond)
	rows, err := s.pool.Query(ctx, q, append([]any{text, k}, args...)...)
	if err != nil {
		return nil, err
	}
	return scan(rows)
}

func (s *Store) LoadHits(ctx context.Context, chunkIDs []int64) (map[int64]model.Hit, error) {
	rows, err := s.pool.Query(ctx, `select c.id, d.id, d.kind, d.rig, d.source_id, d.title, d.body, d.provenance, c.provenance, c.text
		from chunks c join documents d on d.id = c.document_id where c.id = any($1)`, chunkIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]model.Hit{}
	for rows.Next() {
		var h model.Hit
		var cid, did int64
		var prov, cprov []byte
		var childText string
		if err := rows.Scan(&cid, &did, &h.Kind, &h.Rig, &h.ID, &h.Title, &h.Body, &prov, &cprov, &childText); err != nil {
			return nil, err
		}
		json.Unmarshal(prov, &h.Provenance)
		json.Unmarshal(cprov, &h.ChildProvenance)
		h.SetIDs(did, cid, childText)
		out[cid] = h
	}
	return out, rows.Err()
}

func (s *Store) NeighborIDs(ctx context.Context, rig, beadID string) ([]string, error) {
	rows, err := s.pool.Query(ctx, `
		select source_id from documents where kind='bead' and rig=$1 and deleted_at is null and metadata->'deps' ? $2
		union
		select jsonb_array_elements_text(metadata->'deps') from documents where kind='bead' and rig=$1 and source_id=$2`, rig, beadID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}
```

Add to `model.Hit` (unexported fields are set through a method so `store` can fill them): `func (h *Hit) SetIDs(doc, chunk int64, childText string)` storing `docID`, `chunkID`, `childText`; and getters `DocID() int64`, `ChunkID() int64`, `ChildText() string`.

- [ ] **Step 5: Failing query test and implementation**

`internal/query/query_test.go` seeds three beads as in the search test (extract `seed` into `internal/store/testdb.Seed(t, s)`), then:
```go
func TestQueryReturnsRerankedParentsWithProvenance(t *testing.T) {
	s := testdb.New(t)
	testdb.Seed(t, s)
	d := Deps{Store: s, Embedder: stub.Embedder{Dimension: 16, ModelName: "stub"}, Reranker: stub.Reranker{}, MinScore: 0.05}
	hits, err := Query(context.Background(), d, "dolt server hang", model.Filter{}, 6)
	if err != nil || len(hits) == 0 {
		t.Fatalf("%v %v", hits, err)
	}
	if hits[0].ID != "gt-1" || hits[0].Rank != 1 || hits[0].Provenance.Rig != "gt" || hits[0].ChildProvenance.Field != "description" {
		t.Fatalf("%+v", hits[0])
	}
	if hits, _ = Query(context.Background(), d, "dolt", model.Filter{Statuses: []string{"open"}}, 6); len(hits) != 1 || hits[0].ID != "gt-3" {
		t.Fatalf("filtered: %+v", hits)
	}
	if hits, _ = Query(context.Background(), d, "zzz nothing", model.Filter{}, 6); len(hits) != 0 {
		t.Fatalf("empty result is valid: %+v", hits)
	}
}
```

`internal/query/query.go`:
```go
// Package query is the recall path: prefilter → hybrid top-K → RRF → rerank
// → capped parents with provenance.
package query

import (
	"context"
	"sort"

	"github.com/sloanahrens/history-man/internal/chunk"
	"github.com/sloanahrens/history-man/internal/model"
	"github.com/sloanahrens/history-man/internal/provider"
	"github.com/sloanahrens/history-man/internal/rank"
	"github.com/sloanahrens/history-man/internal/store"
)

const (
	Candidates = 30
	RRFK       = 60
)

type Deps struct {
	Store    *store.Store
	Embedder provider.Embedder
	Reranker provider.Reranker
	MinScore float64 // hits reranked below this are dropped; 0 keeps everything
}

func Query(ctx context.Context, d Deps, text string, f model.Filter, limit int) ([]model.Hit, error) {
	vecs, err := d.Embedder.Embed(ctx, []string{text})
	if err != nil {
		return nil, err
	}
	byVec, err := d.Store.VectorTopK(ctx, d.Embedder.Model(), vecs[0], f, Candidates)
	if err != nil {
		return nil, err
	}
	byText, err := d.Store.TextTopK(ctx, text, f, Candidates)
	if err != nil {
		return nil, err
	}
	fused := rank.Fuse(RRFK, byVec, byText)
	if len(fused) == 0 {
		return []model.Hit{}, nil
	}
	ids := make([]int64, len(fused))
	for i, s := range fused {
		ids[i] = s.ChunkID
	}
	loaded, err := d.Store.LoadHits(ctx, ids)
	if err != nil {
		return nil, err
	}
	hits := make([]model.Hit, 0, len(fused))
	docs := make([]string, 0, len(fused))
	for _, s := range fused {
		h, ok := loaded[s.ChunkID]
		if !ok {
			continue
		}
		h.Body, h.Truncated = chunk.Window(h.Body, h.ChildText())
		hits = append(hits, h)
		docs = append(docs, h.Body)
	}
	scores, err := d.Reranker.Rerank(ctx, text, docs)
	if err != nil {
		return nil, err
	}
	kept := hits[:0]
	for i := range hits {
		hits[i].Score = scores[i]
		if scores[i] >= d.MinScore {
			kept = append(kept, hits[i])
		}
	}
	hits = kept
	sort.SliceStable(hits, func(i, j int) bool { return hits[i].Score > hits[j].Score })
	if len(hits) > limit {
		hits = hits[:limit]
	}
	for i := range hits {
		hits[i].Rank = i + 1
	}
	return hits, nil
}
```

- [ ] **Step 6: `hm query` command**

`internal/cli/cmd_query.go`: flags `--rig/--kind/--status/--label/--path/--type` (repeatable via a `multi` `flag.Value`), `--priority int`, `--since/--until` (RFC3339 or `YYYY-MM-DD`), `--limit 6`, `--min-score` (default `cfg.MinScore`), `--include-deleted`; `query.Deps.MinScore` comes from config; positional text = remaining args joined by space (exit 2 when empty). Human output: one block per hit — `#<rank> <score:.2f> <kind> <rig>/<id> — <title>` then provenance line (`field`/`path#heading`) then the first 300 chars of body. JSON: the `[]model.Hit`.

`internal/cli/cli_query_test.go`: with `HM_CONFIG` pointing at the testcontainers DSN + stub providers, seed via `testdb.Seed`, run `Run([]string{"query","--json","dolt","hang"}, …)`, assert exit 0 and `"id": "gt-1"` first; run `Run([]string{"query"}, …)` → exit 2.

- [ ] **Step 7: Test, lint, commit**

Run: `go test ./... && make lint` → PASS.

```bash
git add -A && git commit -m "feat: hybrid RRF + rerank query path and hm query"
```

---

### Task 11: `hm related`

**Files:**
- Create: `internal/query/related.go`, `internal/query/related_test.go`, `internal/cli/cmd_related.go`

**Interfaces:**
- Consumes: `query.Query`, `store.NeighborIDs`, `store.GetDocument(ctx, kind, rig, sourceID) (model.Document, error)` (add to `documents.go`: selects title/body/metadata/provenance; `pgx.ErrNoRows` → `ErrNotFound`).
- Produces: `query.Related(ctx, d Deps, beadID string, limit int) ([]model.Hit, error)` — finds the bead across rigs (`select rig from documents where kind='bead' and source_id=$1`; ambiguity → first by rig name, note in `Via`), query text = title + "\n" + description section of body, filter `IncludeDeleted=false`, excludes the bead itself, tags `Via` as `dep+semantic` / `semantic` / appended `dep` (neighbours not already present, loaded via `GetDocument`, `Score 0`).

- [ ] **Step 1: Failing test**

```go
func TestRelatedTagsDepAndSemantic(t *testing.T) {
	s := testdb.New(t)
	testdb.Seed(t, s) // gt-1 dolt hang, gt-2 witness, gt-3 dolt cleanup
	ctx := context.Background()
	// gt-3 depends on gt-2 (no lexical overlap) — must appear via "dep".
	s.UpsertDocument(ctx, model.Document{Kind: model.KindBead, Rig: "gt", SourceID: "gt-3", Title: "dolt cleanup orphan databases", Body: "dolt cleanup orphan databases", ContentHash: "x",
		Metadata: model.Metadata{Status: "open", Deps: []string{"gt-2"}, UpdatedAt: "2026-09-10T00:00:00Z"}, Provenance: model.Provenance{Rig: "gt", ID: "gt-3"}},
		[]model.Chunk{{Ordinal: 0, Text: "dolt cleanup orphan databases"}})
	testdb.EmbedAll(t, s)
	d := Deps{Store: s, Embedder: stub.Embedder{Dimension: 16, ModelName: "stub"}, Reranker: stub.Reranker{}, MinScore: 0.05}
	hits, err := Related(ctx, d, "gt-3", 6)
	if err != nil {
		t.Fatal(err)
	}
	via := map[string]string{}
	for _, h := range hits {
		if h.ID == "gt-3" {
			t.Fatal("self must be excluded")
		}
		via[h.ID] = h.Via
	}
	// gt-2 shares no words with gt-3's text: the stub reranker scores it 0.0, MinScore drops it
	// from the semantic hits, and it comes back appended via the dep graph.
	if via["gt-1"] != "semantic" || via["gt-2"] != "dep" {
		t.Fatalf("%v", via)
	}
}
```

(`testdb.EmbedAll(t, s)` embeds every pending chunk with the 16-dim stub — add it to the harness; refactor `Seed` to use it.)

- [ ] **Step 2: Implement**

```go
package query

import (
	"context"
	"fmt"
	"strings"

	"github.com/sloanahrens/history-man/internal/model"
)

func Related(ctx context.Context, d Deps, beadID string, limit int) ([]model.Hit, error) {
	rig, err := d.Store.RigOfBead(ctx, beadID)
	if err != nil {
		return nil, fmt.Errorf("bead %s: %w", beadID, err)
	}
	doc, err := d.Store.GetDocument(ctx, model.KindBead, rig, beadID)
	if err != nil {
		return nil, err
	}
	text := doc.Title + "\n" + descriptionOf(doc.Body)
	hits, err := Query(ctx, d, text, model.Filter{}, limit+1)
	if err != nil {
		return nil, err
	}
	neighbors, err := d.Store.NeighborIDs(ctx, rig, beadID)
	if err != nil {
		return nil, err
	}
	isDep := map[string]bool{}
	for _, n := range neighbors {
		isDep[n] = true
	}
	out := hits[:0]
	seen := map[string]bool{}
	for _, h := range hits {
		if h.Kind == model.KindBead && h.ID == beadID {
			continue
		}
		h.Via = "semantic"
		if h.Kind == model.KindBead && isDep[h.ID] {
			h.Via = "dep+semantic"
		}
		seen[h.ID] = true
		out = append(out, h)
	}
	if len(out) > limit {
		out = out[:limit]
	}
	for _, n := range neighbors {
		if seen[n] {
			continue
		}
		nd, err := d.Store.GetDocument(ctx, model.KindBead, rig, n)
		if err != nil {
			continue // neighbour not yet synced
		}
		out = append(out, model.Hit{Kind: model.KindBead, Rig: rig, ID: n, Title: nd.Title, Body: nd.Body, Provenance: nd.Provenance, Via: "dep"})
	}
	for i := range out {
		out[i].Rank = i + 1
	}
	return out, nil
}

// descriptionOf returns the "## Description" section of a rendered bead body.
func descriptionOf(body string) string {
	i := strings.Index(body, "## Description\n")
	if i < 0 {
		return ""
	}
	rest := body[i+len("## Description\n"):]
	if j := strings.Index(rest, "\n## "); j >= 0 {
		rest = rest[:j]
	}
	return strings.TrimSpace(rest)
}
```

Add `(*Store).RigOfBead(ctx, id) (string, error)` (`select rig from documents where kind='bead' and source_id=$1 order by rig limit 1`; `ErrNotFound` when none) to `documents.go`.

`internal/cli/cmd_related.go`: `hm related <bead-id> [--limit 6]`; unknown bead → exit 2 with "not synced".

- [ ] **Step 3: Test, lint, commit**

Run: `go test ./... && make lint` → PASS.

```bash
git add -A && git commit -m "feat: hm related with dep-graph tagging"
```

---

### Task 12: `hm status`

**Files:**
- Create: `internal/status/status.go`, `internal/status/status_test.go`, `internal/cli/cmd_status.go`, `internal/store/stats.go`

**Interfaces:**
- Consumes: `store.SchemaVersion/EmbeddingCounts/ChunkCount/HasIndex`, `config.Config`.
- Produces:
  ```go
  // store/stats.go
  type SourceStat struct { Source, Rig string; Documents, Tombstones int; RanAt time.Time }
  func (s *Store) SourceStats(ctx) ([]SourceStat, error)   // join sync_cursors with document counts by (kind→source, rig)
  // status
  type Report struct {
      DB string `json:"db"`                      // "ok" | error text
      SchemaVersion int `json:"schema_version"`
      Sources []SourceRow `json:"sources"`       // SourceRow{Source, Rig string; Documents, Tombstones int; LastSync time.Time; StaleFor string; Stale bool}
      Chunks int `json:"chunks"`
      Embedded map[string]int `json:"embedded_by_model"`
      CurrentModel string `json:"current_model"`
      StaleModelChunks int `json:"stale_model_chunks"`  // chunks lacking a current-model embedding
      IndexPresent bool `json:"index_present"`
      Embed string `json:"embed"`                 // "ok" | "unreachable at <url>" | "skipped" (stub)
      Rerank string `json:"rerank"`               // same; probes <rerank.url>/health for llamacpp, /api/tags for ollama
  }
  func Collect(ctx, s *store.Store, cfg config.Config, now time.Time) (Report, error)
  func (r Report) Healthy() bool   // DB ok, Embed and Rerank not "unreachable…", and no Sources[i].Stale
  ```
  Stale = `now - LastSync > 2 * cfg.SyncInterval`. A source/rig with no cursor yet is reported with zero `LastSync` and `Stale=false` (never synced ≠ stale). Exit: `Healthy()` → 0 else 1; DB unreachable → prints a report with `DB` set and exits 1 (not 2 — the plugin distinguishes).

- [ ] **Step 1: Failing test**

```go
func TestStatusReportsStaleness(t *testing.T) {
	s := testdb.New(t)
	testdb.Seed(t, s)
	ctx := context.Background()
	cfg := config.Default()
	cfg.Embed = config.Provider{Provider: "stub", Model: "stub", Dim: 16}
	old := time.Now().Add(-1 * time.Hour)
	s.PutCursor(ctx, "beads", "gt", store.Cursor{IDs: map[string]time.Time{}, RanAt: old})
	r, err := Collect(ctx, s, cfg, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if r.DB != "ok" || r.SchemaVersion != 1 || r.Chunks != 3 || r.Embedded["stub"] != 3 || r.StaleModelChunks != 0 {
		t.Fatalf("%+v", r)
	}
	if len(r.Sources) != 1 || !r.Sources[0].Stale || r.Healthy() {
		t.Fatalf("1h old cursor with 15m interval must be stale: %+v", r.Sources)
	}
	s.PutCursor(ctx, "beads", "gt", store.Cursor{IDs: map[string]time.Time{}, RanAt: time.Now()})
	r, _ = Collect(ctx, s, cfg, time.Now())
	if !r.Healthy() {
		t.Fatalf("%+v", r)
	}
}
```

- [ ] **Step 2: Implement** `SourceStats` (SQL: `select c.source, c.rig, c.ran_at, count(d.id) filter (where d.deleted_at is null), count(d.id) filter (where d.deleted_at is not null) from sync_cursors c left join documents d on d.rig=c.rig and d.kind = case c.source when 'docs' then 'doc' else 'bead' end group by 1,2,3`), `Collect` assembling the report (runtime probes with a 2 s timeout: embed `GET <embed.url>/api/tags` when provider is `ollama`; rerank `GET <rerank.url>/health` when `llamacpp`, `/api/tags` when `ollama`; `"skipped"` for `stub` — the status test uses stub for both so no network is touched), `cmdStatus` printing one line per section in human mode:

```
db ok (schema 1)   chunks 3   embedded stub=3   stale-model 0   index yes   embed ok   rerank ok
beads/gt   docs=3 tombstones=0   last sync 2026-09-11T10:00:00Z (2m ago)
```

- [ ] **Step 3: Test, lint, commit** → `go test ./... && make lint` PASS.

```bash
git add -A && git commit -m "feat: hm status with staleness, stale-model chunks and index health"
```

---

### Task 13: `hm eval`

**Files:**
- Create: `internal/eval/eval.go`, `internal/eval/eval_test.go`, `internal/cli/cmd_eval.go`, `eval/golden.jsonl` (placeholder header only; Task 16 fills it)

**Interfaces:**
- Consumes: `query.Query`, `model.Filter`.
- Produces: `eval.Case{Query string; Expected []string; Filters model.Filter}` (JSON tags `query`, `expected`, `filters` where filters is `{rig:[],kind:[],status:[],label:[]}`), `eval.Load(path) ([]Case, error)` (JSONL; blank lines and `#` comments skipped), `eval.Run(ctx, d query.Deps, cases []Case, k int) Result` with `Result{Cases []CaseResult; MeanRecall float64}`, `CaseResult{Query string; Expected, Got []string; Hits int; Recall float64}` where `Recall = |expected ∩ top-k ids| / |expected|`.

- [ ] **Step 1: Failing test**

```go
func TestEvalRecallAt6(t *testing.T) {
	s := testdb.New(t)
	testdb.Seed(t, s)
	d := query.Deps{Store: s, Embedder: stub.Embedder{Dimension: 16, ModelName: "stub"}, Reranker: stub.Reranker{}, MinScore: 0.05}
	p := filepath.Join(t.TempDir(), "g.jsonl")
	os.WriteFile(p, []byte("# comment\n{\"query\":\"dolt hang\",\"expected\":[\"gt-1\"]}\n\n{\"query\":\"witness\",\"expected\":[\"gt-2\",\"gt-999\"]}\n"), 0o644)
	cases, err := Load(p)
	if err != nil || len(cases) != 2 {
		t.Fatalf("%v %v", cases, err)
	}
	r := Run(context.Background(), d, cases, 6)
	if r.Cases[0].Recall != 1 || r.Cases[1].Recall != 0.5 || r.MeanRecall != 0.75 {
		t.Fatalf("%+v", r)
	}
}
```

- [ ] **Step 2: Implement** `Load`/`Run` as specified; `cmdEval`: `hm eval [--golden eval/golden.jsonl] [--k 6]`; human output one line per case `✓/✗ recall=0.50  <query>` then `mean recall@6 = 0.75 (n=20)`; exit 0 always (no threshold); exit 2 only when the file is unreadable or the DB is down.

- [ ] **Step 3: Test, lint, commit** → PASS.

```bash
git add -A && git commit -m "feat: hm eval with recall@k over a golden JSONL"
```

---

### Task 14: Ollama and llama.cpp providers + rerank spike

**Files:**
- Create: `internal/provider/ollama/ollama.go`, `internal/provider/ollama/ollama_test.go`, `internal/provider/llamacpp/llamacpp.go`, `internal/provider/llamacpp/llamacpp_test.go`, `internal/provider/register.go`
- Read (exists, do not rewrite): `docs/spikes/2026-09-rerank-runtime.md`

**Interfaces:**
- Consumes: `provider.RegisterEmbedder/RegisterReranker`, `config.Provider`.
- Produces: `ollama.Embedder{URL, ModelName string; dim int}` (POST `/api/embed` `{"model","input":[…]}` → `{"embeddings":[[…]]}`; `Dim()` = length of the first vector seen, else `config.Dim`), `ollama.Reranker{URL, ModelName string}` (POST `/api/generate` per pair with the Qwen3-Reranker prompt template `<Instruct>: Given a query and a document, judge whether the document answers the query. <Query>: … <Document>: …`, `"options":{"num_predict":1,"temperature":0}`, `"logprobs":true` when supported; score = P(yes) from logprobs, else 1.0 if the response starts with "yes" and 0.0 otherwise), `llamacpp.Reranker{URL, ModelName string}` (POST `/v1/rerank` `{"model","query","documents"}` → `results[].relevance_score` in index order). `register.go` imports both and registers `"ollama"` (embed + rerank) and `"llamacpp"` (rerank); `cli` imports `_ "…/provider/register"`.

- [ ] **Step 1: Failing tests with `httptest` servers**

```go
func TestOllamaEmbedPostsInputAndReportsDim(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/embed" {
			t.Fatalf("path %s", r.URL.Path)
		}
		json.NewDecoder(r.Body).Decode(&got)
		w.Write([]byte(`{"embeddings":[[0.1,0.2,0.3],[0.4,0.5,0.6]]}`))
	}))
	defer srv.Close()
	e := &Embedder{URL: srv.URL, ModelName: "qwen3-embedding:0.6b"}
	v, err := e.Embed(context.Background(), []string{"a", "b"})
	if err != nil || len(v) != 2 || len(v[1]) != 3 || e.Dim() != 3 {
		t.Fatalf("%v %v dim=%d", v, err, e.Dim())
	}
	if got["model"] != "qwen3-embedding:0.6b" || len(got["input"].([]any)) != 2 {
		t.Fatalf("%v", got)
	}
}

func TestOllamaRerankParsesYesNo(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		var req map[string]any
		json.NewDecoder(r.Body).Decode(&req)
		if strings.Contains(req["prompt"].(string), "<Document>: relevant") {
			w.Write([]byte(`{"response":"yes","done":true}`))
			return
		}
		w.Write([]byte(`{"response":"no","done":true}`))
	}))
	defer srv.Close()
	s, err := (&Reranker{URL: srv.URL, ModelName: "qwen3-reranker:0.6b"}).Rerank(context.Background(), "q", []string{"relevant", "noise"})
	if err != nil || s[0] <= s[1] || calls != 2 {
		t.Fatalf("%v %v calls=%d", s, err, calls)
	}
}

func TestOllamaUnreachableIsError(t *testing.T) {
	_, err := (&Embedder{URL: "http://127.0.0.1:1", ModelName: "m"}).Embed(context.Background(), []string{"a"})
	if err == nil || !strings.Contains(err.Error(), "127.0.0.1:1") {
		t.Fatalf("error must name the URL: %v", err)
	}
}
```

`llamacpp_test.go`: server asserts path `/v1/rerank`, returns `{"results":[{"index":1,"relevance_score":0.9},{"index":0,"relevance_score":0.1}]}`; assert scores come back **in document order** `[0.1, 0.9]`.

- [ ] **Step 2: Implement** both providers with a shared 60 s `http.Client`, error messages that include the URL and model, and `register.go`:

```go
// Package register wires the real providers into the registry. Imported for
// side effects by cli; tests never import it.
package register

import (
	"github.com/sloanahrens/history-man/internal/config"
	"github.com/sloanahrens/history-man/internal/provider"
	"github.com/sloanahrens/history-man/internal/provider/llamacpp"
	"github.com/sloanahrens/history-man/internal/provider/ollama"
)

func init() {
	provider.RegisterEmbedder("ollama", func(p config.Provider) (provider.Embedder, error) {
		return &ollama.Embedder{URL: p.URL, ModelName: p.Model, Fallback: p.Dim}, nil
	})
	provider.RegisterReranker("ollama", func(p config.Provider) (provider.Reranker, error) {
		return &ollama.Reranker{URL: p.URL, ModelName: p.Model}, nil
	})
	provider.RegisterReranker("llamacpp", func(p config.Provider) (provider.Reranker, error) {
		return &llamacpp.Reranker{URL: p.URL, ModelName: p.Model}, nil
	})
}
```

- [ ] **Step 3: Confirm against the recorded spike (no new spike)**

`docs/spikes/2026-09-rerank-runtime.md` already exists on `main` (commit 46de16f) and records the decision: `llama-server --reranking` with `ggml-org/Qwen3-Reranker-0.6B-Q8_0-GGUF` (file at `~/.cache/hm/models/Qwen3-Reranker-0.6B-ggml-Q8_0.gguf`, brew llama.cpp 0.4.0 installed). Do not rewrite it. Start the server with the command in that doc, then run `hm sync && hm query "dolt hang"` against the real town and confirm the top hit is a dolt bead with score > 0.5. Add `make rerank-serve` (runs the llama-server command in the foreground) and the README launch note; keep `config.Default().Rerank` as `llamacpp`.

- [ ] **Step 4: Test, lint, commit**

Run: `go test ./... && make lint` → PASS.

```bash
git add -A && git commit -m "feat: ollama embed/rerank and llama.cpp rerank providers; rerank runtime spike"
```

---

### Task 15: Gastown contrib — hm-sync plugin and deploy.sh

**Files:**
- Create: `contrib/gastown/plugins/hm-sync/plugin.md`, `contrib/gastown/plugins/hm-sync/run.sh`, `contrib/gastown/plugins/hm-sync/run_test.sh`, `contrib/gastown/deploy.sh`, `contrib/gastown/README.md`

**Interfaces:**
- Consumes: `hm status --json` exit semantics (0 healthy, 1 unhealthy/stale, 2 error), `hm sync --json`.
- Produces: a plugin directory installable at `~/gt/plugins/hm-sync` and `deploy.sh --town <path> [--check] [--force]` which copies the plugin dir, writes `<town>/plugins/hm-sync/.hm-manifest.json` (source commit + sha256 per file) and, with `--check`, reports in-sync / drifted / missing per file with exit 1 on any drift. `make test` runs `run_test.sh` via a `test-contrib` target folded into `test`.

- [ ] **Step 1: plugin.md**

```toml
+++
name = "hm-sync"
description = "Incremental history-man sync of beads and docs from every rig"
version = 1

[gate]
type = "cooldown"
duration = "15m"

[tracking]
labels = ["plugin:hm-sync", "category:knowledge"]
digest = true

[execution]
timeout = "10m"
notify_on_failure = true
severity = "medium"
+++

# hm-sync

Runs `hm status` then `hm sync`. Never starts containers: if Postgres is down the
plugin fails and the failure notification is the signal to run `hm up` by hand.
Executed via `run.sh` — no AI interpretation.
```

- [ ] **Step 2: Failing `run_test.sh`** (bash; uses a fake `hm` on PATH that records argv and returns scripted exit codes):

```bash
#!/usr/bin/env bash
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
tmp=$(mktemp -d); trap 'rm -rf "$tmp"' EXIT
mkdir -p "$tmp/bin"
cat > "$tmp/bin/hm" <<'EOF'
#!/usr/bin/env bash
echo "$*" >> "$FAKE_HM_LOG"
case "$1" in
  status) echo '{"db":"ok"}'; exit "${FAKE_STATUS_EXIT:-0}";;
  sync)   echo '{"Embedded":1}'; exit "${FAKE_SYNC_EXIT:-0}";;
esac
EOF
chmod +x "$tmp/bin/hm"
export PATH="$tmp/bin:$PATH" FAKE_HM_LOG="$tmp/log"

# healthy: status then sync, exit 0
: > "$FAKE_HM_LOG"
"$here/run.sh" >/dev/null
grep -q '^status --json' "$FAKE_HM_LOG" && grep -q '^sync --json' "$FAKE_HM_LOG" || { echo "FAIL: expected status then sync"; exit 1; }

# unhealthy: exit 1 and NO sync, NO hm up
: > "$FAKE_HM_LOG"
if FAKE_STATUS_EXIT=1 "$here/run.sh" >/dev/null 2>&1; then echo "FAIL: unhealthy must fail"; exit 1; fi
grep -q '^sync' "$FAKE_HM_LOG" && { echo "FAIL: must not sync when unhealthy"; exit 1; }
grep -q '^up' "$FAKE_HM_LOG" && { echo "FAIL: must never run hm up"; exit 1; }

# sync error propagates
if FAKE_SYNC_EXIT=2 "$here/run.sh" >/dev/null 2>&1; then echo "FAIL: sync error must fail"; exit 1; fi
echo "PASS run.sh"
```

- [ ] **Step 3: run.sh**

```bash
#!/usr/bin/env bash
# hm-sync/run.sh — check history-man health, then sync. Never starts containers.
set -euo pipefail
HM=${HM_BIN:-hm}
if ! command -v "$HM" >/dev/null 2>&1; then
  echo "hm-sync: hm binary not found (go install github.com/sloanahrens/history-man/cmd/hm@latest)" >&2
  exit 2
fi
if ! "$HM" status --json; then
  echo "hm-sync: hm status unhealthy — run 'hm up' or inspect staleness; not syncing" >&2
  exit 1
fi
"$HM" sync --json
```

- [ ] **Step 4: deploy.sh** — model on om's: `--town` (default `$GT_TOWN_ROOT` or `~/gt`), `--check`, `--force`; copies `plugins/hm-sync/{plugin.md,run.sh}` to `<town>/plugins/hm-sync/`, writes `.hm-manifest.json` `{"source_commit": "<git rev-parse HEAD>", "files": {"plugin.md": "<sha256>", "run.sh": "<sha256>"}}`; `--check` compares and prints `in-sync|drifted|missing <file>` per file, exit 1 on any non-in-sync. Add `test-contrib:` to the Makefile (`bash contrib/gastown/plugins/hm-sync/run_test.sh`) and make `test` depend on it.

- [ ] **Step 5: Test, commit**

Run: `make test` → `PASS run.sh` among the output.

```bash
git add -A && git commit -m "feat: gastown hm-sync plugin and deploy.sh with manifest check"
```

---

### Task 16: CI, `.om.json`, golden file, README finish

**Files:**
- Create: `.github/workflows/ci.yml`, `.om.json`, `eval/golden.jsonl` (20 entries), Modify: `README.md`

- [ ] **Step 1: CI workflow**

```yaml
name: ci
on:
  pull_request:
  push:
    branches: [main]
jobs:
  test:
    runs-on: [self-hosted, macOS]
    steps:
      - uses: actions/checkout@v4
      - uses: actions/setup-go@v5
        with: { go-version-file: go.mod }
      - run: docker info >/dev/null
      - run: make lint
      - run: make test
```

- [ ] **Step 2: `.om.json`** — copy om's rubric shape (`backend`, `threshold: 0.6`, `depth: standard`, `timeout: 300`) with rubric entries: `correctness` (3), `contract-stability` (2: CLI flags, JSON shapes, exit codes, the provider interfaces and the plugin's status→sync order are contracts), `tests` (2: CLI-boundary tests with stub providers; no test may call a model or read the real town), `provenance` (2: every hit path must carry typed provenance; a change that drops or blurs it is a major), `fail-open-branch` (2: a provider or Postgres failure must surface as exit 2 or a stale count — never as an empty successful result).

- [ ] **Step 3: Golden file** — 20 lines authored against the real town after a full `hm sync`: for each, pick a real bead id from `bd list` in gastown/beads/om/~/.claude and write a natural-language query a person would type to find it (e.g. `{"query":"witness stall signals lie use session capture","expected":["gt-jy5"]}`). Mix rigs; include four with a `filters` block; include two with two expected ids. Run `hm eval` and record the mean recall@6 in the README under "Baseline". The number is informational; no threshold.

- [ ] **Step 4: README** — Install (`brew install ollama`, `brew services start ollama`, `ollama pull qwen3-embedding:0.6b`, `brew install llama.cpp` + the `llama-server --reranking` command from `docs/spikes/2026-09-rerank-runtime.md`, `make install`, `hm up`), Config (the JSON example from the spec), Commands (one line each with exit codes), Gastown (`contrib/gastown/deploy.sh --town ~/gt`), Baseline recall, links to spec + ADR + CONTEXT.md.

- [ ] **Step 5: Commit**

```bash
git add -A && git commit -m "chore: CI on self-hosted runner, om rubric, eval golden file, README"
```

---

## M2 — reviewer memory (headline tasks; blocked on Task 16)

- **M2.1 Verdict source**: `internal/source/verdicts` reads `git notes --ref om list` in each rig's `mayor/rig`, parses the note JSON (`om_version, rig, mr, worker, head_sha, patch_id, score, verdict, findings_count, prior_findings, reviewed_at`), joins the receipt bead (`bd list -l plugin:quality-review …`) for findings text; identity `(rig, mr, reviewed_sha)`; one child per finding with `Provenance.FindingID`.
- **M2.2 Commit source**: `git log --format=%H%x00%s%x00%b%x00 --name-only` since the cursor sha per repo; identity `(repo, sha)`; `Metadata.Paths` = touched paths; no children.
- **M2.3 `hm context --diff`**: parse a unified diff from a file or stdin, collect touched paths, bead ids matching `[a-z]+-[a-z0-9]{3,5}` in `--bead`, branch name, and commit subjects; build a query per source of terms and merge; return ~6 kind-tagged parents.
- **M2.4 om call-site**: in om, behind config `history_man.binary`, call `hm context --diff - --json`, include hits in the review prompt under "Related history"; exit ≠ 0 → review without it.

## M3 — surfaces (headline tasks; blocked on M2)

- **M3.1 MCP server**: `hm mcp` speaking stdio MCP with tools `query`, `related`, `context`; each is a thin call into the same `query` package.
- **M3.2 `--answer`**: `hm query --answer` runs `Generator` over the top-6 parents with a citation prompt; output adds `answer` and `citations[]` referencing hit ranks.

---

## Self-review

**Spec coverage.** Sources beads/docs → Tasks 6, 7; schema/migrations/tombstones/stale-model → 3, 8, 9; chunker limits and windowing → 5; provenance typed per kind → 6, 7, 10; sync via `bd list` + `bd show --include-comments`, cursor, hash, tombstone, one-rig failure isolation, embed-failure rule → 8; query path with filters/RRF/rerank/top-6 → 10; related → 11; status incl. exit 1 and Ollama probe → 12; eval golden + recall@6 → 13; providers Ollama/llamacpp/stub + rerank spike → 4, 14; config → 2; compose/`hm up`/`hm down` → 3; CLI contract exit codes → 1, 8–13; gastown plugin never starting containers → 15; CI, `.om.json`, README, ADR, CONTEXT.md → 1, 16; M2/M3 → headline tasks. Gap fixed during review: `Metadata.Deps` added to the shared types and filled by Task 6's `Render` so `related` has structured neighbours.

**Placeholders.** None; every code step has code. The golden fixture text (Task 5) and the 20 golden queries (Task 16) are authored by the executor against real content, which the plan says explicitly.

**Type consistency.** `store.Scored{ChunkID, DocID, Score}` is used identically in `rank` and `query`; `model.Hit` unexported ids go through `SetIDs/DocID/ChunkID/ChildText`; `sync.Deps` and `query.Deps` are distinct types with distinct fields; `testdb.New/DSN/Seed/EmbedAll` are the only harness entry points; `provider.Register*` names match `register.go`.
