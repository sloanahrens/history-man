# history-man (hm) — v1 design

Town-wide personal knowledge base over beads, docs, om verdicts, and commit messages.
Produced by wayfinder ticket claude-cen.7 (map claude-cen). The 21 decisions from the
cen.3 grilling (2026-09-10) are the design; this document records them build-ready and
fills the gaps settled in the cen.7 grilling (2026-09-11): schema, chunker, provider
seam, compose lifecycle, sync plugin. Research basis: `docs/research/agentcore-kb.md`.
Sibling spec: `docs/specs/organic-mechanic.md` (om consumes `hm context --diff` in M2).

## Problem Statement

Work history accrues in beads across every rig, in docs, in om's verdicts, and in commit
messages — and the only way back into it is `bd search` (linear, per-rig, title/text
substring). A reviewer deciding whether a change repeats a mistake, a planning session
asking "have we hit this before", or a human recalling last week's decision all need
semantic recall over the whole town with provenance back to the source. Nothing provides
it, and the value compounds only if ingestion starts before the history is large.

## Solution

`hm` is a CLI-fronted retrieval service. A sync pulls documents from each source through
the source's own tool (the `bd` binary, the filesystem, `git`), renders each into a
parent document, splits it into children at natural boundaries, embeds the children with
a local model, and stores everything in one Postgres database (pgvector + tsvector).
A query pre-filters on metadata in SQL, runs hybrid vector + keyword retrieval, fuses by
reciprocal rank, reranks with a local cross-encoder, and returns whole parents with typed
provenance. The CLI is the contract; om, the gastown sync plugin, and a later MCP wrapper
are all callers of it.

## User Stories

1. As the overseer, I want `hm query "<text>"` to return the beads, doc sections, and verdicts most related to a question, with a pointer back to each, so that recall across rigs takes one command.
2. As om, I want `hm context --diff <patch>` to return related history for a change under review, so that reviews get sharper as history accumulates.
3. As a planning session, I want `hm related <bead-id>` to surface prior work near a bead, so that specs cite what exists instead of re-deriving it.
4. As the overseer, I want sync to run itself every 15 minutes through the town, so that the KB is never more than one patrol behind.
5. As the overseer, I want every hit to carry typed provenance (rig, id, field; repo, path, heading; mr, sha, finding), so that results are verifiable, not vibes.
6. As the overseer, I want deleted beads and GC'd receipts to remain queryable as tombstones, so that the KB remembers what the town forgot.
7. As the overseer, I want the embedding and reranking models swappable by config, so that model choices remain configuration, never code.
8. As the overseer, I want `hm status` to tell me sync staleness, stale-model chunks, and index health in one line, so that I can trust or distrust a result.
9. As the overseer, I want `hm eval` against a hand-written golden file, so that retrieval quality has a number before it has a threshold.
10. As a CI job, I want hm's test suite to run without model calls, so that correctness is deterministic and cheap.

## Implementation Decisions

### Language, layout, dependencies

