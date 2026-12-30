# How history-man works

history-man (`hm`) is the town's knowledge base over beads, docs, om review verdicts and
commit messages ([README.md](README.md)). A **source** is one system hm ingests. A sync
reads each source through that source's own tool (`bd`, the filesystem, `git`), renders
each record into a **document** (one retrievable parent unit), splits it into **children**
(the chunks that are embedded and matched), embeds each child with a local embedding model,
and writes documents, chunks and vectors to one Postgres database with pgvector and a
full-text index ([internal/sync/sync.go](internal/sync/sync.go), [internal/source/source.go](internal/source/source.go),
[internal/store/store.go](internal/store/store.go)). Ingestion is incremental: a cursor of
ids and update times finds new or changed records, a content hash skips unchanged ones, and
a record the source no longer lists becomes a **tombstone** rather than being deleted
([docs/specs/2026-09-11-history-man-design.md](docs/specs/2026-09-11-history-man-design.md)).
The CLI is the contract; om, the town's sync plugin and a later MCP server call it
([README.md](README.md)).

A **query** compiles its filters into one SQL predicate over document metadata, embeds the
query text, runs a vector search and a full-text search, and fuses the two ranked lists
with reciprocal rank fusion, keeping the best child per document
([internal/query/query.go](internal/query/query.go), [internal/rank/rrf.go](internal/rank/rrf.go)).
The fused documents are reranked by a cross-encoder on the matched passage; hits below
`min_score` are dropped; the answer is the whole document, windowed around the child that
matched, with **provenance** — the typed reference back to the bead field, doc heading,
verdict finding or commit sha that produced it ([CONTEXT.md](CONTEXT.md)). Embedding and
reranking sit behind a provider interface selected by configuration, so a model is a
setting rather than code ([internal/provider/provider.go](internal/provider/provider.go)).
When the reranker cannot get a GPU slot before the call's deadline, the query degrades to
the fused order and is marked `(unreranked: busy)` instead of failing
([internal/cli/cli.go](internal/cli/cli.go)).

```mermaid
flowchart LR
    subgraph sources[Sources]
        B[beads via bd]
        D[docs on disk]
        V[verdicts via git and bd]
        C[commits via git]
    end
    B --> SY[hm sync]
    D --> SY
    V --> SY
    C --> SY
    SY --> R[render document]
    R --> CH[split into children]
    CH --> EM[embed each child]
    EM --> DB[("Postgres<br/>documents + chunks + vectors<br/>pgvector and tsvector")]
    Q[hm query] --> QE[embed query text]
    Q --> F[compile filters]
    QE --> VS[vector search]
    F --> VS
    F --> TS[full-text search]
    DB --> VS
    DB --> TS
    VS --> RF[reciprocal rank fusion]
    TS --> RF
    RF --> RR[cross-encoder rerank]
    RR --> MS{below min_score?}
    MS -- yes --> DROP[drop the hit]
    MS -- no --> OUT[windowed document + provenance]
```

## The command line (cmd/hm, internal/cli)

[cmd/hm/main.go](cmd/hm/main.go) is the `hm` binary. It passes its arguments to `cli.Run` and exits with the code that returns. [internal/cli](internal/cli/cli.go) holds the commands. Each command registers under a name (`sync`, `query`, `related`, `context`, `status`, `reindex`, `eval`, `up`, `down`, `version`), receives its arguments already split, and reports failure as an `ExitError` that carries the exit code. The exit code is the contract: a caller reads the code rather than parsing a message. A `--json` flag switches output to JSON. Commands that touch data call `loadDeps` in [internal/cli/deps.go](internal/cli/deps.go), which reads the configuration, opens the store, and builds the sources and the embedder. `hm up` also applies the database migrations ([internal/cli/cmd_up.go](internal/cli/cmd_up.go)).

## The sources (internal/source)

A source is one of the systems hm reads. [internal/source/source.go](internal/source/source.go) defines what each source provides: `List` returns a cheap listing of ids and update times, which sync diffs against its cursor, and `Fetch` returns the full document for one changed id. The sources are wired in `sourcesFor` in [internal/cli/deps.go](internal/cli/deps.go).

