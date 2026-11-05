# hm under parallel use — design

Date: 2026-10-01. Status: approved design, pending implementation plan.

## Problem

One `hm query` takes ~1.5 s and holds the GPU near 95 % for that time. Concurrent queries
serialize on the GPU: 1, 4 and 8 at once take 1.9 s, 5.3 s and 9.7 s of wall time. `hm sync`
embeds new chunks through the same GPU and pins it at ~98 % while it does; a full reindex
does so for about an hour. The town is about to have many concurrent callers (om reviews,
polecats, crew, operators), so hm must stay fast and predictable under a burst, and batch
work must not starve interactive calls.

## Measurements (2026-10-01, M2 Ultra, 128 GB)

- Stage trace of one query: embed ~100 ms (Ollama, qwen3-embedding:4b-q8_0), vector search
  ~35 ms, full-text ~45 ms, load ~6 ms, rerank 750–1000 ms. The reranker is the cost.
- Reranker throughput tops out at ~9.5k tokens/s (llama.cpp b10809, Qwen3-Reranker-0.6B
  Q8_0); `-fa`, smaller `-ub` and `-np 1` give nothing or worse. Rerank time is roughly
  linear in passages × passage length.
- Sweep of rerank pool size × passage cap over the golden file (97 query cases, 11 change
  cases): reranking the top 30 of the fused pool with passages capped at 800 chars scores
  query recall 0.887 (from 0.876) and change recall 0.636 (unchanged). A pool of 20 drops
  two query cases. Interleaved median latency 1.67 s → 1.08 s.
- At the new settings a query is ~6.6k rerank tokens: ~0.7 s alone, ~1.4 queries/s for the
  whole machine. Cheaper queries alone do not fit 10–15 concurrent callers in 5 s.

## Goals

- 10–15 concurrent calls at peak; p95 ≤ 5 s for an agent's `hm query`; om's `hm context`
  answers inside om's 30 s timeout.
- Recall: query recall drops by at most 0.01 and change recall not at all on the full path.
  The degraded path may cost ~0.02.
- Interactive calls win over sync and reindex. Data is never more than 30 minutes stale
  without `hm status` saying so.
- No new long-running service: coordinate through Postgres, which every call already uses.

Out of scope: a faster reranker runtime (e.g. MLX), result caching (revisit with
`query_log` data), wiring hm into polecats.

## Design

### 1. Data flow and deadlines

