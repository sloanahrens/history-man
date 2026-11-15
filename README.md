# history-man (hm)

Town-wide personal knowledge base over beads, docs, om review verdicts and commit
messages. Sync pulls each source through its own tool (`bd`, the filesystem), chunks
and embeds it locally, and stores it in Postgres + pgvector. `hm query` returns
reranked parents with typed provenance. The CLI is the contract; om, the gastown sync
plugin, and a later MCP server are callers.

Reranking is the one step that is not local by default: `hm` sends the query and its
candidate passages to Jev, a hosted API (see **Reranker** under Install for the cost and
how to keep everything on the machine with `{"rerank": {"provider": "llamacpp"}}`).

- Design: `docs/specs/2026-09-11-history-man-design.md`
- Plans: `docs/specs/2026-09-11-history-man-plan.md` (M1),
  `docs/specs/2026-09-29-history-man-m2-plan.md` (M2; one task = one rig bead)
- Decisions: `docs/adr/` · Vocabulary: `CONTEXT.md`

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
with `-ngl 99 -b 4096 -ub 4096 -c 16384 --cache-ram 0` in the foreground. The batch flags
matter: llama-server scores each (query, passage) pair as one sequence and rejects any
longer than its physical batch (default 512 tokens) with HTTP 500. `-c` and `--cache-ram`
are memory: by default llama-server sizes its KV cache to the model's 40960-token context
and keeps an 8 GiB prompt cache that reranking never reuses, 11-16 GB resident for the
0.6B model; with them, ~4 GB and the same scores. Tested on llama.cpp build 10809 (brew
0.4.0); a build without `--cache-ram` refuses to start, so `brew upgrade llama.cpp`. hm sends the matched passage — title
plus child, ≤ 2400 bytes — never a whole parent. The first start after a reboot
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
A query costs about 0.03 cent: the eval's 130 Jev calls came to 0.036 USD. Each request appends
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
failure class (`no-key`, `connection-refused`, `timeout`, `http-5xx`, `http-4xx`, `network`,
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
             "scrub": false},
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
any clone; `hm status` still warns when a clone has gone a day unfetched.

| Command | What it does |
|---|---|
| `hm up` / `hm down` | start (and migrate) / stop Postgres; `up` reports each runtime as `{status: ok\|unreachable\|skipped, …}` |
| `hm sync [--rig r] [--source beads\|docs]` | incremental sync: list, fetch changed, chunk, upsert, tombstone what the listing no longer holds, embed. One rig's source failing is reported and the run continues; a database error, or a source failing on every rig, is exit 2 |
| `hm reindex` | embed pending chunks for the current model, then build its HNSW index |
| `hm query [filters] <text>` | hybrid vector top-60 + full-text top-20 (any word of the text matches; no phrase or `-term` syntax), reciprocal rank fusion, rerank, then order by the reranker's logit plus retrieval agreement; top `--limit` (6) parents with provenance, identical documents in two repos collapsed. Filters (repeatable): `--rig --kind --status --label --path --type`; also `--priority n`, `--since/--until` (RFC3339 or YYYY-MM-DD), `--min-score`, `--include-deleted` |
| `hm context --diff <file\|-> [--bead id] [--branch b] [-C dir --range base..head] [--prior-findings f] [--limit 6] [--max-chars 2000]` | related history for a change under review: the beads it names (pinned, `via: ref`), verdicts and commits on the paths it touches (`path`) or mentioning its beads (`bead`), then similar text (`semantic`); at most three per kind. JSON is `{"query": {...}, "hits": [...]}`. Verdicts on the same patch id and the range's own commits are excluded. om calls it (om-sfm) |
| `hm related [--rig r] [--limit n] <bead-id>` | work near a bead, tagged `dep+semantic`, `semantic`, or `dep` (a 1-hop dependency that did not score) |
| `hm status` | database and schema, per (source, rig) last sync / failing / stale, stale-model chunks, index, runtimes; `problems[]` (unhealthy, exit 1) and `warnings[]` |
| `hm eval [--golden eval/golden.jsonl] [--k 6]` | recall@k per golden case, per type (`query`, `change`) and overall; no threshold, exit 0. A change case `{"change": "<rig>:<base>..<head>", "expected": [...]}` replays a real range through `hm context` |