- **beads** ([internal/source/beads](internal/source/beads/beads.go)) reads work beads through the `bd` command only, so it keeps working across bd schema migrations.
- **docs** ([internal/source/docs](internal/source/docs/docs.go)) reads `docs/**`, `CONTEXT.md` and anything else the configured globs name.
- **commits** ([internal/source/commits](internal/source/commits/commits.go)) makes one document per non-merge commit reachable from each repository's upstream ref. It reads git data and never fetches or writes.
- **verdicts** ([internal/source/verdicts](internal/source/verdicts/verdicts.go)) reads om review verdicts from git notes and from the MERGE REJECTION and LANDING RECORD blocks in work bead notes. It never fetches or writes.

[internal/source/beadref](internal/source/beadref/beadref.go) finds bead ids named in free text, such as commit messages and review notes. It counts an id only when its prefix belongs to a known tracker, so words like "read-only" are not taken for ids.

## Chunking and sync (internal/chunk, internal/sync)

[internal/chunk/chunk.go](internal/chunk/chunk.go) splits a document's text into **children**, the pieces that are embedded and matched. A child is at most 1,600 bytes, plus a 200-byte tail carried over from the child before it, so a match near a boundary keeps its context. Splits prefer paragraph breaks, then sentence ends, then a hard cut. Sizes are in bytes, not tokens: the package assumes about four bytes per token and runs no tokenizer. When a query answers with a document, the answer is windowed around the matched child (`WindowN`, in the same file): a command-line query cuts each body to 2,000 bytes by default (`DefaultMaxChars` in [internal/query/context.go](internal/query/context.go), changed by `--max-chars`); when a caller sets no limit, the cap is `MaxParent` (8,000 bytes) in [internal/chunk/chunk.go](internal/chunk/chunk.go).

[internal/sync/sync.go](internal/sync/sync.go) is one ingestion pass. For each source and rig it lists the records and diffs the listing against the **cursor**, the stored update time and id that mark how far the last pass got. It fetches only the changed records, chunks them, and upserts the documents (inserts or updates them). Records the listing no longer holds become tombstones. Last, it embeds the children that still lack a vector. An empty listing is refused while live documents exist, so it cannot tombstone a whole rig. `hm sync --budget` stops taking new work after the given time and leaves the cursor for the next run. A document is re-chunked only when its content hash changes. Embedding runs in batches of 16 children and asks the GPU gate for batch work, so queries go first.

## The store (internal/store)

[internal/store/store.go](internal/store/store.go) is the only package that speaks SQL. Everything above it works in the types from [internal/model](internal/model/model.go). The database is Postgres, with the pgvector extension for the embedding vectors and a GIN index over a full-text column for keyword search. The schema comes from the [migrations](internal/store/migrations/0001_init.sql), applied in order: `0001_init.sql` creates `documents`, `chunks`, `chunk_embeddings` and `sync_cursors`; `0002_sync_attempts.sql` adds `sync_attempts`; and `0003_query_log.sql` adds `query_log`. [internal/store/migrate.go](internal/store/migrate.go) applies the migrations. Vector and text search are in [internal/store/search.go](internal/store/search.go). Writers of documents and vectors hold a session-level advisory lock ([internal/store/lock.go](internal/store/lock.go)), so two syncs, or a sync and a reindex, cannot run at once: the second one reports that the lock is held.

## Query and reranking (internal/query, internal/rank, internal/provider, internal/model)

[internal/model/model.go](internal/model/model.go) holds the value types the packages pass between them: a `Document`, a `Hit` (one answer returned by a query), a `Filter` (the prefilter a query compiles to) and a `Kind` that says whether a document came from a bead, a doc, a verdict or a commit. A `Hit` records whether the reranker scored it (`Reranked`) and whether it was placed without scoring at all (`Synthetic`).

