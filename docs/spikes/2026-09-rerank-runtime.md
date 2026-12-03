# Spike: reranker runtime on the operator Mac (2026-09-11)

Question: which local runtime can score (query, document) pairs with
Qwen3-Reranker-0.6B, so that `hm query` can rerank from day one?

## Result

**`llama-server --reranking` with the ggml-org GGUF is the default reranker.** Ollama
cannot rerank with any Qwen3-Reranker GGUF it can pull today. `config.Default().Rerank`
stays `{provider: llamacpp, model: qwen3-reranker-0.6b, url: http://localhost:8012}`.

**Update 2026-10-20 (hm-75m): the default is now `jev+llamacpp`.** `config.Default().Rerank`
is `{provider: jev+llamacpp, model: jev-1.13.0}` with this llamacpp block as its fallback, so
every query reranks with Jev and the local server above answers when Jev cannot (no key file,
network failure, timeout, non-2xx). The hm-4ds eval earned it: recall@6 0.86 against 0.82, change
queries 0.68 against 0.55, for 130 calls costing 0.036 USD, about 0.03 cent a query. This is
the one thing hm now sends off the machine: each query's text and its candidate passages go to
TypeSafe. The key is `JEV_API_KEY` (gastown's `TYPESAFE_API_KEY` also works) in
`~/.config/gt/jev.env` (or `$XDG_CONFIG_HOME/gt/jev.env`), mode 0600. A config that names
`llamacpp` is unchanged and stays local, and the runtime below is still required, as the
fallback. `make eval-compare` reruns the comparison.

## Evidence

| Runtime | Model | Outcome |
|---|---|---|
| Ollama 0.33.3 `/api/generate` (+`logprobs`, official Qwen3 template, `raw`) | `dengcao/Qwen3-Reranker-0.6B:Q8_0` (only tag Ollama can pull; the library has no `qwen3-reranker`) | flat distribution — every top token −11.93 — no yes/no signal |
| llama.cpp 0.4.0 (b10809) `/v1/rerank` | `mradermacher/Qwen3-Reranker-0.6B-GGUF` Q8_0 (plain causal conversion, no `pooling_type`) | every score 0.0 — server warns "model default pooling_type is [-1], but [4] was specified" |
| llama.cpp 0.4.0 `/v1/rerank` | **`ggml-org/Qwen3-Reranker-0.6B-Q8_0-GGUF`** (`qwen3-reranker-0.6b-q8_0.gguf`, converted with the yes/no logit head as the classifier) | correct on 5/5 strict cases below |

Five cases, each one relevant document and two distractors; pass = relevant score strictly
above both distractors:

| Query | Scores (relevant, d1, d2) | Latency |
|---|---|---|
| dolt server hang on push | 1.000, 0.000, 0.000 | 73 ms |
| how does beads sync to the git remote | 0.998, 0.000, 0.000 | 51 ms |
| container slot protocol for docker-backed test suites | 1.000, 0.000, 0.000 | 55 ms |
| why did we choose postgres over sqlite | 0.996, 0.000, 0.000 | 39 ms |
| rerank model runtime on mac | 0.955, 0.000, 0.001 | 38 ms |

Metal, `-ngl 99`, host load-1 ≈ 50 at the time. A 30-candidate rerank should cost well
under a second.

Lesson recorded in the harness: the first check called the all-zero run "OK" because
`s[0] == max(s)` holds when every score is equal. Rerank tests must assert strict
separation (`relevant > max(distractors)`), never equality with the max.

## Runtime setup

```bash
brew install llama.cpp                               # 0.4.0 at time of writing
mkdir -p ~/.cache/hm/models && cd ~/.cache/hm/models
curl -sL -o qwen3-reranker-0.6b-q8_0.gguf \
  https://huggingface.co/ggml-org/Qwen3-Reranker-0.6B-Q8_0-GGUF/resolve/main/qwen3-reranker-0.6b-q8_0.gguf
llama-server --reranking -m ~/.cache/hm/models/qwen3-reranker-0.6b-q8_0.gguf \
  --host 127.0.0.1 --port 8012 -ngl 99
curl -s localhost:8012/v1/rerank -d '{"query":"dolt hang","documents":["dolt server hung on push","banana bread"]}'
```

llama.cpp ships no service; `make rerank-serve` runs the command above in the foreground
(with the batch and memory flags in the README) and `make rerank-service` installs it as a
launchd login job.

## Provider contract confirmed

`POST /v1/rerank {"model","query","documents":[...]}` →
`{"results":[{"index":i,"relevance_score":f}, ...]}` in **score order**, not document
order — the provider must sort by `index` before returning scores.
