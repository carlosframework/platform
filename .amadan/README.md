# platform's CI on amadan

`ci.d/` is a second home for this repo's gate, running on a self-hosted
amadan runner. **`.github/workflows/ci.yml` remains the required check
and remains the definition of green.** Where the two disagree, the
workflow is the one that gates a merge, and the difference is a bug
here.

| workflow job | here | |
|---|---|---|
| `gate` | `10-gate` | build · vet · `go test ./... -count=1` |
| `cross` | `20-cross@3` | one target per shard |
| `minio-contract` | `30-minio-contract` | MinIO on loopback, no container |
| `gofmt` | **not ported** | see below |

## What is deliberately missing, and why

One job is absent. Writing that down is the point of this file: a
`ci.d/` directory that quietly covers less than the workflow next to it
is worth less than no `ci.d/` at all, because it invites people to read
a green run as meaning more than it does.

**`gofmt`** checks only the files a PR changed, deliberately — three
pre-existing unformatted files elsewhere are left alone, and a
repo-wide check would fail on arrival and teach everyone to ignore the
job. That needs the PR's **base SHA**, which is a GitHub concept. amadan
CI hands a job its commit and its branch and has no notion of what it
is a pull request against, so the job cannot be reproduced faithfully
here. Reproducing it *unfaithfully* — repo-wide, or diffed against a
guessed base — is worse than not running it.

That is a gap in this runner, not in the gate. The gate is still whole
on GitHub.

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