Go 1.27+, module `github.com/sloanahrens/history-man`, binary `hm`, standard `cmd/` +
`internal/` layout. Makefile targets `build`, `test`, `lint`, `install`, `clean`
(gastown-uniform, mirrors om). Private GitHub repo, added as gastown rig `hm` on
creation. Distribution is `go install`. CLI is stdlib `flag` + a subcommand switch
(om's pattern); dependencies are `jackc/pgx/v5`, `pgvector/pgvector-go`, and
`testcontainers-go` (test only). The Go library is never public.

Packages: `cmd/hm`, `internal/cli`, `internal/config`, `internal/source/{beads,docs}`
(M2 adds `verdicts`, `commits`), `internal/chunk`, `internal/provider/{ollama,llamacpp,stub}`,
`internal/store`, `internal/rank`, `internal/eval`, `internal/compose`.

### Sources (v1)

| Kind | Origin | Identity | Children |
|---|---|---|---|
| `bead` | `bd` per rig | `(rig, id)` | field boundaries: description, acceptance, notes sections (`##`), each comment |
| `doc` | filesystem: `docs/**`, `CONTEXT.md`, `docs/adr` of each rig's `mayor/rig` and `~/.claude` | `(repo, path)` | `##`/`###` headings |
| `verdict` (M2) | git note `refs/notes/om` in `<town>/<rig>/.repo.git` (receipts dropped: label-only wisps, see M2 plan F2) | `(rig, mr, reviewed_sha)` | one per finding |
| `commit` (M2) | `git log` per repo | `(repo, sha)` | none — single chunk |

Excluded: hq mail and wisps (except receipts), raw town events, diffs, session
transcripts. Rigs come from `~/gt/rigs.json`; `extra_repos` (default `["~/.claude"]`)
adds non-rig bead roots; `exclude_rigs` removes. hq (`~/gt` itself) is excluded in M1.

### Storage: Postgres + pgvector

One database, one docker container, owned by hm (see Lifecycle). Rationale and the
rejected alternative are recorded in ADR 0001 (Appendix A), seeded into the repo.

Migration 0001:

```sql
documents(
  id bigserial primary key,
  kind text not null,                 -- bead | doc | verdict | commit
  rig text not null,                  -- rig name, or repo name for docs/commits
  source_id text not null,            -- bead id | path | mr:sha | sha
  title text not null,
  body text not null,                 -- rendered parent
  metadata jsonb not null,            -- prefilter fields: status, type, priority, labels[], paths[], updated_at
  provenance jsonb not null,          -- typed per kind (see Provenance)
  content_hash text not null,
  source_updated_at timestamptz,
  synced_at timestamptz not null,
  deleted_at timestamptz,             -- tombstone; never purged
  unique (kind, rig, source_id)
);  -- gin (metadata jsonb_path_ops)

chunks(
  id bigserial primary key,
  document_id bigint references documents on delete cascade,
  ordinal int not null,
  text text not null,
  tsv tsvector generated always as (to_tsvector('english', text)) stored,
  provenance jsonb not null           -- the child's own ref (field, heading, finding_id)
);  -- gin (tsv)

chunk_embeddings(
  chunk_id bigint references chunks on delete cascade,
  model text not null,
  dim int not null,
  embedding vector not null,          -- untyped; dim enforced per model by the index
  primary key (chunk_id, model)
);

sync_cursors(source text, rig text, cursor jsonb not null, ran_at timestamptz not null,
             primary key (source, rig));
schema_migrations(version int primary key, applied_at timestamptz not null);
```

`hm reindex` creates, for the configured model, a partial HNSW index
`ON chunk_embeddings USING hnsw ((embedding::vector(<dim>)) vector_cosine_ops) WHERE model = '<model>'`,
and (re)embeds every chunk lacking a row for that model. Queries search only rows whose
`model` equals the configured model — the model name is inlined as a validated literal
in the query text, not bound as a parameter, so the planner can prove the partial-index
predicate under pgx's prepared statements; rows for other models are "stale-model chunks",
counted by `hm status`, never purged automatically.

Migrations are embedded sequential SQL files applied by `hm up` against
`schema_migrations`; no migration framework.

### Document model and chunker

A document is one retrievable parent. The rendered bead body, in order: header line
(title, status, type, priority, labels), description, acceptance criteria, notes,
comments (`comment:n`, author, date, text), dependency ids. Doc body is the file text;
verdict body is the note JSON rendered with findings; commit body is subject + body.

Children split at the boundaries in the Sources table. Any child over 1600 chars is
split further at paragraph, then sentence, boundaries; each following piece starts with
the last 200 chars of the previous one (overlap), so a stored child is at most 1600 +
200 chars plus a separator. Commits
have no children (the document is the chunk). Token limits are approximated as chars/4;
no tokenizer dependency.

Recall returns the parent `body` capped at 8000 chars. When the body exceeds the cap,
the returned text is the window around the matching child (child in the middle, cap
filled on both sides at paragraph boundaries) and the response marks `truncated: true`.

### Provenance (typed per kind)

```
bead    {rig, id, field, updated_at}          field ∈ description | acceptance | notes:<section> | comment:<n>
doc     {repo, path, heading, commit}         commit = repo HEAD at sync
verdict {rig, mr, reviewed_sha, finding_id}
commit  {repo, sha, paths[]}
```

The document's `provenance` carries the kind-level fields; each chunk's `provenance`
carries the child-level field (`field`, `heading`, `finding_id`). A hit reports both.

### Sync

`hm sync [--rig <name>] [--source beads|docs]`, per (source, rig):

- **beads**: `bd -C <root> list --json --limit 0 --status open,in_progress,blocked,deferred,closed`
  yields `(id, updated_at)` for every bead. Compare to the cursor's map; for each new or
  changed id run `bd -C <root> show <id> --json --include-comments`, render, hash, and
  upsert only if `content_hash` changed. Ids in the cursor but absent from the list get
  `deleted_at = now()`. Cursor = `{ids: {id: updated_at}, ran_at}`. Adding a comment
  bumps `updated_at` (verified 2026-09-11), so comments are captured by the same cursor.
  `<root>` is `~/gt/<rig>/mayor/rig` for rigs, the path itself for `extra_repos`.
- **docs**: walk the doc globs of each repo; identity `(repo, path)`; hash file content;
  upsert on change; tombstone on disappearance; `provenance.commit` = `git rev-parse HEAD`.
- After upserts, embed new/changed chunks for the configured model. A chunk whose embed
  call fails is stored without an embedding, logged, and counted as stale; the batch
  continues.

Sync never reads Dolt directly; it survives bd schema migrations because it speaks
only the `bd` CLI's JSON.

### Query path

`hm query <text> [--rig r]... [--kind k]... [--status s]... [--label l]... [--path p]...
[--type t]... [--priority n] [--since ts] [--until ts] [--limit 6] [--include-deleted] [--json]`

1. Filters compile to one SQL predicate over `documents.metadata` (AND-combined; each
   repeated flag is an OR within its field). `deleted_at is null` unless `--include-deleted`.
2. Embed the query with the configured model.
3. Vector top-30 (cosine, current model, filtered) and tsvector top-30
   (`websearch_to_tsquery('english', text)`, `ts_rank_cd`, filtered).
   *As built (2026-09-30): vector top-60 at `ef_search` 1000; full-text top-20 matching any
   word (`plainto_tsquery` with its ANDs turned to ORs, `ts_rank_cd` normalization 1), so
   websearch phrase and `-term` syntax is not supported. See README Baseline.*
4. Reciprocal rank fusion, k = 60; dedupe to one entry per document keeping the best child.
5. Rerank the fused parents (capped text) against the query with the configured reranker.
6. Drop hits whose rerank score is below `min_score` (default 0.05; config key
   `min_score`). Vector top-K has no distance cut, so without this an unrelated query
   still returns the nearest 30 chunks; the reranker is the judge of relevance and 0.0
   is its answer for "unrelated" (spike result). Return the top `--limit` as
   `[{rank, score, kind, rig, id, title, body, truncated, provenance, child_provenance}]`.

`hm related <bead-id>`: the query text is the bead's title + description; the bead
itself is excluded. Hits that are also 1-hop dependency neighbours are tagged
`via: "dep+semantic"`; other hits `"semantic"`; neighbours that did not score are appended
tagged `"dep"`.

`hm context --diff <patch-file|-> [--bead <id>] [--json]` (M2): query text is built from
touched paths, bead ids found in the branch name and commit messages, and finding titles
if the patch carries a prior verdict; returns the kind-tagged ranked mix (~6 parents).
This is om's call-site; om treats a non-zero exit as "no context" and reviews without it.

### Model seam

```go
type Embedder interface { Embed(ctx, texts []string) ([][]float32, error); Model() string; Dim() int }
type Reranker interface { Rerank(ctx, query string, docs []string) ([]float64, error); Model() string }
type Generator interface { Generate(ctx, prompt string) (string, error) }   // M3 (--answer)
```

Providers, selected by config name; nothing above the interface knows which is loaded:

- `ollama` — native Ollama at `ollama_url` (default `http://localhost:11434`). Embed via
  `/api/embed`; rerank by scoring a yes/no judgement per (query, doc) pair; generate via
  `/api/generate`. Default embed model `qwen3-embedding:0.6b` (1024-dim). Ollama rerank is
implemented but not the default (spike result below).
- `llamacpp` — rerank only, via `llama-server`'s `/v1/rerank`. The M1 default reranker
  (see the spike result below).
- `stub` — deterministic: hash-bucketed vectors, lexical-overlap rerank scores. Tests only.

Both runtimes run natively on the host (Metal GPU), never in compose. Embedding:
`brew install ollama`, `brew services start ollama`, `ollama pull qwen3-embedding:0.6b`.
Reranking: `brew install llama.cpp` and `llama-server --reranking` on the ggml-org GGUF
(exact commands in the hm repo's `docs/spikes/2026-09-rerank-runtime.md`). `hm up` and
`hm status` probe **both** URLs — `<embed.url>/api/tags` and `<rerank.url>/health` — and
report each as `ok` or `unreachable at <url>`; a query path whose reranker is down is
not healthy.

**Rerank spike (M1) — RESOLVED 2026-09-11 (the operator's Mac):** Ollama's library has no
`qwen3-reranker` tag and the only pullable GGUF yields a flat distribution under
`/api/generate` even with `logprobs`; a plain-LM GGUF under `llama-server --reranking`
scores 0.0 everywhere. **`llama-server --reranking` with `ggml-org/Qwen3-Reranker-0.6B-Q8_0-GGUF`**
(converted with the yes/no classifier head) passes 5/5 strict cases at 40-70 ms per
3-document batch on Metal. Default `rerank.provider` is `llamacpp` at
`http://localhost:8012`; `ollama` rerank stays implemented-but-unselected. Full record:
`docs/spikes/2026-09-rerank-runtime.md` in the hm repo. `qwen3-embedding:0.6b` via
Ollama verified 1024-dim. The interface does not change.

### Config

`~/.config/hm/config.json`, overridable by `HM_CONFIG`:

```json
{
  "database_url": "postgres://hm:hm@localhost:5433/hm",
  "town_root": "~/gt",
  "extra_repos": ["~/.claude"],
  "exclude_rigs": [],
  "doc_globs": ["docs/**/*.md", "CONTEXT.md"],
  "min_score": 0.05,
  "embed":  {"provider": "ollama", "model": "qwen3-embedding:0.6b", "url": "http://localhost:11434"},
  "rerank": {"provider": "llamacpp", "model": "qwen3-reranker-0.6b", "url": "http://localhost:8012"},
  "sync_interval": "15m"
}
```

### Lifecycle

`hm up`: pipes the embedded compose file to `docker compose -p hm -f - up -d --wait`
(image `pgvector/pgvector:pg17`, container `hm-postgres`, host port 5433, named volume
`hm-pgdata`, `pg_isready` healthcheck), applies pending migrations, probes both model
runtimes (embed and rerank URLs) and reports each.
`hm down`: `docker compose -p hm stop` — the volume is kept. The same compose file lives
at the repo root for use by hand. hm's lifecycle is independent of `gt up`.

`hm status [--json]`: database reachable; migration level; per (source, rig): last sync,
documents, tombstones, staleness (now − ran_at against `sync_interval`); chunk counts by
model with the stale-model count; whether the current model's index exists; embed and
rerank runtimes reachable. Exit 1 if the database is unreachable, either runtime is
unreachable, or any source is more than two intervals stale; else 0.

### CLI contract

Commands: `query`, `related`, `context` (M2), `sync`, `reindex`, `status`, `eval`, `up`,
`down`. Every command takes `--json`; human output is the default. Exit codes: 0 success
(an empty result is success), 2 execution error (unreachable database or provider, bad
flags, bd failure for every rig). Only `status` uses exit 1 (unhealthy/stale). A bd
failure for one rig logs, skips that rig, and continues; `status` shows it.

### Gastown integration

Ships in hm's repo as `contrib/gastown/plugins/hm-sync/{plugin.md,run.sh}` plus a
`deploy.sh` mirroring om's (manifest, `--check`, `--rig`). `plugin.md`: cooldown 15m,
timeout 10m, `notify_on_failure = true`, severity medium, labels
`plugin:hm-sync`, `category:knowledge`. `run.sh`: `hm status --json` (non-zero → exit
with the same code, 1 unhealthy/stale or 2 execution error, never start containers),
then `hm sync --json`. The plugin never runs `hm up`; the town
does not start containers on its own.

### CI

GitHub Actions on PR: `test` and `lint` on the self-hosted runner (Docker available for
testcontainers). om is added as an editorial check via `deploy.sh --rig hm --notify` and
`.om.json` once the rig exists.

## Testing Decisions

- **The seam is the CLI boundary.** Tests start a testcontainers Postgres, point config at
  `stub` providers, a fixture docs tree, and a fake `bd` shell script on `PATH` that emits
  canned `list`/`show --include-comments` JSON, then run real `hm sync`, `query`,
  `related`, `status`, `eval` and assert on JSON output and exit codes. No model calls.
- Unit tests below the seam only for the chunker (golden files per kind) and RRF.
- The suite is Docker-backed and runs under the town container slot (third such suite;
  input to claude-41j arbitration). The M1 test bead says so.
- `hm eval`: `eval/golden.jsonl`, lines `{"query": …, "expected": ["<id>", …], "filters": {…}}`,
  ~20 hand-written entries at M1; prints per-query hit/miss and mean recall@6; no
  threshold; exit 0.

## Out of Scope

- Session transcripts as a source (a separate, later, distilled pipeline).
- A UI; a public Go API; API-key model providers.
- Model evaluation and fine-tuning (waits for accumulated history).
- Implicit filter inference from natural-language queries.
- Automatic purging of tombstones or stale-model chunks.
- Starting containers from the town (plugin is check-and-sync only).

## Further Notes

Milestones, each independently shippable:

- **M1 — recall**: beads + docs sources; `sync`, `reindex`, `query`, `related`, `status`,
  `eval`, `up`, `down`; Ollama embed + llama-server reranker (spike resolved); hm-sync plugin +
  `deploy.sh`; CI on the self-hosted runner; ADR 0001 and `CONTEXT.md` seeded.
- **M2 — reviewer memory**: verdict (`refs/notes/om` + receipt beads) and commit sources;
  `hm context --diff`; om's call-site wired behind config. *(Revised 2026-09-29: receipts are not ingested, hm never fetches; see `docs/specs/2026-09-29-history-man-m2-plan.md` §Decisions.)*
- **M3 — surfaces**: MCP server as a thin wrapper over the CLI; `--answer` synthesis
  through `Generator` with citations.

Glossary (seed for `CONTEXT.md`): Source (a system hm ingests: beads, docs, verdicts,
commits); Document (one retrievable parent unit from a source); Child (a chunk of a
document that is embedded and matched); Provenance (the typed reference from a hit back to
its origin); Recall (a ranked list of parents with provenance for a query); Sync
(incremental ingestion by cursor + hash); Tombstone (a document whose source no longer
exists, retained); Kind (bead | doc | verdict | commit).

## Appendix A — ADR 0001: pgvector in Postgres over SQLite + sqlite-vec

Seeded into the hm repo as `docs/adr/0001-pgvector-over-sqlite.md` at creation.

**Status**: accepted, 2026-09-07 (the operator), recorded 2026-09-11.

**Context.** The research notes (`docs/research/agentcore-kb.md`) recommend one SQLite
file with FTS5 and sqlite-vec: a single-user corpus of 10⁴–10⁶ chunks fits in-process,
and beads then lived in SQLite. Since then beads moved to Dolt, the KB gained three
concurrent callers (the 15-minute sync plugin, om mid-review, the operator's CLI), and
the Go toolchain here already fights cgo (ICU flags, SDK breaks) — sqlite-vec needs cgo
or a loadable-extension path.

**Decision.** Store everything in Postgres with the pgvector extension, run as one Docker
container that hm owns (`hm up`/`hm down`). Keyword search is Postgres `tsvector`;
vector search is pgvector HNSW; both filter on the same `jsonb` metadata in one query
plan.

**Consequences.** Gains: concurrent readers and writers without SQLite's single-writer
lock; mature full-text ranking and stemming; vector + metadata + FTS in one SQL plan; a
pure-Go driver (`pgx`), no cgo; a testcontainers harness that is the same engine as
production. Costs: a container must be running for every `hm` command; the test suite
is Docker-backed and occupies the town container slot; ~200 MB idle memory; a data volume
to back up instead of one copyable file. Reversal would rewrite the store package, the
migrations, the FTS query layer, and the test harness — a storage-layer rewrite, not a
config change.
