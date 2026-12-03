# history-man (hm): design decisions

This file records what was decided and why. How the code works today is in
[docs/architecture.md](../architecture.md); the storage choice is in
[ADR 0001](../adr/0001-pgvector-over-sqlite.md); the reranker choice is in
[the runtime spike](../spikes/2026-09-rerank-runtime.md). The first design (September
2026) and the two later rounds, reviewer memory (M2) and parallel use, are folded in here.
The old milestone plans are deleted: the work they describe has shipped.

## Problem

Work history accrues in beads across every rig, in docs, in om's review verdicts and in
commit messages. The only way back into it was `bd search`: linear, per-rig, substring.
A reviewer asking whether a change repeats a mistake, a planner asking whether the town has
hit this before, and a person recalling last week's decision all need semantic recall over
the whole town, with a pointer back to the source. The value compounds only if ingestion
starts before the history is large.

## What hm is

A command-line retrieval service. `hm sync` reads each source through that source's own tool
(`bd`, the filesystem, `git`), renders documents, splits them into children, embeds the
children and stores everything in one Postgres database. `hm query` filters on metadata in
SQL, runs vector and keyword search, fuses the lists, reranks with a cross-encoder and
returns whole documents with typed provenance. The CLI is the contract; om, the sync plugin
and a later MCP server are callers. Never a public Go API.

## Decisions

**One Postgres with pgvector.** Vector, keyword and metadata filters run in one query plan;
several callers (the sync plugin, om mid-review, a person) use it at once; the driver is
pure Go (no cgo). The cost is a container that must be running for every command
(`hm up`, `hm down`; compose image `pgvector/pgvector:pg17`, host port 5433, named volume
that `hm down` keeps). Full reasoning: ADR 0001.

**Sources and identity.** Four kinds, each with a stable identity so a sync can upsert and
tombstone:

| Kind | Origin | Identity |
|---|---|---|
| `bead` | `bd`, per rig | `(rig, id)` |
| `doc` | doc globs of each repo (`docs/**/*.md`, `CONTEXT.md`) | `(repo, path)` |
| `verdict` | om verdicts: git notes in `<town>/<rig>/.repo.git`, plus the MERGE REJECTION and LANDING RECORD blocks in work-bead notes | rig, merge request, reviewed sha |
| `commit` | `git log` per repo, no merges | `(repo, sha)` |

Excluded: mail, wisps, raw events, diffs, session transcripts. Beads are read only through
the `bd` CLI's JSON, never Dolt, so a sync survives bd schema changes. A record the source
stops listing becomes a tombstone and stays queryable (`--include-deleted`): the knowledge
base remembers what the town forgot. Tombstones and chunks for a retired model are never
purged automatically.

**Verdicts and commits never fetch.** hm reads git data already on disk and never runs
`git fetch` or writes to a rig clone. Notes come from the rig's shared `.repo.git` because
`mayor/rig` fetches only `refs/heads/main`, so its notes are stale. Commits come from
`origin/HEAD`, then `origin/main`, so a rig clone that lags its remote shows a lagging
history; `hm status` warns when a ref stops advancing. Receipt beads were rejected as a
verdict source: they carry labels, not findings. Merge commits, `land:` commits, WIP
checkpoints and `.beads`-only commits are skipped as noise.

**Children and sizes.** A child is a natural unit (a bead field or comment, a doc heading,
one finding). One over 1,600 bytes splits at paragraphs, then sentences, with a 200-byte
overlap. A hit returns the whole document capped at 8,000 bytes, windowed around the
matched child. Sizes are bytes, with about four bytes to a token and no tokenizer
dependency (`internal/chunk`).

**Provenance is typed per kind** and a hit reports both levels: the document's (rig and
bead id; repo and path; rig, merge request and reviewed sha; repo and commit) and the
child's (field, heading or finding id). Results are verifiable, not just ranked.