## Baseline

`hm eval` over `eval/golden.jsonl`: 50 hand-written queries against the first full-town
sync (2026-09-29: 2011 beads, 367 docs, 21337 chunks), all with the query prefix. Query
time is the mean of three warm queries on an otherwise idle M-series Mac.

| Embedder | Reranker | recall@6 | query |
|---|---|---|---|
| qwen3-embedding:0.6b | Qwen3-Reranker-0.6B Q8_0 | 0.94 | 0.55 s |
| qwen3-embedding:0.6b | Qwen3-Reranker-4B Q8_0 | 0.96 | 2.5 s |
| **qwen3-embedding:4b-q8_0** | **Qwen3-Reranker-0.6B Q8_0** | **1.00** | **0.56 s** |
| qwen3-embedding:4b-q8_0 | Qwen3-Reranker-4B Q8_0 | 1.00 | 2.5 s |

The defaults are the bold row. The larger embedder is what fixed the three misses
(paraphrased queries whose answer never reached the reranker's 30 candidates); a larger
reranker then adds nothing but latency. Costs of the 4B embedder: sync embeds ~325 chunks
a minute (a full re-embed takes about an hour; an incremental sync, seconds), Ollama holds
it at ~8 GB while loaded, and it needs `halfvec` indexing (pgvector's `vector` HNSW stops
at 2000 dimensions).

Most of the residual misses before the switch were near-duplicate beads, not bad ranking.

**Against plain `bd search` (2026-09-30).** `hm eval --baseline bd` scores the 63 query
cases with an idealized keyword agent: for each content word of the query it runs
`bd search <word>` and `bd list --brief --desc-contains <word>` (all statuses) in the
answer's rig, then ranks by how many distinct words a bead matched. Change cases have no `bd` equivalent and are skipped.

| | recall@6 | calls per case | bytes read per case |
|---|---|---|---|
| `bd` keyword agent | 0.62 | 14.4 | ~1.7 MB |
| `hm query` | 0.95 | 1 | ~31 KB |

The baseline is generous (it is told which rig holds the answer), and `bd search` has no
`--brief`, so its bytes are an upper bound on what an agent would read. `hm` bytes are
the indented JSON `hm query --json` prints.

Some golden answers are docs, commits or om verdicts, which `bd` cannot return at all. On the
46 cases whose expected answers are all beads, the keyword agent scores 0.83 and `hm` 1.00,
so the gap is about 0.17 of recall on bead questions and a cost of 14 calls, not 1.

**M2 cases (2026-09-29).** 13 query cases whose answer is an om verdict or a commit, and
11 change cases that replay a real review follow-up (the fix commit's range) through
`hm context`, expecting the earlier `request_changes` verdict it answered. Same defaults,
after the first commits and verdicts sync (1846 commits, 586 verdicts):

| cases | n | recall@6 |
|---|---|---|
| query (50 original + 13 new) | 63 | 0.90 (new: 8/13) |
| change | 11 | 0.45 |
| all | 74 | 0.84 |

Since then: verdict titles lead with their most severe finding (new query cases 9/13), and
an MR a follow-up names pins that MR's verdicts (change 0.45 → 0.55). At `0ffaaeb`:
query 0.90, change 0.55, all 0.85.

Then ranking (hm-1g5.12): the reranker's 0.99+ scores are confident, not tied (0.99 vs
0.9996 is logit 4.6 vs 7.9), and it is confidently wrong on near-duplicates, such as a
commit that restates its bead. Hits now sort by logit + 4 × relative fused retrieval
score, from 60 candidates per retriever instead of 30. Query recall 0.905 → **0.937**,
the same at every blend weight from 3 to 8. Change recall 0.545 → 0.682 at weight 4, but
it moves with the weight (one of 11 cases flipping), so treat it as noise. Query time
0.83 s → 1.2 s. 100 candidates reached 0.952 at 1.8 s; not taken. A hit's `score` is
still the reranker's own, so it no longer strictly falls with `rank`; order by `rank`.

Then retrieval itself (2026-09-30). Full-text search required every query word, so 46 of
63 golden queries matched nothing and "hybrid" was vector-only; it now takes any word,
ranked with length normalization, and the expected answer reaches its top 60 for 47 of
65 answers instead of 12. Only its top 20 enter fusion: at 60, long wordy beads rode the
blend over the answer. Vector search ran at pgvector's default `ef_search` of 40 for 60
candidates and kept 0.964 of the exact top 60 (worst query 0.717); it now runs at 1000
(~30 ms). Query recall 0.937 → **0.952**, change 0.682, all **0.912**; warm query time
1.95 s → 1.3 s, since fewer candidates reach the reranker.

Then the reviews ingested twice (hm-vxc, 2026-10-04). hm-1g5.13 made the source read the
reviews land records on work beads as well as the git notes the refinery wrote, and one
review is one document when the block names the head om read — but a rejection land wrote
before it recorded a Head keeps an id of its own (`<bead>:reject1`), so 63 reviews the
notes already held entered the store a second time. A change's six hits are mostly the
beads and commits the change names, and the copy took the slot the answer needed: one
change case and one query case scored 0. A block is now matched to a git note by the head
it read or, when it names no head, by its MR together with the ids om derives from the
findings it reports, and the git note — which carries those ids, the prior-findings ledger
and the patch id — is the record listed. Change recall 0.545 → **0.636** (the case
recovered is `gastown:d5d6f65..8eab793`), query 0.876 → **0.887**, all **0.861** —
measured 2026-10-04 against a copy of the town's store synced with the fix.

The golden file is a manual benchmark over the real town, not a test fixture: it cannot
run in CI, and its ids assume that town. It stays strict so the number compares models,
not judgement calls; re-run `hm eval` after any model or pipeline change.

### Under load (2026-10-04)

`scripts/loadtest.sh 12 3` with the reranker service (2 slots) and no sync running:
p50 3.0–3.8 s and p95 4.5–4.6 s over three runs, 24 of 36 answers unreranked, 0 busy.
The unreranked answers are the 5 s deadline (the default then; 8 s since 2026-10-05) degrading rather than queueing, not errors —
every exit code was 0. One run taken while unrelated host load was high reached p95
5.05 s. A single query: p50 1.22 s over 20 calls.

Deadline sweep (2026-10-05, same script, sync paused, 3 rounds): at 6 concurrent callers
the 5 s default degraded 6 of 18 answers (p50 3.55 s, p95 5.06 s) and `--deadline 8s`
degraded none (p50 4.12 s, p95 7.26 s); at 12 callers 5 s degraded 24 of 36 and 8 s
16 of 36 (p95 7.49 s). Every exit code was 0. The default for `query` and `related` is
therefore 8 s; `context` keeps 20 s. `scripts/loadtest.sh` drives `hm query`;
`scripts/loadtest.sh 12 3 context` drives `hm context` over recent landings, and `hm
context` is not yet measured under load.

`hm eval`: a first reading taken at the time of the load run was query 0.88, change 0.55
(change under its ≥ 0.636 budget). The cause was not the ranking: duplicated verdicts
(fixed by hm-vxc) were crowding the answers out. With that fix installed and the store
re-synced it reads query 0.89 / change 0.64 (2026-10-04, unchanged on 2026-10-05), inside
both budgets.

A sync started 3 s before a 12-way burst finished in 78 s inside its 2 m budget,
embedding 236 chunks with no failures. `hm sync` prints no per-batch timestamps, so how
much it deferred during the burst is not visible in its log.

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

`contrib/gastown/` holds the `hm-sync` script plugin (every 15 minutes: `hm sync`, then
`hm status` for the receipt; the run fails only when the sync does) and `deploy.sh`,
which installs it with a manifest and checks it for drift. See
`contrib/gastown/README.md`.
