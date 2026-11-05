# hm under parallel use — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Keep `hm query`/`context`/`related` fast and predictable with 10–15 concurrent callers, and stop sync and reindex from starving them.

**Architecture:** Cheaper reranks (top 30 of the fused pool, 800-char passages); a Postgres advisory-lock GPU gate (2 slots) in front of reranks and sync/reindex embed batches, with interactive callers taking priority; per-call deadlines that degrade to an unreranked answer (or exit 3) instead of queueing; a `query_log` table that measures it all and feeds `hm status`.

**Tech Stack:** Go, pgx/pgxpool, Postgres 17 + pgvector, testcontainers (via `internal/store/testdb`), llama.cpp `llama-server` (reranker), Ollama (embedder), bash (gastown plugin).

**Spec:** `docs/plans/2026-10-01-hm-parallel-design.md`

## Global Constraints

- Every task lands on its own branch off `origin/main`: `make lint`, then `gt slot run --role hm/crew/operator -- make test` (Docker-backed tests run only under the slot gate), then `om review --base origin/main`, fix findings, fast-forward `main`, push, `git ls-remote` verify, `make install`.
- No attribution trailers (`Co-Authored-By` etc.) in commits; check `git log origin/main..HEAD --format=%B` before pushing.
- Never `git stash` (the `.git` is shared with other sessions).
- Database tests use `testdb.New(t)` (fresh migrated database) / `testdb.DSN(t)`; seeded query tests use `testdb.Seed` and `testdb.SeedEmbedder()`.
- Recall budget: `hm eval` query recall must not fall below 0.876 and change recall not below 0.636.
- Deadlines: `hm query` and `hm related` default 5 s; `hm context` default 20 s; `hm eval` has none and never degrades.
- Exit codes: 0 ok (full or degraded), 1 `hm status` unhealthy, 2 usage/config/runtime, 3 busy (new).
- The JSON hit array stays a bare array; each hit gains `"reranked": bool`.
- `gate.slots` default 2; 0 disables the gate.

---

### Task 1: Cheaper reranks — top 30, 800-char passages

**Files:**
- Modify: `internal/query/query.go` (constants block; `rerankAndCut`)
- Test: `internal/query/query_test.go`

**Interfaces:**
- Produces: `query.RerankCandidates = 30`, `query.RerankMaxChars = 800` (was 2400).

- [ ] **Step 1: Write the failing test** — append to `internal/query/query_test.go`:

```go
// The reranker reads at most RerankCandidates passages of at most
// RerankMaxChars each: rerank time is linear in both (2026-10-01 sweep).
func TestRerankerReadsTopCandidatesOnly(t *testing.T) {
	d := deps(t)
	rec := &recordingReranker{}
	d.Reranker = rec
	if _, err := Query(context.Background(), d, "dolt server hang witness lock", model.Filter{}, 6); err != nil {
		t.Fatal(err)
	}
	if len(rec.docs) == 0 || len(rec.docs) > RerankCandidates {
		t.Fatalf("reranked %d passages, want 1..%d", len(rec.docs), RerankCandidates)
	}
	for _, p := range rec.docs {
		if n := utf8.RuneCountInString(p); n > RerankMaxChars {
			t.Fatalf("passage of %d runes over %d", n, RerankMaxChars)
		}
	}
	if RerankCandidates != 30 || RerankMaxChars != 800 {
		t.Fatalf("defaults %d/%d, want 30/800", RerankCandidates, RerankMaxChars)
	}
}
```

- [ ] **Step 2: Run it to verify it fails**

Run: `gt slot run --role hm/crew/operator -- go test ./internal/query -run TestRerankerReadsTopCandidatesOnly -count=1`
Expected: build failure `undefined: RerankCandidates`.

- [ ] **Step 3: Implement** — in the `const (...)` block of `internal/query/query.go`, replace the `RerankMaxChars` entry and add `RerankCandidates`:

```go
	// RerankCandidates is how many of the fused pool the reranker scores,
	// best fused first. Rerank time is linear in passages x length and is
	// nearly all of a query's GPU time. hm eval (97 query / 11 change cases,
	// 2026-10-01): top 30 at 800 chars scored 0.887 / 0.636 against 0.876 /
	// 0.636 for the whole pool at 2400; top 20 lost two query cases.
	RerankCandidates = 30
	// RerankMaxChars caps what the reranker reads per hit (title + child).
	// 800 held recall in the same sweep and cut median latency 1.67s -> 1.08s.
	RerankMaxChars = 800
```

and in `Query`, right after fusing and the empty-pool check, before the ids for `LoadHits` are built (so only reranked candidates are loaded):

```go
	if len(fused) > RerankCandidates {
		fused = fused[:RerankCandidates]
	}
```

- [ ] **Step 4: Run the package tests**

Run: `gt slot run --role hm/crew/operator -- go test ./internal/query -count=1`
Expected: PASS (all, including `TestRerankerReadsTitledPassages`).

- [ ] **Step 5: Measure** — `go build -o bin/hm ./cmd/hm && ./bin/hm eval` (reranker up, no sync running). Expected: query recall ≥ 0.876, change ≥ 0.636. Record the numbers in the commit message.

- [ ] **Step 6: Commit and land**

```bash
git add internal/query/query.go internal/query/query_test.go
git commit -m "query: rerank the top 30 fused candidates at 800 chars (eval <q> / <c>)"
```
Then the landing sequence in Global Constraints.

---

### Task 2: query_log — timings for every interactive call

**Files:**
- Create: `internal/store/migrations/0003_query_log.sql`, `internal/store/querylog.go`, `internal/store/querylog_test.go`
- Create: `internal/query/trace.go`
- Modify: `internal/query/query.go` (`Deps.Trace`; record stage times in `Query`/`rerankAndCut`)
- Modify: `internal/cli/cmd_query.go`, `internal/cli/cmd_context.go`, `internal/cli/cmd_related.go` (`--caller`, write a row)
- Create: `internal/cli/querylog.go` (shared helper)
- Modify: `internal/cli/cmd_sync.go` (purge rows older than 30 days)
- Modify: `internal/status/status.go`, `internal/cli/cmd_status.go` (queries line)
- Test: `internal/cli/cli_query_test.go`, `internal/status/status_test.go`

**Interfaces:**
- Produces:
  - `store.QueryLogRow{Command, Caller, Query, Outcome string; GateWait, Embed, Search, Rerank, Total time.Duration; Hits int}`
  - `(*store.Store).LogQuery(ctx, store.QueryLogRow) error`
  - `(*store.Store).QueryStats(ctx, since time.Time) (store.QueryStats, error)`; `store.QueryStats{N, Degraded, Busy int; P50, P95 time.Duration; ByCaller map[string]int}`
  - `(*store.Store).RerankP50(ctx, last int) (time.Duration, int, error)` — p50 of `rerank_ms` over the last `last` `full` rows, and how many rows it used
  - `(*store.Store).PurgeQueryLog(ctx, before time.Time) (int64, error)`
  - `query.Trace{GateWait, Embed, Search, Rerank time.Duration; Outcome string}`, `(*Trace).add(...)`; `Deps.Trace *Trace` (nil = no tracing)
  - Outcome constants `query.OutcomeFull = "full"`, `OutcomeDegraded = "degraded"`, `OutcomeBusy = "busy"`, `OutcomeError = "error"`
  - CLI helper `logQuery(ctx, s *store.Store, command, caller, text string, tr *query.Trace, start time.Time, hits int, err error)`
  - `status.Report.Queries *store.QueryStats` (`json:"queries,omitempty"`)

