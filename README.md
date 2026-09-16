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
ollama pull qwen3-embedding:0.6b          # embeddings — 1024-dim, POST /api/embed
brew install llama.cpp                    # llama-server — the reranker runtime
mkdir -p ~/.cache/hm/models && curl -sL -o ~/.cache/hm/models/Qwen3-Reranker-0.6B-ggml-Q8_0.gguf \
  https://huggingface.co/ggml-org/Qwen3-Reranker-0.6B-Q8_0-GGUF/resolve/main/qwen3-reranker-0.6b-q8_0.gguf
make install                              # go install ./cmd/hm
hm up                                     # starts Postgres (pgvector) on :5433, applies migrations
make rerank-serve                         # foreground llama-server --reranking on :8012
```

**Reranker.** `config.Default().Rerank` is `{provider: llamacpp, model: qwen3-reranker-0.6b,
url: http://localhost:8012}`. `make rerank-serve` runs `llama-server --reranking -m
~/.cache/hm/models/Qwen3-Reranker-0.6B-ggml-Q8_0.gguf --host 127.0.0.1 --port 8012 -ngl 99`
in the foreground (first call pays model load; a 3-document batch then costs 40-70 ms on
Metal). llama.cpp ships no service, so run it in a second terminal — a launchd plist is a
follow-up. `ollama` rerank over `/api/generate` is implemented but unselected: the spike
found it scores flat. Rationale, scored pairs and latency: `docs/spikes/2026-09-rerank-runtime.md`.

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
