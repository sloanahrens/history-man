VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -X github.com/sloanahrens/history-man/internal/cli.Version=$(VERSION)

# Reranker runtime. llama.cpp ships no service, so rerank-serve runs llama-server
# in the foreground; keep the port in step with config.Default()'s rerank.url.
RERANK_MODEL ?= $(HOME)/.cache/hm/models/Qwen3-Reranker-0.6B-ggml-Q8_0.gguf
RERANK_PORT  ?= 8012
RERANK_GGUF_URL := https://huggingface.co/ggml-org/Qwen3-Reranker-0.6B-Q8_0-GGUF/resolve/main/qwen3-reranker-0.6b-q8_0.gguf

.PHONY: build test test-contrib lint gate install clean eval-compare rerank-serve rerank-service rerank-service-remove services-up services-down services-status
build:
	go build -ldflags "$(LDFLAGS)" -o bin/hm ./cmd/hm
test: test-contrib
	# The tree scan lists its files with git ls-files, and the Go test cache
	# cannot see that subprocess output, so this package runs uncached as its
	# own step.
	go test -count=1 ./internal/hygiene
	go test ./... -count=1
# The gastown plugin's shell: run.sh against a fake hm, deploy.sh against a
# scratch town (its write path runs only from a clean checkout on main).
test-contrib:
	bash contrib/gastown/plugins/hm-sync/run_test.sh
	bash contrib/gastown/deploy_test.sh
	bash scripts/services_test.sh
	bash scripts/loadtest_test.sh
	bash scripts/eval_compare_test.sh
lint:
	go vet ./...
	@out="$$(gofmt -l . 2>&1)" && test -z "$$out" || { echo "$$out"; exit 1; }
	shellcheck -S warning $$(git ls-files '*.sh')
# The landing gate's command, kept in step with gate.yml by internal/ci.
gate: lint test
# hm eval -k 6 over eval/golden.jsonl twice, rerank jev alone then llamacpp
# alone: both recall lines and the cases where they differ. Needs the jev key
# file, Postgres, Ollama and the reranker up; exits non-zero if either run fails.
# Not part of the gate. Run it weekly.
eval-compare: build
	HM_BIN=bin/hm GOLDEN=eval/golden.jsonl K=6 bash scripts/eval_compare.sh
install:
	go install -ldflags "$(LDFLAGS)" ./cmd/hm
clean:
	rm -rf bin

# Foreground llama-server on the ggml-org GGUF — the reranker the spike chose.
# Ctrl-C stops it. Set RERANK_MODEL to use a differently named file.
# -b/-ub: llama-server scores each (query, document) pair as one sequence and
# rejects any longer than the physical batch (default 512 tokens); hm query
# sends title + matched passage, well under 4096.
# -c/--cache-ram: memory. The default context is the model's full 40960 tokens
# and llama-server keeps an 8 GiB prompt cache; together 11-16 GB resident for
# the 0.6B model (20 GB for the 4B). A
# rerank pair is at most 4096 tokens, and no two queries share a prompt, so a
# 16384-token context and no prompt cache lose nothing.
# -np 2 matches gate.slots: more server slots only contend for the same GPU.
# Tested on llama.cpp build 10809; builds without --cache-ram reject it
# (upgrade: brew upgrade llama.cpp).
rerank-serve:
	@test -f "$(RERANK_MODEL)" || { \
		echo "rerank model not found: $(RERANK_MODEL)" >&2; \
		echo "download it with:" >&2; \
		echo "  curl -sL -o '$(RERANK_MODEL)' '$(RERANK_GGUF_URL)'" >&2; \
		exit 1; \
	}
	llama-server --reranking -m "$(RERANK_MODEL)" --host 127.0.0.1 --port $(RERANK_PORT) -ngl 99 -np 2 -b 4096 -ub 4096 -c 16384 --cache-ram 0

# The reranker as a login service (launchd): installs the plist with $HOME filled in
# and (re)loads it. Stop any foreground `make rerank-serve` first; both want the port.
RERANK_PLIST := $(HOME)/Library/LaunchAgents/com.hm.rerank.plist
rerank-service:
	@test -f "$(RERANK_MODEL)" || { echo "rerank model not found: $(RERANK_MODEL) (see rerank-serve)" >&2; exit 1; }
	sed 's|__HOME__|$(HOME)|g' contrib/launchd/com.hm.rerank.plist > $(RERANK_PLIST)
	-launchctl bootout gui/$$(id -u)/com.hm.rerank 2>/dev/null
	launchctl bootstrap gui/$$(id -u) $(RERANK_PLIST)
rerank-service-remove:
	-launchctl bootout gui/$$(id -u)/com.hm.rerank
	rm -f $(RERANK_PLIST)

# All three host services: Postgres (hm up), Ollama, the reranker. up and status
# exit non-zero naming any that do not answer. down parks hm until the next up:
# it pauses the hm-sync plugin (~/.cache/hm/paused), stops Postgres, removes the
# reranker's login job, and stops Ollama only with ALL=1 (other tools share it).
services-up:
	bash scripts/services.sh up
services-down:
	bash scripts/services.sh down
services-status:
	bash scripts/services.sh status
