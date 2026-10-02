#!/usr/bin/env bash
# Tests services.sh against fakes for every external command. Fake state lives
# in files under $tmp/state: pg, ollama, rerank_loaded, rerank_up hold 1 or 0.
# shellcheck disable=SC2016 # fake bodies are single-quoted on purpose: they expand when the fake runs
set -uo pipefail
here=$(cd "$(dirname "$0")" && pwd)
tmp=$(mktemp -d); trap 'rm -rf "$tmp"' EXIT
mkdir -p "$tmp/bin" "$tmp/state"
export FAKE_STATE="$tmp/state" FAKE_LOG="$tmp/log"

fake() { printf '#!/usr/bin/env bash\necho "%s $*" >> "$FAKE_LOG"\n%s\n' "$1" "$2" > "$tmp/bin/$1"; chmod +x "$tmp/bin/$1"; }
on() { [ "$(cat "$FAKE_STATE/$1" 2>/dev/null)" = 1 ]; }
export -f on
fake docker 'on pg && echo healthy || echo unhealthy'
fake curl 'case "$*" in *api/tags*) on ollama;; *health*) on rerank_up;; *) exit 9;; esac'
fake brew 'case "$*" in "services start ollama") echo 1 > "$FAKE_STATE/ollama";; "services stop ollama") echo 0 > "$FAKE_STATE/ollama";; esac'
fake launchctl 'case "$1" in print) on rerank_loaded;; bootout) echo 0 > "$FAKE_STATE/rerank_loaded"; echo 0 > "$FAKE_STATE/rerank_up";; esac'
fake make 'case "$*" in *rerank-service-remove) v=0;; *rerank-service) v=1;; *) exit 9;; esac; echo $v > "$FAKE_STATE/rerank_loaded"; echo $v > "$FAKE_STATE/rerank_up"'
fake hm '[ -n "${FAKE_HM_FAIL:-}" ] && exit 2; case "$1" in up) echo 1 > "$FAKE_STATE/pg";; down) echo 0 > "$FAKE_STATE/pg";; esac'
fake sleep ':'

fail() { echo "FAIL: $*"; cat "$FAKE_LOG"; exit 1; }
set_state() { for kv in "$@"; do echo "${kv#*=}" > "$FAKE_STATE/${kv%=*}"; done; }
export HM_PAUSE_FILE="$tmp/state/paused"
run() { : > "$FAKE_LOG"; PATH="$tmp/bin:$PATH" HM_BIN=hm MAKE=make RERANK_WAIT=4 bash "$here/services.sh" "$@" > "$tmp/out" 2>&1; }

# up from cold starts all three and exits 0
set_state pg=0 ollama=0 rerank_loaded=0 rerank_up=0
run up; rc=$?
[ "$rc" -eq 0 ] || fail "cold up exit $rc"
grep -q '^brew services start ollama' "$FAKE_LOG" || fail "up must start ollama"
grep -q '^make .*rerank-service' "$FAKE_LOG" || fail "up must install the reranker service"
grep -qx 'hm up --json' "$FAKE_LOG" || fail "up must run 'hm up --json'"

# up when all running touches nothing but hm up (migrations)
run up; rc=$?
[ "$rc" -eq 0 ] || fail "warm up exit $rc"
grep -qE '^(brew|make) ' "$FAKE_LOG" && fail "warm up must not restart services"

# status: all up -> 0; reranker down -> 1 and names it
run status || fail "status with all up must exit 0"
set_state rerank_up=0
run status; rc=$?
[ "$rc" -eq 1 ] || fail "status with reranker down must exit 1 (got $rc)"
grep -q 'reranker  DOWN' "$tmp/out" || fail "status must name the down reranker"

# up whose reranker never answers fails after RERANK_WAIT
set_state rerank_loaded=1 rerank_up=0
run up; rc=$?
[ "$rc" -eq 1 ] || fail "up with a dead reranker must exit 1 (got $rc)"

# down stops reranker and postgres, leaves ollama; exits 0
set_state pg=1 ollama=1 rerank_loaded=1 rerank_up=1
run down; rc=$?
[ "$rc" -eq 0 ] || fail "down exit $rc"
grep -q '^make .*rerank-service-remove' "$FAKE_LOG" || fail "down must remove the reranker login job"
[ -f "$HM_PAUSE_FILE" ] || fail "down must pause sync"
grep -qx 'hm down --json' "$FAKE_LOG" || fail "down must run 'hm down --json'"
grep -q '^brew services stop' "$FAKE_LOG" && fail "down must leave ollama without ALL=1"
grep -q 'sync      PAUSED' "$tmp/out" || fail "down must report sync paused"
ALL=1 run down
grep -q '^brew services stop ollama' "$FAKE_LOG" || fail "ALL=1 down must stop ollama"

# hm up failing (Docker not running) fails up, naming postgres
set_state pg=0 ollama=1 rerank_loaded=1 rerank_up=1
FAKE_HM_FAIL=1 run up; rc=$?
[ "$rc" -eq 1 ] || fail "up with hm up failing must exit 1 (got $rc)"
grep -q 'postgres  DOWN' "$tmp/out" || fail "up must name postgres when hm up fails"

# hm down failing leaves postgres up: down must exit 1
set_state pg=1 ollama=1 rerank_loaded=1 rerank_up=1
FAKE_HM_FAIL=1 run down; rc=$?
[ "$rc" -eq 1 ] || fail "down with postgres still up must exit 1 (got $rc)"

# ollama that will not start fails up
set_state pg=1 ollama=0 rerank_loaded=1 rerank_up=1
fake brew ':'
run up; rc=$?
[ "$rc" -eq 1 ] || fail "up with ollama not starting must exit 1 (got $rc)"
grep -q 'embedder  DOWN' "$tmp/out" || fail "up must name the embedder"

# a failed reranker-job removal fails down
set_state pg=1 ollama=1 rerank_loaded=1 rerank_up=0
fake make 'exit 2'
run down; rc=$?
[ "$rc" -eq 1 ] || fail "down with rerank-service-remove failing must exit 1 (got $rc)"
fake make 'case "$*" in *rerank-service-remove) v=0;; *rerank-service) v=1;; *) exit 9;; esac; echo $v > "$FAKE_STATE/rerank_loaded"; echo $v > "$FAKE_STATE/rerank_up"'

# a failed up keeps sync paused; a good up resumes it
fake brew 'case "$*" in "services start ollama") echo 1 > "$FAKE_STATE/ollama";; "services stop ollama") echo 0 > "$FAKE_STATE/ollama";; esac'
set_state pg=1 ollama=1 rerank_loaded=1 rerank_up=0
date > "$HM_PAUSE_FILE"
run up
[ -f "$HM_PAUSE_FILE" ] || fail "up with a dead reranker must leave sync paused"
set_state rerank_up=1
run up || fail "healthy up exit non-zero"
[ -f "$HM_PAUSE_FILE" ] && fail "healthy up must resume sync"

# bad usage
run bogus; rc=$?
[ "$rc" -eq 2 ] || fail "bad usage must exit 2 (got $rc)"

echo "PASS services.sh"
