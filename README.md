# history-man (hm)

Town-wide personal knowledge base over beads, docs, om verdicts, and commit messages.
Sync pulls each source through its own tool (`bd`, the filesystem, `git`), chunks and
embeds it locally, and stores it in Postgres + pgvector. `hm query` returns reranked
parents with typed provenance. The CLI is the contract; om, the gastown sync plugin,
and a later MCP server are callers.

- Design: `docs/specs/2026-09-11-history-man-design.md`
- Plan: `docs/specs/2026-09-11-history-man-plan.md` (one task = one rig bead)
- Decisions: `docs/adr/` · Vocabulary: `CONTEXT.md`

## Install

```bash
brew install ollama && brew services start ollama
ollama pull qwen3-embedding:0.6b
brew install llama.cpp            # reranker runtime; see docs/spikes once M1 lands
make install                      # go install ./cmd/hm
hm up                             # starts Postgres (pgvector) on :5433, applies migrations
```

## Commands

`hm up` · `hm down` · `hm sync` · `hm reindex` · `hm query <text>` · `hm related <bead-id>` ·
`hm status` · `hm eval` — every command takes `--json`. Exit 0 success (empty result is
success), 2 execution error; `status` alone returns 1 when unhealthy or stale.

## Develop

`make build` · `make test` (Docker-backed: testcontainers Postgres; no model calls) ·
`make lint` (`go vet` + `gofmt`).

## Gastown

`contrib/gastown/deploy.sh --town ~/gt` installs the `hm-sync` plugin (15-minute cooldown;
checks `hm status`, then `hm sync`; never starts containers).
