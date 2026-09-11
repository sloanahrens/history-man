# history-man — domain vocabulary

Terms used in code, beads, and docs. When a term here and the code disagree, fix one.

- **Source** — a system hm ingests: beads, docs, verdicts, commits.
- **Document** — one retrievable parent unit from a source (a rendered bead, a doc file, a verdict, a commit).
- **Child** — a chunk of a document that is embedded and matched; recall returns the parent, never the child alone.
- **Provenance** — the typed reference from a hit back to its origin (bead field, doc heading, verdict finding, commit sha).
- **Recall** — a ranked list of parents with provenance for a query.
- **Sync** — incremental ingestion by cursor + content hash; never reads Dolt directly.
- **Tombstone** — a document whose source no longer exists, retained and excluded by default.
- **Kind** — `bead` | `doc` | `verdict` | `commit`.
- **Stale-model chunk** — a chunk with no embedding for the configured model; counted by `hm status`, rebuilt by `hm reindex`.

Decisions: `docs/adr/`. Design: `docs/specs/2026-09-11-history-man-design.md`. Plan: `docs/specs/2026-09-11-history-man-plan.md`.
