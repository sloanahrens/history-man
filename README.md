# history-man (hm)

Town-wide personal knowledge base over beads and docs (M2 adds om verdicts and commit
messages). Sync pulls each source through its own tool (`bd`, the filesystem), chunks
and embeds it locally, and stores it in Postgres + pgvector. `hm query` returns
reranked parents with typed provenance. The CLI is the contract; om, the gastown sync
plugin, and a later MCP server are callers.

- Design: `docs/specs/2026-09-11-history-man-design.md`
- Plan: `docs/specs/2026-09-11-history-man-plan.md` (one task = one rig bead)
- Decisions: `docs/adr/` · Vocabulary: `CONTEXT.md`

## Install

```bash
brew install ollama && brew services start ollama
ollama pull qwen3-embedding:0.6b          # embeddings — 1024-dim, POST /api/embed
brew install llama.cpp                    # llama-server — the reranker runtime
mkdir -p ~/.cache/hm/models && curl -sL -o ~/.cache/hm/models/Qwen3-Reranker-0.6B-ggml-Q8_0.gguf \
  https://huggingface.co/ggml-org/Qwen3-Reranker-0.6B-Q8_0-GGUF/resolve/main/qwen3-reranker-0.6b-q8_0.gguf
make install                              # go install ./cmd/hm → ~/go/bin/hm
hm up                                     # Postgres (pgvector) on :5433, applies migrations
make rerank-serve                         # foreground llama-server --reranking on :8012
hm sync && hm reindex                     # first sync is long: every bead fetched and embedded
```

**Postgres** runs in Docker as `hm-postgres` (compose project `hm`, volume
`hm_hm-pgdata`). `hm down` stops it and keeps the volume, so a restart loses nothing.
It is a long-lived service: gastown's container gate ignores it (it matches only
dolt/testcontainers/ryuk containers).

**Reranker.** `make rerank-serve` runs `llama-server --reranking` on the ggml-org GGUF
with `-ngl 99 -b 4096 -ub 4096` in the foreground. The batch flags matter: llama-server
scores each (query, passage) pair as one sequence and rejects any longer than its
physical batch (default 512 tokens) with HTTP 500. hm sends the matched passage — title
plus child, ≤ 2400 bytes — never a whole parent. The first start after a reboot
compiles Metal shaders through macOS's `MTLCompilerService` and can take minutes under
load; later starts take seconds. llama.cpp ships no service, so run it in a second
terminal. `ollama` rerank is implemented but unselected: the spike found it scores
flat. Rationale, scored pairs and latency: `docs/spikes/2026-09-rerank-runtime.md`.

## Config

`~/.config/hm/config.json` (or `$HM_CONFIG`); every key is optional and defaults as
shown. `hm` never reads the file's absence as an error.

```json
{
  "database_url": "postgres://hm:hm@localhost:5433/hm",
  "town_root": "~/gt",
  "extra_repos": ["~/.claude"],
  "exclude_rigs": [],
  "doc_globs": ["docs/**/*.md", "CONTEXT.md"],
  "embed":  {"provider": "ollama",   "model": "qwen3-embedding:0.6b", "url": "http://localhost:11434", "dim": 1024,
             "query_prefix": "Instruct: Given a web search query, retrieve relevant passages that answer the query\nQuery:"},
  "rerank": {"provider": "llamacpp", "model": "qwen3-reranker-0.6b",  "url": "http://localhost:8012"},
  "sync_interval": "15m",
  "min_score": 0.05
}
```

Rigs come from `<town_root>/rigs.json`; each is read at `<town_root>/<rig>/mayor/rig`.
`extra_repos` adds non-rig roots. `HM_BD` overrides the `bd` binary. Vectors are stored
per embed model, so changing `embed.model` needs an `hm sync` (to embed) and
`hm reindex` (to index); until the sync, `hm query` exits 2 naming the fix rather than
answering from full-text search alone.

`embed.query_prefix` is prepended to queries, never to stored chunks, before embedding.
The default is Qwen3-Embedding's instruction, which lifted recall@6 from 0.890 to 0.940;
it applies only while `embed.model` is a `qwen3-embedding` model, unless you set
`query_prefix` yourself (`""` turns it off).

