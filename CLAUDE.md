# Changing history-man

history-man (`hm`) is the town's personal knowledge base: it syncs beads,
docs, om verdicts and commit messages, embeds them locally, and serves reranked
recall with typed provenance from Postgres. The CLI is the contract;
[README.md](README.md) covers what it does, install and the services, and
[docs/architecture.md](docs/architecture.md) covers how the parts fit.

## Build and check

- `make build` compiles `bin/hm`.
- `make test` runs the Go tests and the shell tests.
- `make lint` runs `go vet`, a gofmt check and shellcheck.
- `make gate` is `lint` + `test` and is the landing gate: run it before
  submitting.

## Personal details stay out of the tree

`TestNoOperatorNameInTree` in `internal/hygiene` scans every tracked file and
fails on:

- a blocked word (the operator's name and handle, held only as SHA-256 digests
  in `internal/hygiene/blocked.sha256`);
- a home directory path that names a person;
- an email address outside the documentation and town domains;
- a tracked binary file, unless `internal/hygiene/allow.tsv` names it by path.

A finding names the file, line and rule, never the matched text. The allowlist
excuses one line by the SHA-256 digest of that exact line (or a binary by path);
a stale entry fails the test. Write "the operator" where a person is meant, and
use a reserved documentation domain for an example address.