- [ ] **Step 1: Migration** — `internal/store/migrations/0003_query_log.sql`:

```sql
create table query_log (
  id bigserial primary key,
  at timestamptz not null default now(),
  command text not null,
  caller text not null default '',
  query text not null,
  outcome text not null,
  gate_wait_ms int, embed_ms int, search_ms int, rerank_ms int, total_ms int,
  hits int
);
create index query_log_at on query_log (at);
-- Age of work pending: status flags chunks left unembedded for too long.
alter table chunks add column created_at timestamptz not null default now();
```

- [ ] **Step 2: Write the failing store test** — `internal/store/querylog_test.go`:

```go
package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/sloanahrens/history-man/internal/store"
	"github.com/sloanahrens/history-man/internal/store/testdb"
)

func TestQueryLogStatsAndPurge(t *testing.T) {
	s := testdb.New(t)
	ctx := context.Background()
	for i, r := range []store.QueryLogRow{
		{Command: "query", Caller: "om", Query: "a", Outcome: "full", Rerank: 800 * time.Millisecond, Total: 1000 * time.Millisecond, Hits: 6},
		{Command: "query", Caller: "polecat", Query: "b", Outcome: "full", Rerank: 1200 * time.Millisecond, Total: 2000 * time.Millisecond, Hits: 6},
		{Command: "context", Caller: "om", Query: "c", Outcome: "degraded", Total: 300 * time.Millisecond, Hits: 6},
		{Command: "query", Query: "d", Outcome: "busy", Total: 5000 * time.Millisecond},
	} {
		if err := s.LogQuery(ctx, r); err != nil {
			t.Fatalf("row %d: %v", i, err)
		}
	}
	st, err := s.QueryStats(ctx, time.Now().Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if st.N != 4 || st.Degraded != 1 || st.Busy != 1 || st.ByCaller["om"] != 2 || st.ByCaller[""] != 1 {
		t.Fatalf("%+v", st)
	}
	if st.P95 < 2*time.Second || st.P50 <= 0 {
		t.Fatalf("percentiles %+v", st)
	}
	p50, n, err := s.RerankP50(ctx, 50)
	if err != nil || n != 2 || p50 != time.Second {
		t.Fatalf("rerank p50 %v over %d rows: %v", p50, n, err)
	}
	gone, err := s.PurgeQueryLog(ctx, time.Now().Add(time.Minute))
	if err != nil || gone != 4 {
		t.Fatalf("purged %d: %v", gone, err)
	}
}
```

- [ ] **Step 3: Run it to verify it fails**

Run: `gt slot run --role hm/crew/operator -- go test ./internal/store -run TestQueryLogStatsAndPurge -count=1`
Expected: build failure `undefined: store.QueryLogRow`.

- [ ] **Step 4: Implement** — `internal/store/querylog.go`:

```go
package store

import (
	"context"
	"time"
)

// QueryLogRow is one interactive call (query, context, related): what was
// asked, by whom, how it ended and where the time went.
type QueryLogRow struct {
	Command, Caller, Query, Outcome   string
	GateWait, Embed, Search, Rerank   time.Duration
	Total                             time.Duration
	Hits                              int
}

type QueryStats struct {
	N, Degraded, Busy int
	P50, P95          time.Duration
	ByCaller          map[string]int
}

func ms(d time.Duration) int64 { return d.Milliseconds() }

func (s *Store) LogQuery(ctx context.Context, r QueryLogRow) error {
	_, err := s.pool.Exec(ctx, `insert into query_log
		(command, caller, query, outcome, gate_wait_ms, embed_ms, search_ms, rerank_ms, total_ms, hits)
		values ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`,
		r.Command, r.Caller, r.Query, r.Outcome, ms(r.GateWait), ms(r.Embed), ms(r.Search), ms(r.Rerank), ms(r.Total), r.Hits)
	return err
}

// QueryStats summarises calls since a time: count, outcomes, wall-time
// percentiles and calls per caller.
func (s *Store) QueryStats(ctx context.Context, since time.Time) (QueryStats, error) {
	st := QueryStats{ByCaller: map[string]int{}}
	var p50, p95 *float64
	if err := s.pool.QueryRow(ctx, `select count(*),
			count(*) filter (where outcome = 'degraded'),
			count(*) filter (where outcome = 'busy'),
			percentile_cont(0.5) within group (order by total_ms),
			percentile_cont(0.95) within group (order by total_ms)
		from query_log where at >= $1`, since).Scan(&st.N, &st.Degraded, &st.Busy, &p50, &p95); err != nil {
		return st, err
	}
	if p50 != nil {
		st.P50 = time.Duration(*p50) * time.Millisecond
	}
	if p95 != nil {
		st.P95 = time.Duration(*p95) * time.Millisecond
	}
	rows, err := s.pool.Query(ctx, `select caller, count(*) from query_log where at >= $1 group by caller`, since)
	if err != nil {
		return st, err
	}
	defer rows.Close()
	for rows.Next() {
		var c string
		var n int
		if err := rows.Scan(&c, &n); err != nil {
			return st, err
		}
		st.ByCaller[c] = n
	}
	return st, rows.Err()
}

// RerankP50 is the median rerank time over the last `last` full-path calls,
// and how many calls it is over. Deadlines budget the gate wait with it.
func (s *Store) RerankP50(ctx context.Context, last int) (time.Duration, int, error) {
	var p *float64
	var n int
	err := s.pool.QueryRow(ctx, `select percentile_cont(0.5) within group (order by rerank_ms), count(*)
		from (select rerank_ms from query_log where outcome = 'full' and rerank_ms is not null
		      order by id desc limit $1) r`, last).Scan(&p, &n)
	if err != nil || p == nil {
		return 0, n, err
	}
	return time.Duration(*p) * time.Millisecond, n, nil
}

// PurgeQueryLog deletes rows older than before (sync keeps 30 days).
func (s *Store) PurgeQueryLog(ctx context.Context, before time.Time) (int64, error) {
	tag, err := s.pool.Exec(ctx, `delete from query_log where at < $1`, before)
	return tag.RowsAffected(), err
}
```

- [ ] **Step 5: Run the store test** — same command as Step 3. Expected: PASS. Also `go test ./internal/store -count=1` under the slot gate (the migration test that counts migrations may need its expected latest version bumped from 2 to 3; update it if it fails with a version mismatch).

- [ ] **Step 6: Trace** — `internal/query/trace.go`:

