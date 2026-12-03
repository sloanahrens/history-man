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

[internal/chunk/chunk.go](internal/chunk/chunk.go) splits a document's text into **children**, the pieces that are embedded and matched. A child is at most 1,600 bytes, plus a 200-byte tail carried over from the child before it, so a match near a boundary keeps its context. Splits prefer paragraph breaks, then sentence ends, then a hard cut. Sizes are in bytes, not tokens: the package assumes about four bytes per token and runs no tokenizer. When a query answers with a document, the answer is cut to at most 8,000 bytes around the matched child (`Window`, in the same file). The query path takes its limit from `MaxParent` in [internal/query/query.go](internal/query/query.go).

[internal/sync/sync.go](internal/sync/sync.go) is one ingestion pass. For each source and rig it lists the records and diffs the listing against the **cursor**, the stored update time and id that mark how far the last pass got. It fetches only the changed records, chunks them, and upserts the documents (inserts or updates them). Records the listing no longer holds become tombstones. Last, it embeds the children that still lack a vector. An empty listing is refused while live documents exist, so it cannot tombstone a whole rig. `hm sync --budget` stops taking new work after the given time and leaves the cursor for the next run. A document is re-chunked only when its content hash changes. Embedding runs in batches of 16 children and asks the GPU gate for batch work, so queries go first.

## The store (internal/store)

[internal/store/store.go](internal/store/store.go) is the only package that speaks SQL. Everything above it works in the types from [internal/model](internal/model/model.go). The database is Postgres, with the pgvector extension for the embedding vectors and a GIN index over a full-text column for keyword search. The schema comes from the [migrations](internal/store/migrations/0001_init.sql), applied in order: `0001_init.sql` creates `documents`, `chunks`, `chunk_embeddings` and `sync_cursors`; `0002_sync_attempts.sql` adds `sync_attempts`; and `0003_query_log.sql` adds `query_log`. [internal/store/migrate.go](internal/store/migrate.go) applies the migrations. Vector and text search are in [internal/store/search.go](internal/store/search.go). Writers of documents and vectors hold a session-level advisory lock ([internal/store/lock.go](internal/store/lock.go)), so two syncs, or a sync and a reindex, cannot run at once: the second one reports that the lock is held.
