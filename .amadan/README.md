# platform's CI on amadan

`ci.d/` is a second home for this repo's gate, running on a self-hosted
amadan runner. **`.github/workflows/ci.yml` remains the required check
and remains the definition of green.** Where the two disagree, the
workflow is the one that gates a merge, and the difference is a bug
here.

| workflow job | here | |
|---|---|---|
| `gate` | `10-gate` | build · vet · `go test ./... -count=1` |
| `cross` | `20-cross@5` | one target per shard, all five |
| `minio-contract` | `30-minio-contract` | MinIO on loopback, no container |
| `gofmt` | `10-gate` | repo-wide, via `make test` — see below |

## `gofmt`: ported by widening it, not by reproducing it

Nothing is missing now. Writing that down is still the point of this
file: a `ci.d/` directory that quietly covers less than the workflow
next to it is worth less than no `ci.d/` at all, because it invites
people to read a green run as meaning more than it does. This file is
the check on that, so it has to stay true.

**`gofmt`** was the last gap, and it closed by widening rather than by
imitation. The workflow checks only the files a PR changed, because it
needs a **base SHA** — a GitHub concept. amadan CI hands a job its
commit and its branch and has no notion of what it is a pull request
against, so that job cannot be reproduced faithfully here.

It does not need to be. The scoping existed to protect three
pre-existing unformatted files, and those are gone: `gofmt -l .` over
the whole tree is clean today. So `10-gate` runs `make test`, whose
recipe already contains a **repo-wide** gofmt check — which is stricter
than the job it replaces, and one definition shared with what a
developer runs locally rather than a second list that can drift.

The rule that survives from the old scoping is the one worth keeping:
if a repo-wide check ever starts failing on arrival, fix the tree
rather than narrowing the check, because a gate people learn to ignore
is not a gate.

## `minio-contract`, and why it turned out to be portable

It was listed here as impossible: it starts MinIO in Docker, and amadan
jobs get no container runtime. That conflated the job with its
packaging. MinIO and `mc` are single static Go binaries, and
`TestDeliveredContractMinio` only wants an endpoint and credentials over
HTTP — it has no opinion about what is serving. So `30-minio-contract`
downloads both binaries at pinned versions, verifies them against pinned
sha256 digests, and runs the server on loopback inside the job's
existing bubblewrap sandbox. Nothing persists on the box.

The test **skips itself** unless `CARLOS_MINIO_TEST=1`, and a skipped
test exits 0. The step therefore requires the parent's `--- PASS:` line
to appear in the output and fails without it, so a dropped env var
cannot turn this into a green step that exercised nothing.
