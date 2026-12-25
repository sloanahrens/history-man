# hm in a gastown town

`plugins/hm-sync/` is a script plugin: every 60 minutes the daemon runs
`run.sh`, which runs `hm sync` and then prints `hm status` for the run
receipt. The run fails — and notifies — when the sync fails (Postgres
unreachable, embedder down, bd failing on every rig), or on the second
unhealthy `hm status` in a row, including one caused by a single failing rig.
See `plugin.md`.

## Install

```bash
make install                           # hm to ~/go/bin (run.sh looks there)
hm up                                  # Postgres; the plugin never starts it
hm sync && hm reindex                  # first sync by hand: it is long
contrib/gastown/deploy.sh --town ~/gt  # from a clean checkout on main
contrib/gastown/deploy.sh --town ~/gt --check
```

`--town` names the town the daemon runs from. Where the daemon runs in a pod,
the copy of the town on the workstation is not that town: deploy to a staging
folder from a clean checkout (`contrib/gastown/deploy.sh --town <staging folder>`),
then copy `<staging folder>/plugins/<name>/` into the pod's
`<town>/plugins/<name>/`.

`deploy.sh` writes `<town>/plugins/hm-sync/.hm-manifest.json` (source commit,
sha256 per file); `--check` reports each file in-sync, drifted, hand-edited
or missing and exits 1 unless all are in sync. A hand-edited file blocks a
deploy until `--force`. `gt plugin sync` leaves this plugin alone: it lives
only in the town's runtime copy, which `gt` reports as an extra plugin, not
drift.

`plugins/hm-eval/` is one file, `plugin.md`, which names the daily
`hm eval --record` command line; there is no `run.sh`. `deploy.sh --plugin hm-eval`
installs and checks it with its own manifest. Do not deploy it to a live town
until gastown bead gt-5l7ybx has landed and rolled.
