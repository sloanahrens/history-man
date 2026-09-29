+++
name = "hm-sync"
description = "Incremental history-man sync of beads and docs from every rig"
version = 1

[gate]
type = "cooldown"
duration = "15m"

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
daemon via `run.sh` — no AI interpretation. Never starts containers.

**Exit code is sync's.** `hm sync` exits 2 when Postgres is unreachable (run
`hm up` by hand), when the embedder rejects every chunk (start Ollama), or
when bd fails on every rig; a failure then notifies. Sync is never skipped
because status is unhealthy: staleness and a failed rig are what the next
sync repairs, so gating on them would stop sync for good. Problems status
reports that sync does not need (the reranker, say) appear in the receipt
without failing the run. So does one rig failing while others sync: that is
deliberate (the next run retries it), and hm status shows it as failing.

The first sync of a town is long (every bead fetched and embedded); run it
by hand (`hm sync`) before enabling the plugin, whose timeout is 10m.

`run.sh` finds `hm` via `$HM_BIN`, then `PATH`, then `~/go/bin/hm` (where
`make install` puts it; the daemon's PATH may not include it).