```go
package query

import "time"

const (
	OutcomeFull     = "full"
	OutcomeDegraded = "degraded"
	OutcomeBusy     = "busy"
	OutcomeError    = "error"
)

// Trace collects where one call's time went. hm context runs several
// queries, so stages add up; the outcome is the worst seen (busy > degraded
// > full).
type Trace struct {
	GateWait, Embed, Search, Rerank time.Duration
	Outcome                         string
}

type stage int

const (
	stageGateWait stage = iota
	stageEmbed
	stageSearch
	stageRerank
)

// add records time since `since` against a stage; a nil Trace records nothing.
func (t *Trace) add(s stage, since time.Time) {
	if t == nil {
		return
	}
	d := time.Since(since)
	switch s {
	case stageGateWait:
		t.GateWait += d
	case stageEmbed:
		t.Embed += d
	case stageSearch:
		t.Search += d
	case stageRerank:
		t.Rerank += d
	}
}

func (t *Trace) outcome(o string) {
	if t == nil {
		return
	}
	rank := map[string]int{"": 0, OutcomeFull: 1, OutcomeDegraded: 2, OutcomeBusy: 3}
	if rank[o] > rank[t.Outcome] {
		t.Outcome = o
	}
}
```

Add `Trace *Trace` to `query.Deps` (comment: "nil records nothing"). In `Query`: `start := time.Now()` before the embed and `d.Trace.add(stageEmbed, start)` after it; `start = time.Now()` before vector search and `d.Trace.add(stageSearch, start)` after `TextTopK`; in `rerankAndCut` time the `d.Reranker.Rerank` call with `d.Trace.add(stageRerank, start)` and call `d.Trace.outcome(OutcomeFull)` when it succeeds. Both methods are safe on a nil `*Trace`.

- [ ] **Step 7: CLI helper** — `internal/cli/querylog.go`:

```go
package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/sloanahrens/history-man/internal/query"
	"github.com/sloanahrens/history-man/internal/store"
)

// logQuery writes the call's query_log row. Best-effort: a failed insert
// warns and changes neither output nor exit code.
func logQuery(ctx context.Context, s *store.Store, command, caller, text string, tr *query.Trace, start time.Time, hits int, err error) {
	row := store.QueryLogRow{Command: command, Caller: caller, Query: text, Total: time.Since(start), Hits: hits,
		GateWait: tr.GateWait, Embed: tr.Embed, Search: tr.Search, Rerank: tr.Rerank, Outcome: tr.Outcome}
	switch {
	case errors.Is(err, query.ErrBusy):
		row.Outcome = query.OutcomeBusy
	case err != nil:
		row.Outcome = query.OutcomeError
	case row.Outcome == "":
		row.Outcome = query.OutcomeFull
	}
	if len(row.Query) > 500 {
		row.Query = row.Query[:500]
	}
	bg, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	if e := s.LogQuery(bg, row); e != nil {
		fmt.Fprintf(os.Stderr, "hm: query_log: %v\n", e)
	}
}

// callerFlag is --caller, defaulting to $HM_CALLER.
func callerDefault() string { return os.Getenv("HM_CALLER") }
```

`query.ErrBusy` is introduced in Task 4; in this task declare it in `internal/query/trace.go` so the helper compiles: `var ErrBusy = errors.New("busy: deadline passed before the query could be embedded")` (add `"errors"` to its imports).

In `cmdQuery`, `cmdContext`, `cmdRelated`: add `caller := fs.String("caller", callerDefault(), "who is asking (query_log), default $HM_CALLER")`; `start := time.Now()` before `loadDeps`; `tr := &query.Trace{}` passed as `Deps.Trace`; after the call, `logQuery(ctx, d.store, "<command>", *caller, <text>, tr, start, len(<hits>), err)` — for context, `<text>` is `res.Query.Text`; for related, the bead id.

- [ ] **Step 8: Write the failing CLI test** — append to `internal/cli/cli_query_test.go`:

```go
func TestQueryCLIWritesQueryLog(t *testing.T) {
	seeded(t)
	t.Setenv("HM_CALLER", "polecat")
	var hits []model.Hit
	if code, stderr := runJSON(t, &hits, "query", "dolt", "hang"); code != 0 {
		t.Fatalf("exit %d %s", code, stderr)
	}
	cfg, err := config.Load("")
	if err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(context.Background(), cfg.DatabaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	st, err := s.QueryStats(context.Background(), time.Now().Add(-time.Minute))
	if err != nil || st.N != 1 || st.ByCaller["polecat"] != 1 {
		t.Fatalf("%+v %v", st, err)
	}
}
```

(Add imports `config`, `store`, `time` to the test file if missing.)

- [ ] **Step 9: Run it** — `gt slot run --role hm/crew/operator -- go test ./internal/cli -run TestQueryCLIWritesQueryLog -count=1`. Expected: PASS after Step 7.

- [ ] **Step 10: Purge in sync** — in `cmd_sync.go`, after `hmsync.Run` succeeds (`runErr == nil`):

```go
	if n, err := d.store.PurgeQueryLog(ctx, time.Now().Add(-30*24*time.Hour)); err != nil {
		fmt.Fprintf(os.Stderr, "hm sync: purge query_log: %v\n", err)
	} else if n > 0 {
		fmt.Fprintf(os.Stderr, "hm sync: purged %d query_log rows older than 30 days\n", n)
	}
```

- [ ] **Step 11: Status line** — in `internal/status/status.go` add `Queries *store.QueryStats \`json:"queries,omitempty"\`` to `Report`, and in `Collect` (where the store is non-nil) `if st, err := in.Store.QueryStats(ctx, time.Now().Add(-time.Hour)); err == nil { r.Queries = &st }`. In `printStatus` (`cmd_status.go`), after the first line:

```go
	if q := r.Queries; q != nil && q.N > 0 {
		callers := make([]string, 0, len(q.ByCaller))
		for c, n := range q.ByCaller {
			if c == "" {
				c = "-"
			}
			callers = append(callers, fmt.Sprintf("%s %d", c, n))
		}
		sort.Strings(callers)
		fmt.Fprintf(w, "queries (1h): %d   p50 %.1fs  p95 %.1fs   degraded %d%%   busy %d   by caller: %s\n",
			q.N, q.P50.Seconds(), q.P95.Seconds(), 100*q.Degraded/q.N, q.Busy, strings.Join(callers, ", "))
	}
```

Status test: in `internal/status/status_test.go`, log two rows with `LogQuery` before `Collect` and assert `r.Queries.N == 2`.

- [ ] **Step 12: Full suite, commit, land**

Run: `make lint && gt slot run --role hm/crew/operator -- make test`. Expected: PASS.

```bash
git add internal/store internal/query internal/cli internal/status
git commit -m "query_log: time every query, context and related call; hm status shows the last hour"
```

---

### Task 3: The GPU gate package

**Files:**
- Create: `internal/gate/gate.go`, `internal/gate/pg.go`, `internal/gate/gate_test.go`
- Modify: `internal/config/config.go` (`Gate` block), `internal/config/config_test.go`

**Interfaces:**
- Produces:
  - `gate.Kind` with `gate.Interactive`, `gate.Batch`
  - `gate.Gate` interface: `Acquire(ctx context.Context, kind Kind, by time.Time) (release func(), ok bool, err error)`
  - `gate.Open() Gate` returning a gate that always grants (used when `slots == 0`)
  - `gate.NewPG(pool *pgxpool.Pool, slots int) Gate`
  - `config.Config.Gate config.GateConfig{Slots int \`json:"slots"\`}`, default `Slots: 2`