Every `hm query`, `hm related` and `hm context` call has a deadline: `--deadline <duration>`,
default 5 s for `query` and `related`, 20 s for `context` (under om's 30 s kill). `hm eval`
has no deadline and never degrades.

The pipeline in `query.Query`:

1. Embed the query (Ollama), bounded by the deadline, not gated. If the deadline expires
   during the embed the call exits 3 (busy): without a vector there is nothing worth
   returning. Any other embed failure (Ollama down) stays exit 2, as today.
2. Vector top 60 and full-text top 20, fused by RRF (one chunk per document). Unchanged.
3. Cut to the top `RerankCandidates = 30` of the fused pool; load those hits; build rerank
   passages capped at `RerankMaxChars = 800`.
4. Acquire a GPU gate slot (§2) with a budget of
   `deadline − expected rerank time − 200 ms`, where the expected rerank time is the p50 of
   `rerank_ms` over the last 50 full-path rows of `query_log` (§4), 1000 ms with fewer than
   10 rows.
   - Slot acquired: rerank, release, blend and cut as today. Hits carry `reranked: true`.
   - Budget exhausted: degraded result. Hits ordered by fused score and cut to the limit;
     `score` is the fused score; `MinScore` does not apply (it is a reranker threshold).
     Hits carry `reranked: false`.
5. A rerank that **outruns the deadline** after acquiring a slot falls back to the degraded
   result when the call has a deadline (every CLI call except `hm eval`); without one, it
   stays an error, so measurements never degrade silently. The slot is always released
   (deferred). A rerank that **fails** (the provider is down or returns the wrong number of
   scores) is an error, exit 2, deadline or not: only GPU contention degrades, so a reranker
   that is down is never hidden behind a plausible-looking unreranked answer, and
   `query_log` keeps `outcome=error` for it, distinct from benign `degraded` contention.
   (Amended 2026-10-04: the first cut degraded on any rerank error under a deadline, which
   swallowed provider failures.)

Interface changes:

- Each hit in `--json` output gains `"reranked": bool` (true only when the cross-encoder
  scored it) and `"synthetic": bool` (true for a hit placed without scoring — a pinned
  ref/mr in `hm context`, a `dep` neighbour in `hm related`). The two together tell a
  degraded hit (`false`/`false`) from a synthetic one (`false`/`true`), which `reranked`
  alone could not. The output stays a bare array, so existing consumers (om's `histctx`)
  keep parsing it.
- Text output marks a degraded answer `(unreranked: busy)` on its header line.
- Exit codes: 0 ok (full or degraded), 2 usage/config, 3 busy (new).

om needs no change to stay correct: a non-zero exit already means "review without history".

### 2. The GPU gate

New package `internal/gate`:

```go
type Kind int // Interactive (query/context reranks) or Batch (sync/reindex embeds)

type Gate interface {
	// Acquire waits for a slot until by. ok=false means the budget ran out.
	// release must be called exactly once when ok is true.
	Acquire(ctx context.Context, kind Kind, by time.Time) (release func(), ok bool, err error)
}
```

`gate.PG` implements it with Postgres session advisory locks:

- Each `Acquire` holds one pooled connection until `release`. Advisory locks belong to the
  session, so a dead process or connection frees its slot with nothing to clean up.
- Keys use one lock class (`hm-gpu`, an int32 constant): slots `0..N-1` and a separate
  `waiting` key. `N = gate.slots` in config, default 2.
- Interactive: take `pg_advisory_lock_shared(waiting)` (a query is waiting); loop over the
  slots with `pg_try_advisory_lock`, sleeping 20 ms between rounds, until a slot is taken,
  `by` passes or ctx ends; always release the `waiting` share before returning.
- Batch: loop — `pg_try_advisory_lock(waiting)` exclusive succeeds only when no query
  holds the share; release it at once and try the slots; on either failure sleep 250 ms.
  Batch has no fairness guarantee: under sustained query traffic it waits, by design, and
  that shows up as staleness (§3).
- `release` unlocks the slot and returns the connection to the pool.
- `gate.slots = 0` disables the gate (`Acquire` always succeeds at once): an escape hatch,
  and what unit tests without Postgres use.

The query embedding is not gated: it is ~100 ms, and gating it would make the degraded path
wait for a slot too, which defeats it.

`llama-server -np` drops from 4 to 2 in `contrib/launchd/com.hm.rerank.plist` and the
Makefile, matching the slots: extra server slots only contend for the same GPU.

### 3. Sync and reindex yield; staleness is loud

- `embedPending` embeds 16 chunks per batch (was 32), so batch work holds the GPU in short
  stretches.
- Each batch acquires the gate as Batch with `by` = the sync's budget end (`--budget`; the
  plugin passes 8 m). `reindex` uses its context deadline, or none by hand. Out of budget:
  stop embedding and return as the budget path does today. Unembedded chunks stay pending
  and the next run embeds them; cursors are untouched. Fetch and upsert do not use the GPU
  and are not gated.
- `hm status` already exits 1 when a configured source's last successful sync is older than
  twice `sync_interval` (2 × 15 min = 30 min). New: it also exits 1 when the oldest chunk
  with no vector for the current model is older than 30 minutes, and reports that age
  (`oldest_unembedded_age`). Chunks gain `created_at timestamptz not null default now()`
  in migration 0003 to measure it.
- The `hm-sync` plugin keeps exiting with sync's code. `run.sh` additionally records whether
  status was stale in a marker file in its own state directory, and sets the failure notify
  when status is stale on two consecutive runs.
- A full reindex is an operator action, documented as off-hours. It is gated as Batch, so a
  daytime reindex still yields to queries; it just takes longer.

### 4. query_log and status

Migration `0003_query_log.sql`:

```sql
create table query_log (
  id bigserial primary key,
  at timestamptz not null default now(),
  command text not null,           -- query | context | related
  caller text not null default '', -- --caller or HM_CALLER, e.g. om, polecat, crew
  query text not null,             -- query text; context: first 500 chars of the built query
  outcome text not null,           -- full | degraded | busy | error
  gate_wait_ms int, embed_ms int, search_ms int, rerank_ms int, total_ms int,
  hits int
);
create index on query_log (at);
alter table chunks add column created_at timestamptz not null default now();
```

- `query`, `related` and `context` write one row after answering. Logging is best-effort: a
  failed insert warns on stderr and changes neither output nor exit code. `hm eval` does not
  log.
- `hm sync` deletes rows older than 30 days at the end of each run.
- `hm status` adds one line (and the same fields under `--json`):
  `queries (1h): 42   p50 1.1s  p95 3.8s   degraded 7%   busy 0   by caller: om 12, polecat 30`.

### 5. Testing and acceptance

Test-first at the existing seams:

- `internal/gate` (testcontainers Postgres via `testdb`): two holders fill two slots and a
  third Interactive acquire returns ok=false at `by`; Batch waits while an Interactive
  waiter exists and proceeds after; killing a holder's connection frees its slot; a
  cancelled ctx returns promptly; `slots = 0` always grants.
- `internal/query`: the top-30 cut and 800-char passages, through a recording stub
  reranker; a gate that never grants gives `reranked:false`, fused order and no `MinScore`
  cut; a rerank error after acquiring falls back to degraded and still releases (counting
  fake gate); an embed timeout returns the busy error.
- CLI: `--deadline` parsing; exit 3 on busy; `reranked` in JSON; a `query_log` row with the
  right outcome; a failed log insert does not change the exit code.
- Sync: 16-chunk batches; batches gated; an exhausted gate budget stops cleanly with chunks
  left pending; the 30-day `query_log` purge.
- Status: stale exit 1 at 30 minutes, the unembedded-age rule, the query-stats line.
- Plugin: `run_test.sh` covers stale-twice-then-notify.

Acceptance on the live machine with no sync running, numbers recorded in the README:

- `hm eval`: query recall ≥ 0.876 and change recall ≥ 0.636 (the sweep predicts 0.887 /
  0.636).
- Load test: 12 concurrent `hm query` calls over golden queries with default deadlines,
  three rounds: p95 wall ≤ 5 s, zero busy, degraded rate reported; single-query median
  ≤ 1.2 s.
- During a 12-way burst a concurrent `hm sync` embeds nothing until the burst ends, as
  `query_log` and the sync report show.

## Rollout

Each step lands on its own, with `make lint`, the gated test suite and om review:

1. Defaults: rerank the top 30, passages capped at 800 chars.
2. `query_log`, the status line, the purge.
3. The gate; gated rerank; `--deadline`; degraded results; exit 3.
4. Gated sync and reindex embeds; 16-chunk batches; loud staleness and the plugin check.
5. `-np 2` in the plist and Makefile; reload `com.hm.rerank`.
6. Load test; README numbers.
7. With the operator's approval: om sets `HM_CALLER=om`, and the `history_man` block is enabled in
   om's operator config.
