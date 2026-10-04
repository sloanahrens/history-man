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
- **Verdict** — an om review, read from either place gastown records one: the git notes under `refs/notes/om` in a rig's `.repo.git`, or the MERGE REJECTION / LANDING RECORD blocks the landing worker appends to a work bead's notes (read through `bd`); a header plus one child per finding. Identity `<mr|landed>:<head_sha>`, or `<bead>:reject<n>` for an older block that names no head; copies of one git note on several commits are one verdict. Zero-finding git-note reviews are skipped.
- **Commit** — a non-merge commit reachable from a rig clone's origin ref (WIP, fixup, `Merge`, `land:` and `.beads/`-only commits skipped); identity is the full sha. hm reads the clone; it never fetches.
- **Context query** — what `hm context` builds from a change under review: touched paths, hunk symbols, commit subjects, prior finding titles, the beads it names, its patch id.
- **Via** — why a context hit is there: `ref` (a bead the change names, pinned), `path` (history on a touched path), `bead` (history that mentions a named bead), `semantic` (similar text). `hm related` uses `semantic`, `dep+semantic`, `dep`.
- **Change case** — an eval case replaying a real landed range through `hm context`.
- **Stale-model chunk** — a chunk with no embedding for the configured model; counted by `hm status`, rebuilt by `hm reindex`.

Decisions: `docs/adr/`. Design: `docs/specs/2026-09-11-history-man-design.md`. Plans: `docs/specs/2026-09-11-history-man-plan.md` (M1), `docs/specs/2026-09-29-history-man-m2-plan.md` (M2).