- [ ] **Step 1: Config** — in `internal/config/config.go`: `type GateConfig struct { Slots int \`json:"slots"\` }`, field `Gate GateConfig \`json:"gate"\`` on `Config`, default `Gate: GateConfig{Slots: 2}` in `Default()`. Test in `config_test.go`: `if Default().Gate.Slots != 2 { t.Fatal(...) }` and a loaded `{"gate":{"slots":0}}` reads 0.

- [ ] **Step 2: Write the failing gate tests** — `internal/gate/gate_test.go`:

```go
package gate_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sloanahrens/history-man/internal/gate"
	"github.com/sloanahrens/history-man/internal/store/testdb"
)

func pool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	p, err := pgxpool.New(context.Background(), testdb.DSN(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	return p
}

func TestOpenGateAlwaysGrants(t *testing.T) {
	rel, ok, err := gate.Open().Acquire(context.Background(), gate.Interactive, time.Now())
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	rel()
}

func TestSlotsFillAndTimeOut(t *testing.T) {
	g := gate.NewPG(pool(t), 2)
	ctx := context.Background()
	soon := time.Now().Add(2 * time.Second)
	r1, ok1, _ := g.Acquire(ctx, gate.Interactive, soon)
	r2, ok2, _ := g.Acquire(ctx, gate.Interactive, soon)
	if !ok1 || !ok2 {
		t.Fatal("two slots should grant twice")
	}
	start := time.Now()
	_, ok3, err := g.Acquire(ctx, gate.Interactive, time.Now().Add(200*time.Millisecond))
	if ok3 || err != nil || time.Since(start) < 150*time.Millisecond {
		t.Fatalf("third acquire: ok=%v err=%v after %v", ok3, err, time.Since(start))
	}
	r1()
	r3, ok3, _ := g.Acquire(ctx, gate.Interactive, time.Now().Add(time.Second))
	if !ok3 {
		t.Fatal("a released slot should grant")
	}
	r2()
	r3()
}

func TestBatchWaitsForInteractiveWaiters(t *testing.T) {
	p := pool(t)
	g := gate.NewPG(p, 1)
	ctx := context.Background()
	hold, ok, _ := g.Acquire(ctx, gate.Interactive, time.Now().Add(time.Second))
	if !ok {
		t.Fatal("first acquire")
	}
	waiterDone := make(chan bool)
	go func() { // an interactive waiter queues behind the holder
		rel, ok, _ := g.Acquire(ctx, gate.Interactive, time.Now().Add(3*time.Second))
		if ok {
			time.Sleep(300 * time.Millisecond)
			rel()
		}
		waiterDone <- ok
	}()
	time.Sleep(100 * time.Millisecond)
	batchGot := make(chan time.Time)
	go func() {
		rel, ok, _ := g.Acquire(ctx, gate.Batch, time.Now().Add(5*time.Second))
		if ok {
			batchGot <- time.Now()
			rel()
		}
	}()
	time.Sleep(200 * time.Millisecond)
	hold() // the slot frees: the interactive waiter must win it, not the batch
	if !<-waiterDone {
		t.Fatal("interactive waiter never got the slot")
	}
	select {
	case <-batchGot:
	case <-time.After(3 * time.Second):
		t.Fatal("batch never got the slot after the waiter finished")
	}
}

func TestDeadConnectionFreesItsSlot(t *testing.T) {
	dsn := testdb.DSN(t)
	ctx := context.Background()
	holder, err := pgx.Connect(ctx, dsn) // another process holding slot 0
	if err != nil {
		t.Fatal(err)
	}
	if _, err := holder.Exec(ctx, `select pg_advisory_lock($1)`, gate.Key(0)); err != nil {
		t.Fatal(err)
	}
	g := gate.NewPG(pool(t), 1)
	if _, ok, _ := g.Acquire(ctx, gate.Interactive, time.Now().Add(200*time.Millisecond)); ok {
		t.Fatal("slot 0 is held; acquire must time out")
	}
	holder.Close(ctx) // the holder dies: its session and lock go with it
	rel, ok, err := g.Acquire(ctx, gate.Interactive, time.Now().Add(2*time.Second))
	if !ok || err != nil {
		t.Fatalf("slot not freed: %v", err)
	}
	rel()
}

func TestCancelledContextReturnsPromptly(t *testing.T) {
	g := gate.NewPG(pool(t), 1)
	hold, _, _ := g.Acquire(context.Background(), gate.Interactive, time.Now().Add(time.Second))
	defer hold()
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, ok, _ := g.Acquire(ctx, gate.Interactive, time.Now().Add(10*time.Second))
	if ok || time.Since(start) > time.Second {
		t.Fatalf("ok=%v after %v", ok, time.Since(start))
	}
}
```

(Imports for the file also need `"github.com/jackc/pgx/v5"`.)

- [ ] **Step 3: Run to verify failure** — `gt slot run --role hm/crew/operator -- go test ./internal/gate -count=1`. Expected: build failure (package missing).

- [ ] **Step 4: Implement** — `internal/gate/gate.go`:

```go
// Package gate bounds how much work runs on the GPU at once. Reranks and
// embed batches take a slot; interactive callers (query, context, related)
// go before batch work (sync, reindex). Slots are Postgres session advisory
// locks, so a process that dies frees its slot with nothing to clean up.
package gate

import (
	"context"
	"time"
)

type Kind int

const (
	Interactive Kind = iota
	Batch
)

type Gate interface {
	// Acquire waits for a slot until by. ok false means the budget ran out
	// (or ctx ended). When ok, release must be called exactly once.
	Acquire(ctx context.Context, kind Kind, by time.Time) (release func(), ok bool, err error)
}

type open struct{}

// Open is a gate that always grants at once: gate.slots 0, and tests.
func Open() Gate { return open{} }

func (open) Acquire(context.Context, Kind, time.Time) (func(), bool, error) { return func() {}, true, nil }
```

`internal/gate/pg.go`:

```go
package gate

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// class namespaces hm's GPU locks among the database's advisory locks
// (store.SyncLock uses a different key).
const class int64 = 0x686d67707500 // "hmgpu\0"

// Key is slot i's advisory lock key; waitingKey marks interactive waiters.
func Key(slot int) int64 { return class + 1 + int64(slot) }

var waitingKey = class

const (
	interactivePoll = 20 * time.Millisecond
	batchPoll       = 250 * time.Millisecond
)

type pg struct {
	pool  *pgxpool.Pool
	slots int
}

func NewPG(pool *pgxpool.Pool, slots int) Gate {
	if slots <= 0 {
		return Open()
	}
	return pg{pool, slots}
}

func (g pg) Acquire(ctx context.Context, kind Kind, by time.Time) (func(), bool, error) {
	conn, err := g.pool.Acquire(ctx)
	if err != nil {
		return nil, false, err
	}
	bg := func() (context.Context, context.CancelFunc) {
		return context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	}
	drop := func() { // unlock failed or ctx ended mid-call: close, which frees every lock
		c, cancel := bg()
		defer cancel()
		conn.Conn().Close(c)
		conn.Release()
	}
	poll := interactivePoll
	if kind == Interactive {
		if _, err := conn.Exec(ctx, `select pg_advisory_lock_shared($1)`, waitingKey); err != nil {
			drop()
			return nil, false, err
		}
		defer func() {
			c, cancel := bg()
			defer cancel()
			conn.Exec(c, `select pg_advisory_unlock_shared($1)`, waitingKey)
		}()
	} else {
		poll = batchPoll
	}
	for {
		slot, err := g.try(ctx, conn, kind)
		if err != nil {
			drop()
			return nil, false, err
		}
		if slot >= 0 {
			return func() {
				c, cancel := bg()
				defer cancel()
				if _, err := conn.Exec(c, `select pg_advisory_unlock($1)`, Key(slot)); err != nil {
					conn.Conn().Close(c)
				}
				conn.Release()
			}, true, nil
		}
		if !time.Now().Add(poll).Before(by) {
			conn.Release()
			return nil, false, nil
		}
		select {
		case <-ctx.Done():
			conn.Release()
			return nil, false, nil
		case <-time.After(poll):
		}
	}
}

// try takes a free slot without waiting; -1 means none. Batch work first
// checks that no interactive caller is waiting (holding waitingKey shared).
func (g pg) try(ctx context.Context, conn *pgxpool.Conn, kind Kind) (int, error) {
	if kind == Batch {
		var free bool
		if err := conn.QueryRow(ctx, `select pg_try_advisory_lock($1)`, waitingKey).Scan(&free); err != nil {
			return -1, err
		}
		if !free {
			return -1, nil
		}
		if _, err := conn.Exec(ctx, `select pg_advisory_unlock($1)`, waitingKey); err != nil {
			return -1, err
		}
	}
	for i := 0; i < g.slots; i++ {
		var ok bool
		if err := conn.QueryRow(ctx, `select pg_try_advisory_lock($1)`, Key(i)).Scan(&ok); err != nil {
			return -1, err
		}
		if ok {
			return i, nil
		}
	}
	return -1, nil
}
```

Note: the Interactive path's deferred `unlock_shared` runs before `Acquire` returns, so a holder no longer counts as waiting.

- [ ] **Step 5: Run the gate tests** — same command as Step 3. Expected: PASS. Run them 5 times (`-count=5`) to shake out timing flakes; widen a sleep, never a correctness check, if one flakes.

- [ ] **Step 6: Commit and land**

```bash
git add internal/gate internal/config
git commit -m "gate: Postgres advisory-lock GPU slots; interactive callers go before batch work"
```

---

### Task 4: Gated reranks, deadlines, degraded results, exit 3

**Files:**
- Modify: `internal/model/model.go` (`Hit.Reranked`)
- Modify: `internal/query/query.go` (`Deps.Gate`, `Deps.Deadline`, `Deps.RerankEstimate`; busy embed; gated rerank; degraded path)
- Modify: `internal/cli/cmd_query.go`, `cmd_context.go`, `cmd_related.go` (`--deadline`, gate wiring, exit 3), `internal/cli/deps.go` (build the gate), `internal/cli/cli.go` (text marker helper)
- Test: `internal/query/query_test.go`, `internal/cli/cli_query_test.go`

**Interfaces:**
- Consumes: `gate.Gate`, `gate.NewPG`, `gate.Interactive` (Task 3); `query.Trace`, `query.ErrBusy`, outcome constants, `store.RerankP50` (Task 2).
- Produces: `model.Hit.Reranked bool \`json:"reranked"\``; `query.Deps.Gate gate.Gate` (nil = ungated), `query.Deps.Deadline time.Time` (zero = none), `query.Deps.RerankEstimate time.Duration` (0 = 1 s); CLI flag `--deadline`.

- [ ] **Step 1: Write the failing query tests** — append to `internal/query/query_test.go`:

```go
type neverGate struct{}

func (neverGate) Acquire(context.Context, gate.Kind, time.Time) (func(), bool, error) {
	return nil, false, nil
}

type countingGate struct{ acquired, released int }

func (g *countingGate) Acquire(context.Context, gate.Kind, time.Time) (func(), bool, error) {
	g.acquired++
	return func() { g.released++ }, true, nil
}

func TestNoSlotBeforeDeadlineGivesDegradedFusedOrder(t *testing.T) {
	d := deps(t)
	rec := &recordingReranker{}
	d.Reranker, d.Gate, d.Deadline = rec, neverGate{}, time.Now().Add(2*time.Second)
	d.Trace = &Trace{}
	hits, err := Query(context.Background(), d, "dolt server hang", model.Filter{}, 6)
	if err != nil || len(hits) == 0 {
		t.Fatalf("%v %v", hits, err)
	}
	if len(rec.docs) != 0 {
		t.Fatal("a degraded answer must not call the reranker")
	}
	for i, h := range hits {
		if h.Reranked || h.Rank != i+1 || (i > 0 && h.Score > hits[i-1].Score) {
			t.Fatalf("hit %d: %+v", i, h)
		}
	}
	if d.Trace.Outcome != OutcomeDegraded {
		t.Fatalf("outcome %q", d.Trace.Outcome)
	}
}

func TestRerankFailureWithDeadlineDegradesAndReleases(t *testing.T) {
	d := deps(t)
	g := &countingGate{}
	d.Reranker, d.Gate, d.Deadline = failingReranker{scores: -1}, g, time.Now().Add(5*time.Second)
	hits, err := Query(context.Background(), d, "dolt", model.Filter{}, 6)
	if err != nil || len(hits) == 0 || hits[0].Reranked {
		t.Fatalf("%+v %v", hits, err)
	}
	if g.acquired != 1 || g.released != 1 {
		t.Fatalf("gate %+v", g)
	}
}

func TestFullPathMarksHitsReranked(t *testing.T) {
	d := deps(t)
	g := &countingGate{}
	d.Gate, d.Deadline = g, time.Now().Add(5*time.Second)
	hits, err := Query(context.Background(), d, "dolt server hang", model.Filter{}, 6)
	if err != nil || len(hits) == 0 || !hits[0].Reranked || g.released != 1 {
		t.Fatalf("%+v %v %+v", hits, err, g)
	}
}

type slowEmbedder struct{ stub.Embedder }

func (s slowEmbedder) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestEmbedPastDeadlineIsBusy(t *testing.T) {
	d := deps(t)
	d.Embedder = slowEmbedder{testdb.SeedEmbedder()}
	d.Deadline = time.Now().Add(100 * time.Millisecond)
	if _, err := Query(context.Background(), d, "dolt", model.Filter{}, 6); !errors.Is(err, ErrBusy) {
		t.Fatalf("got %v, want ErrBusy", err)
	}
}
```

(`testdb.SeedEmbedder()` returns a `stub.Embedder`; adjust the embedding of `slowEmbedder` to whatever concrete type it returns. Add imports `time` and `internal/gate`.)

- [ ] **Step 2: Run to verify failure** — `gt slot run --role hm/crew/operator -- go test ./internal/query -count=1`. Expected: build failures (`d.Gate`, `h.Reranked` undefined).

- [ ] **Step 3: Implement**

`internal/model/model.go`, in `Hit` after `Via`:

```go
	// Reranked is false when the cross-encoder did not score this answer
	// (the GPU was busy past the call's deadline): order and score are
	// retrieval's fused rank alone.
	Reranked bool `json:"reranked"`
```

`internal/query/query.go`, add to `Deps`:

```go
	// Gate bounds GPU work; nil reranks without waiting (eval, tests).
	Gate gate.Gate
	// Deadline, when set, bounds the call: the embed must finish by it
	// (else ErrBusy), and a rerank slot not had in time, or a rerank that
	// fails, gives the unreranked (degraded) answer. Zero means no deadline:
	// errors stay errors, so measurements never degrade silently.
	Deadline time.Time
	// RerankEstimate is how long a rerank is expected to take; the gate wait
	// is budgeted as Deadline - RerankEstimate - 200ms. 0 means 1s.
	RerankEstimate time.Duration
```

In `Query`, wrap the embed:

```go
	ectx := ctx
	if !d.Deadline.IsZero() {
		var cancel context.CancelFunc
		ectx, cancel = context.WithDeadline(ctx, d.Deadline)
		defer cancel()
	}
	vecs, err := d.Embedder.Embed(ectx, []string{d.QueryPrefix + text})
	if err != nil {
		if !d.Deadline.IsZero() && errors.Is(ectx.Err(), context.DeadlineExceeded) {
			d.Trace.outcome(OutcomeBusy)
			return nil, ErrBusy
		}
		return nil, fmt.Errorf("embed query: %w", err)
	}
```

In `rerankAndCut`, after building `hits` and `passages` (and the empty-load check), replace the direct `d.Reranker.Rerank` call with:

```go
	scores, err := d.rerank(ctx, text, passages)
	if err != nil {
		if d.Deadline.IsZero() {
			return nil, fmt.Errorf("rerank: %w", err)
		}
		return degraded(d, hits, fused, limit), nil
	}
	if scores == nil { // no slot in time
		return degraded(d, hits, fused, limit), nil
	}
```

keep the existing score-count check (it becomes a degraded fallback under a deadline the same way), set `hits[i].Reranked = true` in the scoring loop, and add:

```go
// rerank scores passages through the gate. nil scores and nil error mean
// no slot before the budget ran out.
func (d Deps) rerank(ctx context.Context, text string, passages []string) ([]float64, error) {
	if d.Gate == nil {
		return d.Reranker.Rerank(ctx, text, passages)
	}
	by := time.Now().Add(time.Hour)
	if !d.Deadline.IsZero() {
		est := d.RerankEstimate
		if est <= 0 {
			est = time.Second
		}
		by = d.Deadline.Add(-est - 200*time.Millisecond)
	}
	waitStart := time.Now()
	release, ok, err := d.Gate.Acquire(ctx, gate.Interactive, by)
	d.Trace.add(stageGateWait, waitStart)
	if err != nil || !ok {
		return nil, err
	}
	defer release()
	rctx := ctx
	if !d.Deadline.IsZero() {
		var cancel context.CancelFunc
		rctx, cancel = context.WithDeadline(ctx, d.Deadline)
		defer cancel()
	}
	start := time.Now()
	scores, err := d.Reranker.Rerank(rctx, text, passages)
	d.Trace.add(stageRerank, start)
	return scores, err
}

// degraded is the answer without the cross-encoder: fused order, fused
// score, no MinScore cut (that threshold is the reranker's).
func degraded(d Deps, hits []model.Hit, fused []store.Scored, limit int) []model.Hit {
	d.Trace.outcome(OutcomeDegraded)
	fusedOf := make(map[int64]float64, len(fused))
	for _, s := range fused {
		fusedOf[s.ChunkID] = s.Score
	}
	for i := range hits {
		hits[i].Score, hits[i].Reranked = fusedOf[hits[i].ChunkID()], false
	}
	sort.SliceStable(hits, func(i, j int) bool { return hits[i].Score > hits[j].Score })
	return cutAndRank(dedupeDocs(hits), limit)
}
```

Move the doc-copy dedupe loop at the end of `rerankAndCut` into `func dedupeDocs(hits []model.Hit) []model.Hit` and call it from both paths. In Task 2's wiring the rerank timing and `outcome(OutcomeFull)` move into `rerank` and the scoring loop respectively; remove the Task 2 timing around the old direct call.

- [ ] **Step 4: Run query tests** — Step 2 command. Expected: PASS, including the old `failingReranker` test (no deadline → still an error).

- [ ] **Step 5: CLI wiring** — in `internal/cli/deps.go` add:

```go
// gate is the GPU gate the config asks for: off at gate.slots 0.
func (d *deps) gate() gate.Gate { return gate.NewPG(d.store.Pool(), d.cfg.Gate.Slots) }

// rerankEstimate is the median of recent full-path reranks, 1s until there
// are ten of them.
func (d *deps) rerankEstimate(ctx context.Context) time.Duration {
	p50, n, err := d.store.RerankP50(ctx, 50)
	if err != nil || n < 10 {
		return time.Second
	}
	return p50
}
```

In `cmdQuery` and `cmdRelated`: `deadline := fs.Duration("deadline", 5*time.Second, "answer within this long; past it, unreranked or exit 3")`; in `cmdContext` the default is `20*time.Second`. Validate `*deadline > 0` (else `ExitError{2, ...}`). Build `query.Deps{..., Gate: d.gate(), Deadline: start.Add(*deadline), RerankEstimate: d.rerankEstimate(ctx), Trace: tr}`. Map the error:

```go
	if errors.Is(err, query.ErrBusy) {
		return ExitError{3, err}
	}
```

before the existing `ExitError{2, err}`. In `printHits` (text output), print `(unreranked: busy)` as the first line when `len(hits) > 0 && !hits[0].Reranked`. `cmd_eval.go` passes no `Gate` and no `Deadline` (unchanged).

- [ ] **Step 6: Write the failing CLI test** — append to `internal/cli/cli_query_test.go`:

```go
func TestQueryCLIDeadlineAndReranked(t *testing.T) {
	seeded(t)
	var hits []map[string]any
	if code, stderr := runJSON(t, &hits, "query", "--deadline", "5s", "dolt", "hang"); code != 0 || len(hits) == 0 {
		t.Fatalf("exit %d %s", code, stderr)
	}
	if _, ok := hits[0]["reranked"]; !ok {
		t.Fatalf("hit has no reranked field: %v", hits[0])
	}
	var out, errb bytes.Buffer
	if code := Run([]string{"query", "--deadline", "0s", "dolt"}, &out, &errb); code != 2 {
		t.Fatalf("--deadline 0 exit %d", code)
	}
}
```

The CLI test config uses the stub providers; to keep tests off a live gate, set `"gate": {"slots": 0}` in the test town config written by `town(t, dsn)` in `cli_test.go`, and add one CLI test with `slots: 2` that asserts `reranked: true` (stub reranker, free slots).

- [ ] **Step 7: Run CLI tests** — `gt slot run --role hm/crew/operator -- go test ./internal/cli -count=1`. Expected: PASS.

- [ ] **Step 8: Live check** — `go build -o bin/hm ./cmd/hm && ./bin/hm query --json "dolt hang" | head -20` shows `"reranked": true`; `./bin/hm eval` recall unchanged from Task 1 (eval is ungated).

- [ ] **Step 9: Full suite, commit, land**

```bash
make lint && gt slot run --role hm/crew/operator -- make test
git add internal/model internal/query internal/cli
git commit -m "query: gate reranks on the GPU, answer by a deadline (unreranked or exit 3 when busy)"
```

---

### Task 5: Sync and reindex yield; pending-embed age is loud

