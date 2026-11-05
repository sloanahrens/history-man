# history-man M2 — reviewer memory: implementation plan

> Decisions resolved 2026-09-29 (below). Same shape as the M1 plan: one task = one rig
> bead, test-first. Spec: `2026-09-11-history-man-design.md`. Supersedes the M1 plan's
> "M2 headline tasks" section, which assumed receipt beads carry findings (they don't, F2).

## Goal

Two new sources — `verdict` (om notes) and `commit` (git log) — and
`hm context --diff <patch|-> [--bead id]`, returning ~6 kind-tagged parents related to a
change under review; wire om to call it behind operator config.

## Non-goals

Receipt beads as a source (Q1); mail, wisps, diffs, transcripts; any `git fetch` or write
to rig clones; gastown gate/notes-schema changes (except optional M2.9); MCP / `--answer`
(M3); implicit filter inference.

## Facts (read-only survey, 2026-09-29)

- **F1 Note format.** gastown `internal/refinery/editorial/note.go` `Note`: one compact JSON
  blob per commit via `git notes --ref om add` on `HeadSHA` (usually a rehearsal merge
  head, often unreachable later). `CopyNotesToLanded` / `gt mq rekey-note` copy the same
  JSON onto landed commits, so one `head_sha` appears under several annotated commits
  (34 dups in a 400-note sample). Fields include `om_version, rig, mr, worker, base_sha,
  head_sha, patch_id, score, verdict (approve|request_changes), findings[{id, severity,
  path, line, title}], prior_findings, attempt, reviewed_at, attempts[], backfill,
  rekeyed_from…`. Findings carry no `detail`; `id` = sha256(path|title)[:12], stable. `mr`
  is nearly always a wisp id (purged after merge); a few are empty.
- **F2 Receipts** are `quality-review-result` plugin-run wisps in hq with labels only (score,
  recommendation, patch_id, head_sha) — no findings. Full finding text (severity, path,
  title, detail) is posted by `om-gate.sh route_comment` as a comment on the MR bead and
  mirrored to the source issue, which the beads source already ingests.
- **F3 Notes live in `<town>/<rig>/.repo.git`** (refinery's store); `mayor/rig` fetches only
  `refs/heads/main`, so its notes are stale. gastown 973 vs 609, hm 6/4, om 19/19,
  beads 7/0, mango 1/0. Never read `refs/notes/quality-review-om` (plugin's private copy).
  gastown: 504 approve / 105 request_changes; severities 1381 minor, 421 major, 376 info,
  21 critical.
- **F4 Commits.** `mayor/rig` `origin/main` can lag GitHub (hm: 8fa6d39 vs ac6a6e5).
  gastown 1997 on origin/main (571 merges), om 143, beads 47, hm 17, mango 5, ~/.claude
  153 on master. Noise: merge subjects, `land: crew/...`, 73 `WIP: checkpoint` in
  gastown, `.beads/`-only commits. Bead ids appear as `(om-cwy)` suffixes and in merge
  subjects.
- **F5 om call-site.** om `internal/cli/cli.go` `runReview` builds the diff then calls
  `prompt.Assemble(prompt.Input{Depth, Rubric, Context, Diff, PriorFindings, PriorHead})`.
  Config: user `~/.config/om/config.json` then repo `.om.json`; only the user file may set
  `backend`. om exit 2 fails closed, so enrichment must never cause exit 2. The gate calls
  `om review -C <dir> --base <b> --head <h> [--prior-findings f]`.
- **F6 hm seams.** `sync.kindOf` hard-codes doc/bead; `config.Root` has no git dir; a
  listing must be complete (absence tombstones), so incrementality comes from the
  `{id: updated_at}` cursor; `Filter.Paths` is exact-match `?|`; eval cases are
  `{query, expected, filters}`.

## Decisions in this plan

- No migration: `kind` is text, new fields in `metadata` jsonb; no new index until EXPLAIN
  says so.
- Verdict SourceID `"<mr|landed>:<head_sha>"`, deduped across copies (prefer non-backfill,
  latest `reviewed_at`). Provenance `{rig, mr, reviewed_sha, commit (reachable landed sha)}`.
- Zero-finding verdicts are skipped.
- Commits listed in full with one `git log --no-merges` per root (ms at 2k), cached for
  the run's fetches; verdicts via one `notes list` + one `cat-file --batch`. No process per id.
- Commit body = subject + body + `files:` line (≤ 50 paths); long bodies go through
  `chunk.Split`.

## Tasks

- **M2.0 Source kind seam + git dirs (S).** `Kind()` on `source.Source` (delete `kindOf`);
  `config.Root.GitDir` (`.repo.git` if present, else `<Path>/.git`); `sourcesFor` is the
  registry and `--source` errors list names. Tests: GitDir with/without `.repo.git`; fake
  commit-kind source stored/tombstoned as `commit`; `--source nope` exits 2 naming all.
- **M2.1 Commit source (M).** Ref `origin/HEAD` → `origin/main` → `HEAD` (Q4); one
  `git log --no-merges -z … --name-only`; skip by `commit_skip` regexes (WIP, fixup/squash,
  Merge, land:), `.beads/`-only, cap bodies (>64 KB truncated to 8000 with marker).
  Metadata `{Paths ≤200, Beads (id regex filtered to known prefixes + hq, claude),
  UpdatedAt}`; Provenance `{Repo, SHA, Paths}`. Tests on TempDir repos: skips; paths/beads/
  title; rewrite tombstones; second sync fetches 0; exactly one git log per root.
- **M2.2 Verdict source (M).** `notes --ref=om list` + `cat-file --batch` on `Root.GitDir`;
  tolerant parse (bad note logged+skipped, missing ref = empty); dedupe per F1. Title
  `om <verdict> <score> — <rig> <worker> (<n> findings)`; header unit + one unit per finding
  (`[sev] path:line — title` + detail if present, `FindingID` provenance). Metadata Status
  = verdict, Type = max severity, Labels severity:/worker:, Paths, PatchID (new field),
  Beads from the landed commit's subject. Fixtures copied from real gastown notes.
- **M2.3 Store/filter (S).** `Filter.Beads` (`metadata->'beads' ?|`),
  `Filter.ExcludePatchIDs`, `store.DocumentsByBead`.
- **M2.4 Context query building (L).** `query.Context(ctx, d, ContextInput{Patch, Beads,
  Branch, Messages, PriorFindings, MaxChars}, limit)`. Extract paths (diff headers),
  hunk symbols, mbox subjects, bead ids (from beads/branch/messages, kept only if in KB),
  `git patch-id --stable`; patch cap 2 MB. Text = bead titles, subjects, prior finding
  titles, basenames, symbols (≤ 1000 chars). Retrieval: `ref` (≤ 2 referenced beads pinned),
  `path` (verdict+commit on touched paths, excluding same patch_id), `semantic` (all kinds);
  merge by rerank score, dedupe per document, ≤ 3 per kind, `Via` ref|path|semantic.
- **M2.5 `hm context` CLI (M).** `--diff <file|->`, `--bead`, `--branch`,
  `-C dir --range base..head`, `--prior-findings`, `--limit 6`, `--max-chars 2000`,
  `--json` → `{"query":…, "hits":[…]}`. Exit 0 incl. empty; 2 on bad input or db/provider.
- **M2.6 Eval (M).** Cases may use `diff` (+ `bead`, `range`) instead of `query`; ids
  `rig:<sha>`, `rig:<mr>:<head_sha>`. Add ~8 query cases targeting verdicts/commits and ~8
  diff cases replayed from real landings; re-baseline, per-kind recall in README.
- **M2.7 Status, plugin, docs (S).** Status warning when a commit ref isn't advancing;
  README/CONTEXT.md/design updates; plugin timeout or a hand-run first sync; deploy
  manifest re-stamp.
- **M2.8 om call-site (M, om rig).** Operator-only user config
  `"history_man": {"binary", "timeout": 30, "max_chars": 12000}` (repo key ignored with a
  warning, like `backend`). Run `hm context --diff - --json …`; any failure warns and the
  review continues. `Input.History` renders `# Related history` inside the untrusted
  trust boundary, capped at a hit boundary. Golden-prompt tests with a fake hm.
- **M2.9 (optional, gastown) `detail` on `editorial.Finding`** so notes carry it (Q2).

Order: M2.0 → (M2.1 ∥ M2.2 ∥ M2.3) → M2.4 → M2.5 → (M2.6 ∥ M2.7 ∥ M2.8); M2.9 anytime.

## Decisions (resolved with the operator, 2026-09-29)

1. Receipt beads are dropped from the verdict source; git notes only (F2).
2. Yes to M2.9: gastown notes gain finding `detail`; M2.2 renders it when present.
3. Notes are read from `<town>/<rig>/.repo.git`, falling back to `mayor/rig`; hm never
   fetches notes.
4. Commits come from `mayor/rig` `origin/HEAD`; hm does not fetch; `hm status` warns when
   a ref stops advancing.
5. Verdicts with the same `patch_id` are excluded from context (re-rolls are independent
   measurements); earlier heads of the same MR stay in.

## Risks

Prompt injection via history (trust boundary + caps + test); gate latency (~1 s, timeout,
fail-open); first sync may pass the plugin's 10 m timeout (hand-run first); notes schema
drift (tolerant parse, pinned fixtures); dead wisp MR ids (provenance leans on worker,
head_sha, landed commit); stale local refs (Q4 + warning); golden eval tied to the real
town (manual benchmark).
