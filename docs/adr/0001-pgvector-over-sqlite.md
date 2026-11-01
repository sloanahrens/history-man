# ADR 0001: pgvector in Postgres over SQLite + sqlite-vec

Source of record for this decision; also Appendix A of `docs/specs/2026-09-11-history-man-design.md`.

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