**Files:**
- Modify: `internal/sync/sync.go` (`Deps.Gate`, `embedBatch = 16`, gated batches)
- Modify: `internal/cli/cmd_sync.go`, `internal/cli/cmd_reindex.go` (pass the gate)
- Modify: `internal/store/index.go` (`OldestUnembedded`), `internal/status/status.go` (age rule)
- Modify: `contrib/gastown/plugins/hm-sync/run.sh`, `contrib/gastown/plugins/hm-sync/run_test.sh`, `contrib/gastown/plugins/hm-sync/plugin.md`
- Test: `internal/sync/sync_test.go`, `internal/status/status_test.go`

**Interfaces:**
- Consumes: `gate.Gate`, `gate.Batch`, `gate.Open()` (Task 3); `chunks.created_at` (Task 2 migration).
- Produces: `hmsync.Deps.Gate gate.Gate` (nil = ungated); `(*store.Store).OldestUnembedded(ctx, model string) (time.Time, bool, error)`; `status.Report.OldestUnembeddedAge string \`json:"oldest_unembedded_age,omitempty"\``; `status.PendingMaxAge = 30 * time.Minute`.

- [ ] **Step 1: Write the failing sync test** — append to `internal/sync/sync_test.go` (use the file's existing setup helper that builds a `Deps` over a seeded store with pending chunks; name it as that file does):

```go
type closedGate struct{ asked int }

func (g *closedGate) Acquire(context.Context, gate.Kind, time.Time) (func(), bool, error) {
	g.asked++
	return nil, false, nil
}

type kindGate struct{ kinds []gate.Kind }

func (g *kindGate) Acquire(_ context.Context, k gate.Kind, _ time.Time) (func(), bool, error) {
	g.kinds = append(g.kinds, k)
	return func() {}, true, nil
}

func TestEmbedPendingStopsCleanlyWhenTheGateNeverOpens(t *testing.T) {
	d := pendingDeps(t) // a store with chunks lacking vectors (see existing tests)
	g := &closedGate{}
	d.Gate, d.Deadline = g, time.Now().Add(500*time.Millisecond)
	done, failed, err := EmbedPending(context.Background(), d)
	if err != nil || done != 0 || failed != 0 || g.asked == 0 {
		t.Fatalf("done %d failed %d err %v asked %d", done, failed, err, g.asked)
	}
	n, _ := d.Store.StaleChunks(context.Background(), d.Embedder.Model())
	if n == 0 {
		t.Fatal("chunks must stay pending for the next run")
	}
}

func TestEmbedPendingBatchesOfSixteenAsBatchKind(t *testing.T) {
	d := pendingDeps(t)
	g := &kindGate{}
	d.Gate = g
	done, _, err := EmbedPending(context.Background(), d)
	if err != nil || done == 0 {
		t.Fatal(done, err)
	}
	if want := (done + 15) / 16; len(g.kinds) != want {
		t.Fatalf("%d gate acquisitions for %d chunks, want %d (batches of 16)", len(g.kinds), done, want)
	}
	for _, k := range g.kinds {
		if k != gate.Batch {
			t.Fatal("sync embeds must ask as Batch")
		}
	}
}
```

If no `pendingDeps` helper exists, add one: `testdb.New(t)`, upsert one document whose units split into at least 20 chunks (e.g. 20 paragraphs of ~300 chars), `Deps{Store: s, Embedder: stub embedder of dim matching testdb, Log: io.Discard}`.

- [ ] **Step 2: Run to verify failure** — `gt slot run --role hm/crew/operator -- go test ./internal/sync -count=1`. Expected: build failure (`d.Gate` undefined).

- [ ] **Step 3: Implement** — `internal/sync/sync.go`: add to `Deps`

```go
	// Gate bounds GPU work; embed batches ask as gate.Batch, so queries go
	// first. nil embeds without waiting.
	Gate gate.Gate
```

change `const embedBatch = 16` (comment: "small, so batch work holds the GPU in short stretches"), and in `embedPending`, wrap each batch (the first `embedRows` call and the one-at-a-time retry loop together):

```go
		release, ok, gerr := d.acquire(ctx)
		if gerr != nil {
			return done, failed, gerr
		}
		if !ok {
			return done, failed, nil // out of budget waiting for the GPU: next run embeds the rest
		}
		embedErr, dbErr := embedRows(ctx, d, rows)
		// ... existing handling, including the one-at-a-time retries ...
		release()
```

(make sure every `return` inside the batch body calls `release()` first — restructure the batch body into `func (d Deps) embedBatchRows(ctx, rows) (done, failed int, err error)` and call `release()` once after it returns), and:

```go
func (d Deps) acquire(ctx context.Context) (func(), bool, error) {
	if d.Gate == nil {
		return func() {}, true, nil
	}
	by := d.Deadline
	if by.IsZero() {
		by = time.Now().Add(24 * time.Hour)
	}
	return d.Gate.Acquire(ctx, gate.Batch, by)
}
```

`ChunksMissingEmbedding` already pages by id, so re-reading the same rows after a gate miss is not an issue: the function returns.

In `cmd_sync.go` and `cmd_reindex.go` set `Gate: gate.NewPG(d.store.Pool(), d.cfg.Gate.Slots)` on the `hmsync.Deps`.

- [ ] **Step 4: Run sync tests** — Step 2 command. Expected: PASS.

- [ ] **Step 5: Pending age in status — failing test** — append to `internal/status/status_test.go` (use the file's existing `Collect` setup):

```go
func TestOldPendingChunksAreAProblem(t *testing.T) {
	in := statusInput(t) // the file's helper building an Input over a seeded store; if it has
	// none, use Input{Store: s, Config: config.Default(), Model: testdb.SeedModel} with
	// s := testdb.New(t); testdb.Seed(t, s), then delete s's chunk_embeddings rows
	if _, err := in.Store.Pool().Exec(context.Background(),
		`update chunks set created_at = now() - interval '45 minutes'`); err != nil {
		t.Fatal(err)
	}
	r := Collect(context.Background(), in) // chunks lack vectors for in.Model
	if r.Healthy || !strings.Contains(strings.Join(r.Problems, ";"), "unembedded") || r.OldestUnembeddedAge == "" {
		t.Fatalf("%+v", r)
	}
}
```

Implement in `internal/store/index.go`:

```go
// OldestUnembedded is when the oldest live chunk with no vector for model
// was written; ok false when none is pending.
func (s *Store) OldestUnembedded(ctx context.Context, model string) (time.Time, bool, error) {
	var t *time.Time
	err := s.pool.QueryRow(ctx, `select min(c.created_at) from chunks c
		join documents d on d.id = c.document_id and d.deleted_at is null
		where not exists (select 1 from chunk_embeddings e where e.chunk_id = c.id and e.model = $1)`, model).Scan(&t)
	if err != nil || t == nil {
		return time.Time{}, false, err
	}
	return *t, true, nil
}
```

and in `internal/status/status.go`: `const PendingMaxAge = 30 * time.Minute`; field `OldestUnembeddedAge string \`json:"oldest_unembedded_age,omitempty"\``; in `Collect`, when `StaleModelChunks > 0`, read `OldestUnembedded` and set `oldestPending time.Duration` on the report (unexported) plus `OldestUnembeddedAge = age.Round(time.Minute).String()`; in `judge`, `if r.oldestPending > PendingMaxAge { p = append(p, fmt.Sprintf("%d chunks unembedded for %s (embedder down, or sync starved by queries)", r.StaleModelChunks, r.OldestUnembeddedAge)) }`, keeping the existing warning for younger pending chunks.

Run: `gt slot run --role hm/crew/operator -- go test ./internal/status -count=1`. Expected: PASS.

- [ ] **Step 6: Plugin stale-twice notify** — in `run.sh`, after the status call:

```bash
# Notify on a second consecutive unhealthy status, not the first: one stale
# run is usually the next run's to repair. The marker lives beside the script.
STATE_DIR=${HM_SYNC_STATE_DIR:-"$(dirname "$0")/.state"}
mkdir -p "$STATE_DIR"
marker="$STATE_DIR/status-unhealthy"
if [ "$src" -ne 0 ]; then
  if [ -f "$marker" ]; then
    echo "hm-sync: hm status unhealthy on two consecutive runs" >&2
    [ "$rc" -eq 0 ] && rc=1
  fi
  touch "$marker"
else
  rm -f "$marker"
fi
exit "$rc"
```

(replacing the final `exit "$rc"`). In `run_test.sh` add a case with a fake `hm` whose `status` exits 1: first run exits 0, second run exits 1 with the message, a run with status 0 clears the marker. Use `HM_SYNC_STATE_DIR` pointing at a temp dir. Update `plugin.md`'s "Exit code is sync's" paragraph: "…except that a second consecutive unhealthy `hm status` exits 1 so the daemon notifies."

Run: `bash contrib/gastown/plugins/hm-sync/run_test.sh`. Expected: PASS.

- [ ] **Step 7: Full suite, commit, land** — `make lint && gt slot run --role hm/crew/operator -- make test`, then:

```bash
git add internal contrib/gastown/plugins/hm-sync
git commit -m "sync: embed in gated batches of 16 that yield to queries; old pending chunks are a status problem"
```

After landing, also run `contrib/gastown/deploy.sh` per the repo README so the town's plugin copy matches (its `--check` must report in-sync).

---

### Task 6: Reranker server slots match the gate

**Files:**
- Modify: `contrib/launchd/com.hm.rerank.plist`, `Makefile` (`rerank-serve`)

- [ ] **Step 1: Edit** — add `-np` `2` to the plist's `ProgramArguments` (after `-ngl 99`) and `-np 2` to the `rerank-serve` recipe's `llama-server` line; extend the Makefile comment: "-np 2 matches gate.slots: more server slots only contend for the same GPU."

- [ ] **Step 2: Validate** — `plutil -lint contrib/launchd/com.hm.rerank.plist` → OK; `make -n rerank-service` shows the substituted plist path.

- [ ] **Step 3: Reload and verify** — `make rerank-service`; poll `curl -s 127.0.0.1:8012/health` until `{"status":"ok"}`; `curl -s 127.0.0.1:8012/props | python3 -c 'import json,sys;print(json.load(sys.stdin)["total_slots"])'` → `2`; `hm status` shows `rerank ok`.

- [ ] **Step 4: Commit and land**

```bash
git add contrib/launchd/com.hm.rerank.plist Makefile
git commit -m "rerank-service: two server slots, matching gate.slots"
```

---

### Task 7: Load test and acceptance numbers

**Files:**
- Create: `scripts/loadtest.sh`
- Modify: `README.md` (new "Under load" subsection after "Baseline")

- [ ] **Step 1: Write the script** — `scripts/loadtest.sh`:

```bash
#!/usr/bin/env bash
# loadtest.sh [concurrency] [rounds] — fire N concurrent `hm query` calls over
# golden queries, R rounds; print per-call wall times, then p50/p95 and
# exit-code counts. Run with no hm sync going (check: pgrep -f 'hm sync').
set -uo pipefail
N=${1:-12}; R=${2:-3}; HM=${HM_BIN:-hm}
tmp=$(mktemp -d); trap 'rm -rf "$tmp"' EXIT
python3 - "$N" > "$tmp/q" <<'EOF'
import json, sys
n = int(sys.argv[1])
qs = [json.loads(l)["query"] for l in open("eval/golden.jsonl") if l.startswith('{"query"')]
for q in qs[:n]: print(q)
EOF
for r in $(seq 1 "$R"); do
  i=0
  while IFS= read -r q; do
    i=$((i+1))
    ( s=$(python3 -c 'import time;print(time.time())')
      HM_CALLER=loadtest "$HM" query --json "$q" > "$tmp/out.$r.$i" 2>/dev/null; c=$?
      e=$(python3 -c 'import time;print(time.time())')
      echo "$c $(python3 -c "print(round($e-$s,3))")" > "$tmp/t.$r.$i" ) &
  done < "$tmp/q"
  wait
done
cat "$tmp"/t.* | python3 -c '
import sys
rows=[l.split() for l in sys.stdin]
ts=sorted(float(t) for _,t in rows)
codes={}
for c,_ in rows: codes[c]=codes.get(c,0)+1
p=lambda q: ts[min(len(ts)-1,int(q*len(ts)))]
print("calls %d  p50 %.2fs  p95 %.2fs  max %.2fs  exit codes %s" % (len(ts), p(0.5), p(0.95), ts[-1], codes))'
grep -l '"reranked": false' "$tmp"/out.* 2>/dev/null | wc -l | xargs echo "degraded answers:"
```

`chmod +x scripts/loadtest.sh`.

- [ ] **Step 2: Run acceptance** (no sync running; reranker service up):
  - `./bin/hm eval` → query ≥ 0.876, change ≥ 0.636.
  - `scripts/loadtest.sh 1 10` → single-call p50 ≤ 1.2 s.
  - `scripts/loadtest.sh 12 3` → p95 ≤ 5 s, exit codes all `0` (no `3`), degraded count reported.
  - Start `hm sync` by hand, then immediately `scripts/loadtest.sh 12 1`: the sync report's `embedded` work happens after the burst (compare `hm status` queries line and the sync's stderr timestamps), and the sync still finishes inside its budget.
  - If p95 > 5 s: do not tune silently — record the numbers on the handoff bead and stop for a decision.

- [ ] **Step 3: README** — add under "Baseline":

```markdown
### Under load (2026-10-0X)

`scripts/loadtest.sh 12 3` with the reranker service (2 slots) and no sync running:
p50 <x>s, p95 <y>s, <d> of 36 answers unreranked, 0 busy. A single query: p50 <z>s.
`hm eval`: query <q>, change <c>. A sync started mid-burst embedded nothing until the
burst ended.
```

filled with the measured values (no placeholders committed).

- [ ] **Step 4: Commit and land**

```bash
git add scripts/loadtest.sh README.md
git commit -m "loadtest: 12 concurrent queries; README records the numbers under load"
```

---

### Task 8 (separate approval): om identifies itself and is switched on

Not part of this plan's execution. With the operator's explicit OK: in `~/gt/om/mayor/rig/internal/histctx/histctx.go` add `cmd.Env = append(os.Environ(), "HM_CALLER=om")` (om repo, its own review and landing), then add a `history_man` block to `~/.config/om/config.json` (operator config). Afterwards `hm status` should show `om` under "by caller" after the next om review.
