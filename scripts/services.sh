#!/usr/bin/env bash
# services.sh up|down|status — the three host services hm depends on:
#   Postgres  (Docker, hm-postgres)    started by `hm up`, stopped by `hm down`
#   embedder  (Ollama, brew service)   shared with other tools; down leaves it
#                                      running unless ALL=1
#   reranker  (llama-server, launchd)  com.hm.rerank, installed by
#                                      `make rerank-service`
# up and status exit 1 naming each service that does not answer; up waits up
# to RERANK_WAIT seconds for the reranker, whose first start after a reboot
# compiles Metal shaders. Run through make (services-up etc.), which supplies
# MAKE and the repo root.
set -uo pipefail

HM=${HM_BIN:-hm}
OLLAMA_URL=${OLLAMA_URL:-http://localhost:11434}
RERANK_URL=${RERANK_URL:-http://127.0.0.1:8012}
RERANK_LABEL=gui/$(id -u)/com.hm.rerank
RERANK_WAIT=${RERANK_WAIT:-300}
MAKE=${MAKE:-make}
# Present while hm is parked: the hm-sync plugin's run.sh skips its run.
PAUSE=${HM_PAUSE_FILE:-$HOME/.cache/hm/paused}
root=$(cd "$(dirname "$0")/.." && pwd)

answers() { curl -sf -m 2 -o /dev/null "$1"; }
pg_ok() { [ "$(docker inspect -f '{{.State.Health.Status}}' hm-postgres 2>/dev/null)" = healthy ]; }

# status prints one line per service and returns the number that are down.
status() {
  local down=0
  if pg_ok; then echo "postgres  ok"; else echo "postgres  DOWN  (make services-up, or hm up)"; down=$((down + 1)); fi
  if answers "$OLLAMA_URL/api/tags"; then echo "embedder  ok"; else echo "embedder  DOWN  (brew services start ollama)"; down=$((down + 1)); fi
  if answers "$RERANK_URL/health"; then echo "reranker  ok"; else echo "reranker  DOWN  (make rerank-service; log ~/.cache/hm/rerank.log)"; down=$((down + 1)); fi
  if [ -f "$PAUSE" ]; then echo "sync      PAUSED since $(cat "$PAUSE" 2>/dev/null) (make services-up resumes)"; fi
  return "$down"
}

up() {
  answers "$OLLAMA_URL/api/tags" || brew services start ollama
  launchctl print "$RERANK_LABEL" >/dev/null 2>&1 || "$MAKE" -C "$root" rerank-service
  "$HM" up --json >/dev/null || { echo "services: hm up failed (is Docker running?)" >&2; }
  local waited=0
  until answers "$RERANK_URL/health" || [ "$waited" -ge "$RERANK_WAIT" ]; do
    sleep 2; waited=$((waited + 2))
  done
  status || return
  rm -f "$PAUSE"
}

# down parks hm until the next up: sync paused first, then the services
# stopped and the reranker's login job removed, so a reboot starts nothing
# (Ollama's brew service with ALL=1 likewise). It fails if a stopped service
# still answers.
down() {
  local left=0
  { mkdir -p "$(dirname "$PAUSE")" && date -u +%FT%TZ > "$PAUSE"; } || { echo "services: could not write $PAUSE; hm-sync is NOT paused" >&2; left=1; }
  "$MAKE" -C "$root" rerank-service-remove >/dev/null 2>&1 || { echo "services: make rerank-service-remove failed; the reranker may return at login" >&2; left=1; }
  "$HM" down --json >/dev/null || echo "services: hm down failed" >&2
  if [ "${ALL:-0}" = 1 ]; then brew services stop ollama; fi
  status
  pg_ok && { echo "services: postgres still up" >&2; left=1; }
  answers "$RERANK_URL/health" && { echo "services: reranker still up" >&2; left=1; }
  if [ "${ALL:-0}" = 1 ] && answers "$OLLAMA_URL/api/tags"; then echo "services: ollama still up" >&2; left=1; fi
  return "$left"
}

case "${1:-}" in
  up) up ;;
  down) down ;;
  status) status ;;
  *) echo "usage: services.sh up|down|status" >&2; exit 2 ;;
esac
rc=$?
[ "$rc" -eq 0 ] || exit 1
