#!/usr/bin/env bash
# hm-sync/run.sh — sync history-man, then report its health. Never starts
# containers. Exit code is hm sync's; see plugin.md for why status does not
# gate the sync.
set -uo pipefail

HM=${HM_BIN:-}
if [ -z "$HM" ]; then
  HM=$(command -v hm 2>/dev/null || true)
fi
if [ -z "$HM" ] && [ -x "$HOME/go/bin/hm" ]; then
  HM="$HOME/go/bin/hm"
fi
if [ -z "$HM" ] || [ ! -x "$HM" ]; then
  echo "hm-sync: hm binary not found (HM_BIN, PATH, ~/go/bin); install with 'make install' in the hm repo" >&2
  exit 2
fi

# make services-down parks hm on purpose; services-up clears the file.
pause=${HM_PAUSE_FILE:-$HOME/.cache/hm/paused}
if [ -f "$pause" ]; then
  echo "hm-sync: paused since $(cat "$pause" 2>/dev/null) ($pause; make services-up in the hm repo resumes)"
  exit 0
fi

STATE_DIR=${HM_SYNC_STATE_DIR:-"$(dirname "$0")/.state"}
summary="$STATE_DIR/summary"
rm -f "$summary"
mkdir -p "$STATE_DIR"
# The daemon kills this script at the plugin's 10m timeout but not hm, which
# then runs on as an orphan beside the next run. --budget ends the sync
# cleanly first (the next run continues from the cursor), leaving time for
# the status below; hm's own lock skips a run while another is going.
HM_SUMMARY_FILE="$summary" "$HM" sync --json --budget 8m
rc=$?
if [ "$rc" -ne 0 ]; then
  echo "hm-sync: hm sync exit $rc (2 = Postgres unreachable -> 'hm up'; embedder down -> start Ollama; bd failing on every rig)" >&2
fi

# The verdict after the sync, for the receipt. Its exit code is reported, not
# propagated — except that an unhealthy status on two consecutive runs is a
# real failure (embedder down, chunks pending too long), not a run's business.
"$HM" status --json
src=$?
if [ "$src" -ne 0 ]; then
  echo "hm-sync: hm status exit $src after sync (see problems[] above)" >&2
fi
# Notify on a second consecutive unhealthy status, not the first: one stale
# run is usually the next run's to repair. The marker lives beside the script.
marker="$STATE_DIR/status-unhealthy"
if [ "$src" -ne 0 ]; then
  if [ -f "$marker" ]; then
    echo "hm-sync: hm status unhealthy on two consecutive runs" >&2
    [ "$rc" -eq 0 ] && rc=1
  fi
  touch "$marker"
else
  rm -f "$marker"
fi
# Printed last so the daemon's tail keeps it; an older hm writes nothing.
if [ -f "$summary" ]; then
  cat "$summary"
fi
exit "$rc"
