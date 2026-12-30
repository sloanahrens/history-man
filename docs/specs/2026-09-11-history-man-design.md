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

A command-line retrieval service over one Postgres database. How a sync and a query work is
in [docs/architecture.md](../architecture.md). The CLI is the contract; om, the sync plugin
and a later MCP server are callers. Never a public Go API.

## Decisions

**One Postgres with pgvector.** Vector, keyword and metadata filters run in one query plan;
several callers (the sync plugin, om mid-review, a person) use it at once; the driver is
pure Go (no cgo). The cost is a container that must be running for every command
(`hm up`, `hm down`). Full reasoning: ADR 0001.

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
one finding). Sizes are bytes, with about four bytes to a token and no tokenizer
dependency (`internal/chunk`); the split sizes and windowing are in
[docs/architecture.md](../architecture.md).

**Provenance is typed per kind** and a hit reports both levels: the document's (rig and
bead id; repo and path; rig, merge request and reviewed sha; repo and commit) and the
child's (field, heading or finding id). Results are verifiable, not just ranked.

**Query path.** Filters compile to one SQL predicate over the document metadata; the search,
fusion and reranking steps are in [docs/architecture.md](../architecture.md). The rank
fusion keeps the best child per document, and only the top 30 fused documents reach the
reranker with passages capped at 800 characters: that cap held recall and cut median
latency from 1.67 s to 1.08 s, because reranking is nearly all of a query's GPU time.
Full-text search takes only 20 candidates because any word may match, so a longer tail is
noise. Hits under `min_score` (default 0.05) are dropped because the reranker's 0.0 means
unrelated and a vector search has no distance cut of its own. The numbers come from
`hm eval` sweeps against the golden file; the measurements are in the comments of
`internal/query/query.go`.

**`hm related` and `hm context`.** Both compose `query`; their inputs, tags and output are
in the [command table](../README.md#commands). `hm related <bead>` queries with the bead's
title and description, excludes the bead and tags each hit `semantic`, `dep` or both.
`hm context --diff` pins the beads the change names (`ref`), adds verdicts and commits on
touched paths (`path`) and semantic matches, and excludes verdicts with the reviewed diff's
patch id, because a re-roll is an independent measurement. om treats a non-zero exit as
"no context" and reviews without it, so history can only help a review.

**Models are configuration.** `Embedder`, `Reranker` and `Generator` interfaces sit under
every caller (`internal/provider`), chosen by config name; a deterministic `stub` serves
tests; the providers and their settings are in [docs/architecture.md](../architecture.md)
and the [README](../README.md#install). Embedding uses the Ollama Qwen3 4B model with its
query instruction prefixed to queries only, which lifted recall@6 from 0.890 to 0.940 on
the golden file. The default reranker is hosted (`jev`) with the local `llama-server`
reranker as fallback when jev cannot answer, so a query posts the query text and up to 30
passages off the machine unless a `rerank` block names `llamacpp`. The local reranker is
`llama-server`, not Ollama, because Ollama had no usable reranker when the spike ran. The
`Generator` interface exists for a later `--answer`; MCP and `--answer` are not built.

**Parallel use (October 2026).** One query held the GPU for about a second and concurrent
queries serialized behind it; the town now has many callers and shares one GPU, so:

- Every `query`, `related` and `context` call has a deadline (`--deadline`; default 8 s for
  `query` and `related`, 20 s for `context`, under om's 30 s kill). `hm eval` has none and
  never degrades, because a measurement must be comparable.
- Missing the deadline degrades rather than fails: a call that cannot get a GPU slot, or
  whose rerank outruns it, answers in fused order with `reranked: false` (text output:
  `(unreranked: busy)`); but a reranker that is down or returns the wrong number of scores
  is an error (exit 2), never a degraded answer, so a failed reranker is not hidden behind
  a plausible result. If the deadline passes during the query embed there is nothing to
  return: exit 3 (busy). Hits carry `reranked` and `synthetic` (a pinned `ref` in
  `context`, a `dep` neighbour in `related`), so a degraded hit and a synthetic one can be
  told apart. The deadline, degrade and busy paths are in the [README](../README.md#commands).
- The GPU gate (`internal/gate`) is a set of Postgres session advisory locks, `gate.slots`
  wide (default 2, matching `llama-server -np 2`), because a dead process frees its slot
  with nothing to clean up and there is no new service. Interactive callers (rerank) take
  slots first; batch callers (sync and reindex embeds) wait while any interactive caller
  waits, so under sustained query load a sync starves on purpose and the cost shows as
  staleness. The query embed (about 100 ms) is not gated, so the degraded path never waits
  for a slot; `gate.slots = 0` disables the gate.
- Sync embeds 16 chunks per batch so batch work holds the GPU in short stretches.
- Staleness is loud: `hm status` exits 1 when a source's last good sync is over twice
  `sync_interval` old, or when a chunk has had no vector for over 30 minutes, and the sync
  plugin notifies when status is unhealthy on two consecutive runs
  ([plugin.md](../../contrib/gastown/plugins/hm-sync/plugin.md)).
- `query_log` (migration 0003) records one row per call (command, caller, outcome and stage
  timings) so load can be measured; logging is best-effort and never changes output or
  exit code. `hm status` summarizes the last hour and sync purges rows older than 30 days.

**CLI contract.** The commands, flags and output shapes are in the
[README](../README.md#commands); every command takes `--json`. Exit 0 is success (an empty
result is success), 2 an execution error (bad flags or config, unreachable database or
provider, a failed reranker), 3 busy. Only `status` uses 1 (unhealthy or stale), and an
unreachable database is a health answer there. Busy is kept apart from error so a caller can
tell a deadline from a failure. A bd failure for one rig logs, skips that rig and continues.

**Gastown integration.** The `hm-sync` plugin ships in `contrib/gastown/plugins/hm-sync`
(see [plugin.md](../../contrib/gastown/plugins/hm-sync/plugin.md)): cooldown 60 minutes,
timeout 10 minutes, `notify_on_failure`. `run.sh` runs `hm sync` then `hm status`, and
never runs `hm up`: the town does not start containers on its own.

## Testing decisions

The seam is the CLI boundary: end-to-end tests run the real `hm sync`, `query`, `related`,
`context`, `status` and `eval` commands against a Postgres container with `stub` providers,
fixture trees and a fake `bd`, and assert on JSON output and exit codes. No model calls,
ever. Below that seam each package unit-tests its own logic in-process at the lowest seam
that can observe it, so a package's rules are tested where they live rather than only
through the CLI; tests that need the database use the container Postgres. The suite runs
under the town container slot. `hm eval` reports recall@k for query and change cases against
`eval/golden.jsonl` and sets no threshold, because the number is what is tracked.

## Out of scope

Session transcripts as a source; a UI; API-key model providers; model fine-tuning; inferring
filters from natural language; purging tombstones or stale-model chunks automatically;
starting containers from the town; result caching (revisit with `query_log` data); a faster
reranker runtime.
