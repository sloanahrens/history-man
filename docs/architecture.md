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