[internal/query/query.go](internal/query/query.go) is the recall path. It embeds the query text, runs a vector search for the 60 nearest chunks and a full-text search for the best 20, and fuses the two lists with [internal/rank/rrf.go](internal/rank/rrf.go). The fusion is reciprocal rank fusion: a chunk scores the sum of 1/(60 + its rank) over each list it appears in, and only the best chunk of each document is kept. The best 30 of the fused list go to the reranker. A **cross-encoder** is a model that reads the query and one passage together and returns a relevance score, which is slower than search but judges each pair more closely. Each passage is the document title plus the matched child, cut to 800 bytes. The final order sorts by the logit of the reranker's score (the log of its odds) plus four times the fused score relative to the best fused score, so retrieval agreement can outvote a small gap in the reranker's confidence. Hits below `MinScore` are dropped, copies of one doc (same path and text, in two repositories) are merged into the best-ranked one, and the best `limit` hits are returned, each with its body windowed around the matched child.

The query code never names a model. [internal/provider/provider.go](internal/provider/provider.go) defines an `Embedder`, which turns text into a vector, and a `Reranker`, which scores passages. Each backend registers under a name that the configuration uses. The backends are [llamacpp](internal/provider/llamacpp/llamacpp.go) (llama-server's `/v1/rerank` endpoint), [jev](internal/provider/jev/jev.go), a hosted model, and [ollama](internal/provider/ollama/ollama.go), which is implemented but not selected by default. The [fallback](internal/provider/fallback/fallback.go) reranker asks a primary and, when the primary fails for its own reasons, asks a second one. The default rerank provider is `jev+llamacpp`, which tries jev and falls back to llamacpp ([internal/config/config.go](internal/config/config.go)). [README.md](README.md) says which text leaves the machine on that path. When scrubbing is on, the jev client rewrites secrets in the query and passages before it posts them ([internal/provider/jev/scrub.go](internal/provider/jev/scrub.go)).

Two failures are kept apart. The GPU is shared, so an interactive rerank first takes a slot from [internal/gate/gate.go](internal/gate/gate.go), which lets queries go ahead of batch work such as sync. If no slot comes free, or the rerank would run past the call's deadline, the query returns the fused order with `Reranked` false instead of failing. A reranker that returns an error is never hidden that way: the error reaches the caller. A query also fails, with a message to run `hm sync` and `hm reindex`, when chunks exist but none has a vector for the current embedding model.

## Local services (internal/compose)

[internal/compose/compose.go](internal/compose/compose.go) runs the one service hm starts itself: Postgres with the pgvector extension, in a Docker container named `hm-postgres`. The Compose file ([internal/compose/docker-compose.yml](internal/compose/docker-compose.yml), the same as [docker-compose.yml](docker-compose.yml) at the root) is compiled into the binary, so `hm up` works from any directory. `hm up` starts the container, waits for its health check and applies the database migrations. `hm down` stops the container and keeps its data volume, so nothing is lost. The file sets a memory and CPU limit on the container. Ollama, which serves the embedding model, and the llama.cpp reranker are not started by hm. They are host programs that run beside it, and [internal/health](internal/health/health.go) reports whether they answer. The commands that start and stop all three are in the [README](README.md#install).

## Health and evaluation (internal/health, internal/eval)

[internal/health/health.go](internal/health/health.go) probes the model runtimes that hm depends on but never starts. A probe sends a GET to a runtime's health path (`/api/tags` for Ollama, `/health` for llama-server), and any answer outside the 2xx range means the runtime is not ready yet. Jev has no endpoint to probe, so its health is whether a usable API key file is present. For `jev+llamacpp` a missing key reads `key-missing` rather than `unreachable`, because the fallback still answers. A provider with nothing to reach reads `skipped`. `hm up` and `hm status` report the same statuses ([internal/status/status.go](internal/status/status.go)).

[internal/eval/eval.go](internal/eval/eval.go) measures retrieval against [eval/golden.jsonl](eval/golden.jsonl), a file written by hand. Each line is either a **query case**, a question with the ids that should answer it, or a **change case**, a landed commit range replayed through `hm context` with the beads it names. Each case gets a **recall@k**: the share of its expected ids that appear among the first k hits. `hm eval` (k defaults to 6) prints the mean for each kind of case. It has no pass threshold, because the number is what is being tracked, and a failed query stops the run rather than counting as a miss. `--baseline bd` scores the query cases with keyword search through `bd search` instead of hm, and `--scrub-compare` runs the cases with and without scrubbing in front of the reranker. `make eval-compare` runs the jev and llamacpp rerankers against each other.

`hm eval --record <file>` appends one JSON line per run, and holds the sync lock while it runs: a run that finds the lock held exits 3 and writes nothing. The line carries the run's figures, its question set and its k. The **baseline** is the median mean recall of the last 7 comparable records, meaning those with the same set and k that are neither dropped nor mixed. A run whose mean recall is below that median by more than `--margin` (default 0.03) is written with `"dropped": true` and exits 1. A **mixed** run, one the fallback reranker answered in part, is appended but not compared or used as a baseline, and exits 1. With no comparable record, nothing is compared and the run exits 0.

## State and configuration

hm keeps its state in three places. The Postgres data is in the named volume `hm-pgdata`, which the `hm-postgres` container mounts ([internal/compose/docker-compose.yml](internal/compose/docker-compose.yml)); `hm down` stops the container and keeps the volume. The configuration is `~/.config/hm/config.json`, or the file that `$HM_CONFIG` names ([internal/config/config.go](internal/config/config.go)). `~/.cache/hm/` holds the reranker model under `models/`, the reranker's log `rerank.log`, and the `paused` file that `make services-down` writes and `make services-up` removes ([scripts/services.sh](scripts/services.sh), [Makefile](Makefile)).

Each `query`, `related` and `context` call writes one `query_log` row: the command, the caller (`--caller`, default `$HM_CALLER`), the query text cut to 500 bytes, the outcome, the time spent waiting for the GPU gate, embedding, search and reranking, the total, and the hit count ([internal/cli/querylog.go](internal/cli/querylog.go), [migration 0003](internal/store/migrations/0003_query_log.sql)). A failed insert is warned about on stderr and does not change the call's result. `hm sync` deletes rows older than 30 days ([internal/cli/cmd_sync.go](internal/cli/cmd_sync.go)).

## What runs where

The gastown daemon runs two script plugins from [contrib/gastown/plugins](contrib/gastown/plugins). `hm-sync` runs every 60 minutes, with a 10-minute timeout: it runs `hm sync`, then prints `hm status`, and does nothing while `~/.cache/hm/paused` exists. It never starts containers. `hm-eval` runs once a day, with a 30-minute timeout: it runs `hm eval --record` against the town's `.runtime/hm-eval.jsonl`, and its exit code is eval's. [contrib/gastown/deploy.sh](contrib/gastown/deploy.sh) installs a plugin into a town (`--plugin hm-sync` is the default, `--plugin hm-eval` deploys the other) and writes a manifest of each file's sha256. With `--check` it reports each file as in-sync, drifted, hand-edited or missing, and exits 1 unless all are in sync. A deploy refuses a polecat worktree, a checkout whose HEAD is not on `origin/main`, and uncommitted changes under the plugin's directory. It stops at a hand-edited file unless `--force` is given.

## Build, test and release

`make build` compiles `bin/hm`, with the version from `git describe` set in the binary ([Makefile](Makefile)). `make test` runs the hygiene scan of tracked files, the Go tests (the database tests in [internal/store/testdb](internal/store/testdb/docker_test.go) need Docker), and the shell tests of the gastown plugin, deploy script, services and scripts. `make lint` runs `go vet`, a gofmt check and shellcheck on the tracked `.sh` files. `make gate` is `lint` plus `test`. The landing gate runs `make lint test` on the candidate tree that the landing worker pushes ([.forgejo/workflows/gate.yml](.forgejo/workflows/gate.yml), [docs/landing.md](docs/landing.md)), and `post-land.yml` runs `make gate` on each push to `main`. `make install` runs `go install` for `cmd/hm`, which puts the binary in the Go bin directory (`~/go/bin` unless `GOBIN` is set). `make eval-compare` is not part of the gate.