**Query path.** Filters compile to one SQL predicate over the document metadata.
Retrieval takes the vector top 60 and the full-text top 20 (any word may match, so a longer
tail is noise), fuses them by reciprocal rank (k = 60) keeping the best child per document,
reranks the top 30 fused documents with passages capped at 800 characters, blends retrieval
agreement into the final order, and drops hits scoring under `min_score` (default 0.05; the
reranker's 0.0 means unrelated, and a vector search has no distance cut of its own). The
numbers come from `hm eval` sweeps against the golden file; the measurements are in the
comments of `internal/query/query.go`. The rerank cap (top 30 at 800 characters instead of
the whole pool at 2,400) held recall and cut median latency from 1.67 s to 1.08 s, because
reranking is nearly all of a query's GPU time.

**`hm related <bead>`** queries with the bead's title and description, excludes the bead and
tags each hit `semantic`, `dep` or both. **`hm context --diff`** builds its query from the
touched paths, bead ids in the branch name and messages, and prior finding titles, pins the
beads the change names (`ref`), adds verdicts and commits on touched paths (`path`) and
semantic matches, and returns about six kind-tagged documents. Verdicts with the reviewed
diff's patch id are excluded, because a re-roll is an independent measurement. om treats a
non-zero exit as "no context" and reviews without it, so history can only help a review.

**Models are configuration.** `Embedder`, `Reranker` and `Generator` interfaces sit under
every caller (`internal/provider`); a provider is chosen by config name; a deterministic
`stub` serves tests. Embedding runs on Ollama (`qwen3-embedding:4b-q8_0`, 2,560 dimensions,
with the model's query instruction prefixed to queries only, which lifted recall@6 from 0.890
to 0.940 on the golden file). The default reranker is hosted: `jev`, with the local
`llama-server` reranker as fallback when jev cannot answer. Hosted means every query posts
the query text and up to 30 passages off the machine; a `rerank` block naming `llamacpp`
keeps everything local. The local reranker is `llama-server`, not Ollama, because Ollama had no usable reranker
when the spike ran. The `Generator` interface exists for a later `--answer`; MCP and `--answer` are not
built.

**Parallel use (October 2026).** One query held the GPU for about a second and concurrent
queries serialized behind it. The town now has many callers, so:

- Every `query`, `related` and `context` call has a deadline (`--deadline`; default 8 s for
  `query` and `related`, 20 s for `context`, under om's 30 s kill). `hm eval` has none and
  never degrades.
- A call that cannot get a GPU slot before its deadline, or whose rerank outruns it, answers
  in fused order with `reranked: false` (text output: `(unreranked: busy)`). A reranker that
  is down or returns the wrong number of scores is an error (exit 2), never a degraded
  answer, so a failed reranker is not hidden behind a plausible result. If the deadline
  passes during the query embed there is nothing to return: exit 3 (busy).
- Hits carry `reranked` and `synthetic` (a hit placed without scoring: a pinned ref in
  `context`, a `dep` neighbour in `related`), so a degraded hit and a synthetic one can be
  told apart.
- The GPU gate (`internal/gate`) is a set of Postgres session advisory locks, `gate.slots`
  wide (default 2, matching `llama-server -np 2`). A dead process frees its slot with nothing
  to clean up, and there is no new service. Interactive callers (rerank) take slots first;
  batch callers (sync and reindex embeds) wait while any interactive caller waits, so under
  sustained query load a sync starves on purpose and the cost shows as staleness. The query
  embed (about 100 ms) is not gated, so the degraded path never waits for a slot.
  `gate.slots = 0` disables the gate.
- Sync embeds 16 chunks per batch so batch work holds the GPU in short stretches.
- Staleness is loud: `hm status` exits 1 when a source's last good sync is over twice
  `sync_interval` old, or when a chunk has had no vector for over 30 minutes; the sync plugin
  notifies when status is unhealthy on two consecutive runs.
- `query_log` (migration 0003) records one row per call: command, caller (`--caller` or
  `HM_CALLER`), outcome (`full`, `degraded`, `busy`, `error`) and stage timings. Logging is
  best-effort and never changes output or exit code; sync purges rows older than 30 days;
  `hm status` summarizes the last hour.

**CLI contract.** Commands: `query`, `related`, `context`, `sync`, `reindex`, `status`,
`eval`, `up`, `down`, `version`. Every command takes `--json`. Exit 0 is success (an empty
result is success), 2 an execution error (bad flags or config, unreachable database or
provider, a failed reranker), 3 busy. Only `status` uses 1 (unhealthy or stale), and an
unreachable database is a health answer there. A bd failure for one rig logs, skips that rig
and continues.

**Gastown integration.** The `hm-sync` plugin ships in `contrib/gastown/plugins/hm-sync`:
cooldown 15 minutes, timeout 10 minutes, `notify_on_failure`. It checks `hm status`, then
runs `hm sync`, and never runs `hm up`: the town does not start containers on its own.

## Testing decisions

The seam is the CLI boundary: tests run real `hm sync`, `query`, `related`, `status` and
`eval` against a Postgres container with `stub` providers, a fixture docs tree and a fake
`bd`, and assert on JSON output and exit codes. No model calls, ever. Unit tests sit below
the seam only for the chunker (golden files per kind), rank fusion and the gate. The suite
is container-backed, so it runs under the town container slot. `hm eval` runs
`eval/golden.jsonl`, reports per-query hit or miss and recall@k for query cases and change
cases, and sets no threshold.

## Out of scope

Session transcripts as a source; a UI; API-key model providers; model fine-tuning; inferring
filters from natural language; purging tombstones or stale-model chunks automatically;
starting containers from the town; result caching (revisit with `query_log` data); a faster
reranker runtime.