## Commands

Every command takes `--json`. Exit 0 is success (an empty result is success), 2 an
execution error (unreachable database or provider, bad flags or input, bd failing for
every rig); only `status` uses 1. A sync where one rig's source failed exits 0 — the next
run retries it — and `hm status` shows that rig as failing (exit 1).

A hit is a whole parent (windowed to 8000 bytes around the match) with typed provenance:

```json
{"rank": 1, "score": 0.97, "kind": "bead", "rig": "hm", "id": "hm-e8v", "title": "…", "body": "…",
 "truncated": false, "provenance": {"rig": "hm", "id": "hm-e8v", "updated_at": "…"},
 "child_provenance": {"field": "acceptance"}}
```

Docs carry `{"repo", "path", "commit"}` and a child `{"heading"}`.

| Command | What it does |
|---|---|
| `hm up` / `hm down` | start (and migrate) / stop Postgres; `up` reports each runtime as `{status: ok\|unreachable\|skipped, …}` |
| `hm sync [--rig r] [--source beads\|docs]` | incremental sync: list, fetch changed, chunk, upsert, tombstone what the listing no longer holds, embed. One rig's source failing is reported and the run continues; a database error, or a source failing on every rig, is exit 2 |
| `hm reindex` | embed pending chunks for the current model, then build its HNSW index |
| `hm query [filters] <text>` | hybrid vector + full-text top-30, reciprocal rank fusion, rerank, top `--limit` (6) parents with provenance. Filters (repeatable): `--rig --kind --status --label --path --type`; also `--priority n`, `--since/--until` (RFC3339 or YYYY-MM-DD), `--min-score`, `--include-deleted` |
| `hm related [--rig r] [--limit n] <bead-id>` | work near a bead, tagged `dep+semantic`, `semantic`, or `dep` (a 1-hop dependency that did not score) |
| `hm status` | database and schema, per (source, rig) last sync / failing / stale, stale-model chunks, index, runtimes; `problems[]` (unhealthy, exit 1) and `warnings[]` |
| `hm eval [--golden eval/golden.jsonl] [--k 6]` | recall@k per golden query and the mean; no threshold, exit 0 |

## Baseline

`hm eval` over `eval/golden.jsonl` (20 hand-written queries against the first full-town
sync, 2026-09-29: 2011 beads, 367 docs, 21303 chunks; qwen3-embedding:0.6b +
Qwen3-Reranker-0.6B Q8_0): **mean recall@6 = 0.825** (16 full hits, one half, three
misses), ~0.4 s per query. The misses are mostly near-duplicate beads, not bad ranking:

- "local ollama polecats run with no hooks or guards at all": gt-hstv (the same bug,
  filed separately) ranks first; expected gt-be0z is not in the top 6.
- "messages to the refinery pile up and are never delivered": gt-afa7 and gt-dekkl, the
  same nudge-queue symptom, rank above the expected gt-9le0e.
- "rejecting a merge request reopens work that already merged": a genuine miss; other
  merge-queue beads (gt-ntqf, gt-2usm) outrank the expected gt-pvwy.
- "tests are slow because macOS scans every new executable" (half): the exec-tax research
  doc is found; the bead claude-quq is outranked by the test-rewrite plan docs.

The golden file is a manual benchmark over the real town, not a test fixture: it cannot
run in CI, and its ids assume that town. It stays strict so the number compares models,
not judgement calls; re-run `hm eval` after any model or pipeline change.

## Develop

`make build` · `make test` (Docker-backed: one testcontainers Postgres per test binary,
a fresh database per test; no model calls; also the plugin's shell tests) ·
`make lint` (`go vet` + `gofmt`). In the town, run the suite under the container gate:
`gt slot run --role hm/crew/<you> -- make test`. CI (self-hosted `hm-mac`) does the same.

After changing rendering, unit splitting or the chunker, bump `sync.PipelineVersion`:
the next sync then re-processes every document once.

## Gastown

`contrib/gastown/` holds the `hm-sync` script plugin (every 15 minutes: `hm sync`, then
`hm status` for the receipt; the run fails only when the sync does) and `deploy.sh`,
which installs it with a manifest and checks it for drift. See
`contrib/gastown/README.md`.
