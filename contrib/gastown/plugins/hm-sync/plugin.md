+++
name = "hm-sync"
description = "Incremental history-man sync of beads, docs, om verdicts and commits from every rig"
version = 1

[gate]
type = "cooldown"
duration = "60m"

[tracking]
labels = ["plugin:hm-sync", "category:knowledge"]
digest = true

[execution]
type = "script"
timeout = "10m"
notify_on_failure = true
severity = "medium"
+++

# hm-sync

Runs `hm sync`, then prints `hm status` for the run receipt. Executed by the
daemon via `run.sh` — no AI interpretation. Never starts containers. While
`~/.cache/hm/paused` exists (`make services-down` in the hm repo writes it,
`make services-up` removes it) the run does nothing and exits 0.

**Exit code is sync's** — except that a second consecutive unhealthy `hm
status` exits 1 so the daemon notifies. `hm sync` exits 2 when Postgres is
unreachable (run `hm up` by hand), when the embedder rejects every chunk
(start Ollama), or when bd fails on every rig; a failure then notifies. Sync
is never skipped because status is unhealthy: staleness and a failed rig are
what the next sync repairs, so gating on them would stop sync for good.
Problems status reports that sync does not need (the reranker, say) appear in
the receipt without failing the run. One rig failing while others sync is
deliberate for the sync (the next run retries it), but it makes `hm status`
unhealthy, so the second such run in a row fails: the run fails when the sync
fails or on the second unhealthy status in a row, including one caused by a
single failing rig.

`run.sh` records an unhealthy status in a marker beside the script
(`$HM_SYNC_STATE_DIR`, default `<script dir>/.state`) and only fails on the
second in a row: one stale run is usually the next run's to repair. A healthy
status removes the marker.

The first sync of a town is long (every bead, doc, verdict and commit
fetched and embedded; about an hour for ~2000 beads with the default 4B
embedder, and ~15 minutes more for a first pass over ~2000 commits and ~600
verdicts). Run it by hand (`hm sync`) before enabling the plugin, whose
timeout is 10m; incremental runs take seconds to a few minutes.

**Bounded and exclusive.** `run.sh` passes `--budget 8m`: after 8 minutes a sync
takes on no new work (no new fetch or embed batch), reports `budget_reached`, and the
next run continues from its cursor. A single slow call already under way still
finishes, so the 2 minutes of margin before the daemon's 10m kill (which stops
`run.sh` but not `hm`) are margin, not a guarantee. `hm sync` and `hm reindex`
share a lock: a sync that finds another going reports `skipped` and exits 0; a
reindex exits 2 asking to retry.

`run.sh` finds `hm` via `$HM_BIN`, then `PATH`, then `~/go/bin/hm` (where
`make install` puts it; the daemon's PATH may not include it).

Each run's output ends with one summary line, printed last after `hm status`
and any messages. `run.sh` removes `$HM_SYNC_STATE_DIR/summary`, sets
`HM_SUMMARY_FILE` to it for `hm sync`, and prints it if written:
`hm-sync summary: changed=N embedded=N embed_failed=N old=N reused=N pending=N`
(plus ` budget_reached`, or `pending=unknown` when the pending read fails;
`hm-sync summary: skipped` while lock-held). A run that fails before the sync
starts (a usage error, an unreachable database, a lock error) writes
`hm-sync summary: failed changed=unknown embedded=unknown embed_failed=unknown old=unknown reused=unknown pending=unknown`
instead of zeros. Old and reused count only rewritten documents' chunks; an
older `hm` writes no file and fails nothing.
