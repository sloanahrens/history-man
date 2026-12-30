# history-man (hm)

Town-wide personal knowledge base over beads, docs, om review verdicts and commit
messages. Sync pulls each source through its own tool (`bd`, the filesystem), chunks
and embeds it locally, and stores it in Postgres + pgvector. `hm query` returns
reranked parents with typed provenance. The CLI is the contract; om, the gastown sync
plugin, and a later MCP server are callers.

Reranking is the one step that is not local by default: `hm` sends the query and its
candidate passages to Jev, a hosted API (see **Reranker** under Install for the cost and
how to keep everything on the machine with `{"rerank": {"provider": "llamacpp"}}`).

- Design: `docs/specs/2026-09-11-history-man-design.md` · Architecture: `docs/architecture.md`
- Decisions: `docs/adr/` · Vocabulary: `CONTEXT.md`

## Part of Gas Town

This repository is one part of Gas Town.

- [the whole system](https://github.com/sloanahrens/gastown/blob/main/docs/overview.md): start here.
- [gastown](https://github.com/sloanahrens/gastown): the orchestrator that runs the work and lands it.
- [organic-mechanic](https://github.com/sloanahrens/organic-mechanic): the reviewer whose verdicts hm indexes.
- [beads](https://github.com/sloanahrens/beads): the tracker whose records hm indexes.

## Install

```bash
brew install ollama && brew services start ollama
ollama pull qwen3-embedding:4b-q8_0       # embeddings — 2560-dim, POST /api/embed
brew install llama.cpp                    # llama-server — the reranker runtime
mkdir -p ~/.cache/hm/models && curl -sL -o ~/.cache/hm/models/Qwen3-Reranker-0.6B-ggml-Q8_0.gguf \
  https://huggingface.co/ggml-org/Qwen3-Reranker-0.6B-Q8_0-GGUF/resolve/main/qwen3-reranker-0.6b-q8_0.gguf
make install                              # go install ./cmd/hm → ~/go/bin/hm
make services-up                          # Postgres (hm up, migrations), Ollama, reranker service
hm sync && hm reindex                     # first sync is long: every bead fetched and embedded
```

**Services.** `make services-up` starts whatever is down of the three: Postgres
(`hm up`), Ollama (`brew services start ollama`) and the reranker launchd job
(`make rerank-service`), then exits 1 naming any that do not answer.
`make services-status` only checks. `make services-down` parks hm until the next
`services-up`: it pauses the hm-sync plugin (the file `~/.cache/hm/paused`, which
`run.sh` checks), stops Postgres, removes the reranker's login job, and stops Ollama
too with `ALL=1`; a reboot then starts nothing. Otherwise all three come back after a
reboot by themselves: Ollama and the reranker are login services, and Postgres
restarts with Docker Desktop unless `hm down` stopped it.

**Postgres** runs in Docker as `hm-postgres` (compose project `hm`, volume
`hm_hm-pgdata`). `hm down` stops it and keeps the volume, so a restart loses nothing.
The compose file gives it `mem_limit: 6g`, `memswap_limit: 6g` and `cpus: 4` (the town
rule for a central Postgres), so a recreated container keeps them; read them with
`docker inspect hm-postgres --format '{{.HostConfig.Memory}} {{.HostConfig.MemorySwap}} {{.HostConfig.NanoCpus}}'`
(6442450944 6442450944 4000000000). It is a long-lived service: gastown's container gate ignores it (it matches only
dolt/testcontainers/ryuk containers).

**Reranker.** `make rerank-serve` runs `llama-server --reranking` on the ggml-org GGUF
with `-ngl 99 -np 2 -b 4096 -ub 4096 -c 16384 --cache-ram 0` in the foreground (two slots, port 8012). The batch flags
matter: llama-server scores each (query, passage) pair as one sequence and rejects any
longer than its physical batch (default 512 tokens) with HTTP 500. `-c` and `--cache-ram`
are memory: by default llama-server sizes its KV cache to the model's 40960-token context
and keeps an 8 GiB prompt cache that reranking never reuses, 11-16 GB resident for the
0.6B model; with them, ~4 GB and the same scores. Tested on llama.cpp build 10809 (brew
0.4.0); a build without `--cache-ram` refuses to start, so `brew upgrade llama.cpp`. hm sends the matched passage — title
plus child, ≤ 800 bytes — never a whole parent. The first start after a reboot
compiles Metal shaders through macOS's `MTLCompilerService` and can take minutes under
load; later starts take seconds. llama.cpp ships no service; `make rerank-service` installs
`contrib/launchd/com.hm.rerank.plist` as one (log `~/.cache/hm/rerank.log`), and
`make rerank-serve` runs the same server in the foreground. `ollama` rerank is implemented but unselected: the spike found it scores
flat. Rationale, scored pairs and latency: `docs/spikes/2026-09-rerank-runtime.md`.

**Default reranker: Jev, with llamacpp as the fallback.** Out of the box `hm query` reranks
with Jev (`jev-1.13.0`) and falls back to the local llamacpp reranker above when Jev cannot
answer (decision 2026-10-20 on the hm-4ds eval: recall@6 0.86 against 0.82, change queries
0.68 against 0.55). **Jev is a hosted service: on every query the query text and up to 30
matched passages (title plus child, each cut to 800 characters) are posted to TypeSafe's `/v1/systemone`
— text leaves this machine.** That is the one behaviour change from the previous local-only
default; nothing but the rerank path talks to it, and a host that must stay offline names
llamacpp (end of this paragraph). The key is `JEV_API_KEY` (or gastown's `TYPESAFE_API_KEY`) in
`$XDG_CONFIG_HOME/gt/jev.env` or `~/.config/gt/jev.env`, mode 0600, read when a rerank runs.
Spend is capped: once the day's Jev calls (read from the usage ledger described below, since local midnight) reach
`rerank.daily_cap_usd` (default 0.50 USD, priced at `usd_per_billion_tokens`, default 42),
reranking falls back to llamacpp. A query costs about 0.03 cent: the eval's 130 Jev calls came to 0.036 USD. Each request appends
its token counts to `~/gt/.runtime/jev/usage.jsonl` (`$GT_TOWN_ROOT` moves the town) as caller
`hm-rerank`, so `gt jev spend` prices it. To stay fully local, name llamacpp:
`{"rerank": {"provider": "llamacpp"}}`; a config that already names it, or has a rerank block
with no provider, loads as the local reranker exactly as before.

`make eval-compare` runs `hm eval -k 6` over `eval/golden.jsonl` twice, once with jev alone and
once with llamacpp alone, and prints both recall lines and the cases where they differ. It needs
the key file and the host services up, exits non-zero if either run fails, and is not part of
the gate: run it weekly to check that Jev still earns its place.

**Scrubbing before Jev.** `"scrub": true` in the rerank block rewrites the query and every
passage before they are posted: private key blocks, Authorization and Bearer values, URL user
info, JWTs, vendor key prefixes (`sk-`, `ghp_`), `NAME=value` assignments whose name holds
key/token/secret/password/credential, base64 runs of 40+ characters that mix upper case, lower
case and digits (a single-case path or slug and a bare 40 or 64 character commit id are kept),
email addresses, and home directories (`/Users/<name>`, `/home/<name>` become `/~`). The
passage is scrubbed before it is cut to the reranker's 800-character window, so a secret that
crosses the cut cannot leave as a few characters no rule matches. It is off by default, and
with it off the request bytes are what they always were. The switch is only read for the hosted
provider: a llamacpp block, local either way, ignores it. `hm eval -k 6 --scrub-compare` runs
the golden set twice on the same index, unscrubbed and scrubbed, and prints both recall lines
and how many cases changed rank — no query or passage text — which is the measurement that
decides whether to turn it on. It refuses a local rerank block, where there is nothing to
scrub, a run whose rerank calls were answered by the `jev+llamacpp` fallback (the local fallback
never sees the switch, so two fallback runs would read as a free switch), and a run that made no
rerank calls at all.
`{"rerank": {"provider": "jev+llamacpp", "scrub": true}}` scrubs for the jev primary and not
for the local fallback.

`jev` alone, `{"rerank": {"provider": "jev", "model": "jev-1.13.0"}}` (no `url`; it posts to
TypeSafe's hosted `/v1/systemone`), sends the query and the 30 candidates a search scores (each cut to 800
characters; the provider itself accepts up to 40 of 1500 runes per request) in one request with
one Noul question per candidate, and the returned probabilities are the scores;
a failed jev call is then a failed rerank.

`jev+llamacpp` runs jev first and the local llamacpp reranker when jev cannot answer, so a
missing key file, a network failure, a timeout (4s) or a non-2xx from jev never fails a query:
`{"rerank": {"provider": "jev+llamacpp", "model": "jev-1.13.0", "rerank_fallback": {"provider": "llamacpp", "model": "qwen3-reranker-0.6b", "url": "http://localhost:8012"}}}`.
`rerank_fallback` is optional and defaults to exactly that llamacpp block; a partial block keeps
the default for what it leaves out. Each fallback writes one line to stderr naming jev, the
failure class (`no-key`, `daily-cap`, `connection-refused`, `timeout`, `http-5xx`, `http-4xx`, `network`,
`error`), the milliseconds jev took and the fallback that answered. `hm status` and `hm up` show
both rows (`rerank jev ok   fallback llamacpp ok`, JSON `rerank` and `rerank_fallback`): jev reads
`ok` when a usable key file is there and `key-missing` when not, which `hm status` reports as a
warning; a fallback that is down is a warning while jev can answer and a problem when it cannot.
This is the default config.

## Config

`~/.config/hm/config.json` (or `$HM_CONFIG`); every key is optional and defaults as
shown. `hm` never reads the file's absence as an error.

```json
{
  "database_url": "postgres://hm:hm@localhost:5433/hm",
  "town_root": "~/gt",
  "extra_repos": ["~/.claude"],
  "exclude_rigs": [],
  "doc_globs": ["docs/**/*.md", "CONTEXT.md"],
  "embed":  {"provider": "ollama",   "model": "qwen3-embedding:4b-q8_0", "url": "http://localhost:11434", "dim": 2560,
             "query_prefix": "Instruct: Given a web search query, retrieve relevant passages that answer the query\nQuery:"},
  "rerank": {"provider": "jev+llamacpp", "model": "jev-1.13.0",
             "rerank_fallback": {"provider": "llamacpp", "model": "qwen3-reranker-0.6b", "url": "http://localhost:8012"},
             "scrub": false, "daily_cap_usd": 0.5, "usd_per_billion_tokens": 42},
  "sync_interval": "15m",
  "min_score": 0.05
}
```

Rigs come from the registry in `<town_root>/mayor/town.json` (`<town_root>/rigs.json` for a town that has not migrated); each is read at `<town_root>/<rig>/mayor/rig`.
`extra_repos` adds non-rig roots. `HM_BD` overrides the `bd` binary. Vectors are stored
per embed model, so changing `embed.model` needs an `hm sync` (to embed) and
`hm reindex` (to index); until the sync, `hm query` exits 2 naming the fix rather than
answering from full-text search alone.

`embed.query_prefix` is prepended to queries, never to stored chunks, before embedding.
The default is Qwen3-Embedding's instruction, which lifted recall@6 from 0.890 to 0.940
(measured with the 0.6B embedder);
it applies only while `embed.model` is a `qwen3-embedding` model, unless you set
`query_prefix` yourself (`""` turns it off).

## Commands

Every command takes `--json`. Exit 0 is success (an empty result, or a degraded one, is
success), 2 an execution error (unreachable database or provider, bad flags or input, bd
failing for every rig, a reranker that is down or misbehaves); only `status` uses 1. A sync
where one rig's source failed exits 0 — the next run retries it — and `hm status` shows that
rig as failing (exit 1).

`query`, `context` and `related` also use exit 3 (busy): the call's `--deadline` (8 s for
`query` and `related`, 20 s for `context`) passed before there was anything worth returning,
i.e. before even the query could be embedded. Past the deadline a rerank that never got a
GPU slot, or one that outran the deadline, is not an error: the call degrades — it answers
unreranked (fused retrieval order and score) and exits 0. A reranker that fails outright is
still exit 2, under a deadline or not.

A hit is a parent (windowed to `--max-chars` bytes, default 2000, around the match) with typed provenance:

```json
{"rank": 1, "score": 0.97, "kind": "bead", "rig": "hm", "id": "hm-e8v", "title": "…", "body": "…",
 "truncated": false, "reranked": true, "synthetic": false,
 "provenance": {"rig": "hm", "id": "hm-e8v", "updated_at": "…"},
 "child_provenance": {"field": "acceptance"}}
```

`reranked` is true when the cross-encoder scored the hit. `synthetic` is true for a hit
placed without scoring — a bead a change names or an MR verdict pinned for it (`context`,
`via: ref|mr`), or a dependency neighbour (`related`, `via: dep`); its `score` is 0. A hit
that is `reranked: false` and `synthetic: false` is degraded: the GPU was busy, so the
order and score are retrieval's fused rank alone. Text output heads such a call with
`(unreranked: busy)`.

Docs carry `{"repo", "path", "commit"}` and a child `{"heading"}`. Verdicts carry
`{"rig", "mr", "reviewed_sha", "commit"}` (`commit`: a landed commit carrying the note,
when reachable) and a child `{"finding_id"}`; `mr` is usually a wisp id that is gone
after merge, so lean on `reviewed_sha` and `commit`. Commits carry `{"repo", "sha",
"paths"}`.

**Sources and freshness.** Verdicts come from two places: the historical git notes under
`refs/notes/om` in `<town>/<rig>/.repo.git` (no new ones are written — the refinery that
produced them is deleted), and the `MERGE REJECTION` and `LANDING RECORD` blocks the
landing worker records on work beads, which is the current source. Commits come from that
same store's `origin/HEAD` (`mayor/rig` only fetches main), not from each rig clone's. A
rig with no `.repo.git` falls back to its clone's own `.git`. hm reads these and never
fetches. Commit history is as fresh as the town's last fetch of `.repo.git`, not as old as
any clone; `hm status` still warns when a clone has gone a day unfetched. Documents of a rig no longer in the config stay in the store but are answered only when `hm query --rig <rig>` names it (`hm related --rig` picks the bead's rig and does not unlock them).

| Command | What it does |
|---|---|
| `hm up` / `hm down` | start (and migrate) / stop Postgres; `up` reports each runtime as `{status: ok\|unreachable\|skipped, …}` |
| `hm sync [--rig r] [--source beads\|docs\|commits\|verdicts]` | incremental sync: list, fetch changed, chunk, upsert, tombstone what the listing no longer holds, embed. One rig's source failing is reported and the run continues; a database error, or a source failing on every rig, is exit 2 |
| `hm reindex` | embed pending chunks for the current model, then build its HNSW index |
| `hm query [filters] <text>` | hybrid vector top-60 + full-text top-20 (any word of the text matches; no phrase or `-term` syntax), reciprocal rank fusion, rerank, then order by the reranker's logit plus retrieval agreement; top `--limit` (6) parents with provenance, identical documents in two repos collapsed. Filters (repeatable): `--rig --kind --status --label --path --type`; also `--priority n`, `--since/--until` (RFC3339 or YYYY-MM-DD), `--min-score`, `--include-deleted` |
| `hm context --diff <file\|-> [--bead id] [--branch b] [-C dir --range base..head] [--prior-findings f] [--limit 6] [--max-chars 2000]` | related history for a change under review: the beads it names (pinned, `via: ref`), verdicts and commits on the paths it touches (`path`) or mentioning its beads (`bead`), then similar text (`semantic`); at most three per kind. JSON is `{"query": {...}, "hits": [...]}`. Verdicts on the same patch id and the range's own commits are excluded. om calls it (om-sfm) |
| `hm related [--rig r] [--limit n] <bead-id>` | work near a bead, tagged `dep+semantic`, `semantic`, or `dep` (a 1-hop dependency that did not score) |
| `hm status` | database and schema, per (source, rig) last sync / failing / stale, stale-model chunks, index, runtimes; `problems[]` (unhealthy, exit 1) and `warnings[]` |
| `hm eval [--golden eval/golden.jsonl \| --builtin] [--k 6] [--record file] [--margin 0.03]` | recall@k per golden case, per type (`query`, `change`) and overall; no threshold. Exit codes: 0 scored (and, with `--record`, not dropped); 1 a `--record` run recorded as dropped, or one whose `rerank_fallback` is above 0 (its result still prints); 2 usage (including a `--margin` that is not 0 through 1), a service down, a failed query, a lock error, or an unreadable or malformed `--record` file; 3 deferred behind a running sync or reindex, nothing written. A change case `{"change": "<rig>:<base>..<head>", "expected": [...]}` replays a real range through `hm context`. `--record file` appends one JSON line per run (file created if missing; scores the built-in cases unless `--golden` is given): `date` (UTC, RFC 3339), `cases`, `set` (the question set's id, `eval.SetID`: a SHA-256 over each case's query, change, beads, expected ids and filters, in order, with line numbers left out), `k`, `mean_recall`, `seconds`, `rerank_primary` and `rerank_fallback` (the reranker's calls answered by each provider; 0 when it reports no counts). `--record` holds the sync lock for the whole run, so no sync or reindex runs beside it: a run that finds one running exits 3 and writes nothing, and a `hm sync` that starts during the run reports `skipped`. A failed run, an unwritable file or a record file with a line that does not parse (the message names the file and the line) exits 2 and adds no line. The baseline is the median `mean_recall` of the last 7 comparable lines: those not marked `dropped` or mixed, with the same `set` and `k` as the run (fewer than 7 use what there is; with an even count, the mean of the two middle values). A line with no `set`, written before sets existed, is never comparable. A run below that median minus `--margin` (default 0.03) is appended with `"dropped": true` and exits 1, and a run at exactly the margin is not dropped. A run with no comparable line is the first baseline and is not dropped; when the file holds other lines, stderr says that no earlier record has this question set and k, so nothing was compared. A run with `rerank_fallback` above 0 mixed two rerankers: it is appended without `"dropped"`, is never the baseline, is not compared, and exits 1 naming the fallback's calls. It takes no `--baseline` or `--scrub-compare` |

## Quality and load

`hm eval` scores `eval/golden.jsonl`, a manual benchmark over the real town (its ids assume
that town, so it cannot run in CI). Re-run it after any model or pipeline change. Last
recorded readings (query = 63 query cases, change = 11 replayed reviews):

| Date | Setup | query recall@6 | change recall@6 |
|---|---|---|---|
| 2026-10-04 | llamacpp reranker, 4B embedder | 0.887 | 0.636 |
| 2026-10-20 | Jev reranker vs llamacpp (hm-4ds) | 0.86 vs 0.82 (all cases) | 0.68 vs 0.55 |

Against an idealized `bd search` keyword agent (`hm eval --baseline bd`, told which rig holds
the answer) the 2026-09-30 reading was 0.62 for `bd` at 14 calls and ~1.7 MB read per case,
against 0.95 for `hm query` at 1 call and ~31 KB.

Choices behind the defaults: the 4B embedder fixed paraphrased queries whose answer never
reached the reranker (a full re-embed takes about an hour; it needs `halfvec` indexing since
pgvector's `vector` HNSW stops at 2000 dimensions); a larger reranker added latency only;
full-text search takes any word of the query, vector search runs at `ef_search` 1000, and
hits sort by reranker logit plus 4 x the relative fused score.

Under 12 concurrent callers (`scripts/loadtest.sh 12 3`; `... 12 3 context` drives
`hm context`) the 8 s default deadline degraded 16 of 36 answers to unreranked and none
failed (p95 7.5 s, 2026-10-05). A single query takes about 1.2 s.

## Develop

`make build` · `make test` (Docker-backed: one testcontainers Postgres per test binary,
a fresh database per test; no model calls; also the shell tests for the plugin and `scripts/services.sh`) ·
`make lint` (`go vet` + `gofmt` + `shellcheck`; `brew install shellcheck`). In the town, run the suite under the container gate:
`gt slot run --role hm/crew/<you> -- make test`. CI is the Forgejo gate on the control cluster, and GitHub gets main by promotion only.

After changing one source's rendering, bump that source's `Version()` (beads, verdicts):
the next sync re-fetches that source's documents, and only those whose text changed get new
chunks and vectors. After changing unit splitting or the chunker, which touch every source,
bump `sync.PipelineVersion`: the next sync re-processes every document once. Install the
new `hm` before that sync, or the plugin's older `hm` and yours will undo each other's
re-renders every run.

Changing what a source *lists* needs the same install, for the same reason: a sync
tombstones the ids a listing no longer holds and revives the ones it does, so the plugin's
older `hm` lists a dropped id again and the next sync brings the document back.

## Gastown

`contrib/gastown/` holds the `hm-sync` script plugin (every 60 minutes: `hm sync`, then
`hm status` for the receipt; the run fails when the sync fails or on the second unhealthy status in a row, including one caused by a single failing rig) and `deploy.sh`,
which installs it with a manifest and checks it for drift. See
`contrib/gastown/README.md`.
