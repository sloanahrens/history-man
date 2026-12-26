# How a change lands in history-man

Every change reaches `main` through the landing worker. Nobody — polecat, crew,
or human — pushes to `main` directly.

1. A branch is committed and submitted with `gt done`, which rebases onto the
   current `main`, runs a local presubmit gate, pushes the branch to the rig's
   Forgejo origin, and marks the bead ready to land. No CI runs on this branch.
2. The landing worker merges the branch onto the current `main` in a throwaway
   worktree and pushes the merged tree as the candidate branch `land/<bead>`.
   The candidate commit is what gets tested, not the author's branch.
3. The Forgejo gate (`.forgejo/workflows/gate.yml`) runs on `land/**`:
   `make lint test`, including the Docker-backed tests, against exactly that
   merged tree. Its verdict is the `ci / gate (push)` status.
4. On green, the worker runs `om review` over the same range and posts the
   `om / review` status on the candidate commit.
5. The worker opens the pull request `land/<bead>` -> `main` and merges it
   pinned to the candidate's exact commit. `main` accepts no direct push and
   only the landing bot may merge; a candidate that went stale is rebuilt and
   retried.
6. `.forgejo/workflows/post-land.yml` runs `make gate` on every push to `main` and
   posts `post-land / check (push)`; the worker reads it as the verdict on its own
   `main`. When that status is green, the landing worker fast-forwards GitHub's
   `main` to that commit over a deploy key. This repository's workflows never push
   to GitHub; the Forgejo repository is the origin.
