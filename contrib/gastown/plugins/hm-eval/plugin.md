+++
name = "hm-eval"
description = "Daily hm eval --record: recall@k on the built-in golden cases"
version = 1

[gate]
type = "cooldown"
duration = "24h"

[execution]
type = "script"
command = ["hm", "eval", "--record", "../../.runtime/hm-eval.jsonl"]
timeout = "30m"
allow_deferred_exit = true
notify_on_failure = true
severity = "medium"
+++

# hm-eval

Runs `hm eval --record ../../.runtime/hm-eval.jsonl` once a day. The daemon runs
the argv with no shell from the plugin directory, so the record path resolves to
the town's `.runtime`. There is no script: `hm eval` decides the outcome and
prints the result, which is the run receipt.

**Exit codes are eval's.**

- exit 0: scored, not dropped.
- exit 1: a drop below the baseline (recorded with `"dropped": true`), or a run
  that used the fallback reranker. The daemon notifies.
- exit 2: a failed run (service down, failed query, lock error, bad record file).
  No line is added. The daemon notifies.
- exit 3: deferred behind a running sync or reindex; nothing is written. It is
  retried at the next heartbeat with no run recorded, so the eval starts after the
  sync ends and never beside one. While the eval runs, the hourly `hm-sync`
  reports `skipped` and runs the next hour.

**Timeout is 30m, not hm-sync's 10m.** The built-in set has 112 cases, 11 of
them change cases that replay a real range through `hm context`. At a live query
p50 of 4.7 s, a run can pass 9 minutes. The run time is not measured here: the
first run's `seconds` field in the record line measures it, and the overseer
reads that field.
