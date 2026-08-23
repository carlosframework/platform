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
| `minio-contract` | **not ported** | see below |
| `gofmt` | **not ported** | see below |

## What is deliberately missing, and why

Two jobs are absent. Writing that down is the point of this file: a
`ci.d/` directory that quietly covers less than the workflow next to it
is worth less than no `ci.d/` at all, because it invites people to read
a green run as meaning more than it does.

**`minio-contract`** starts a MinIO server in Docker and runs
`TestDeliveredContractMinio` against it. amadan CI jobs run under
bubblewrap with the host filesystem read-only and no container runtime;
`-isolate oci` is designed but unbuilt, precisely because "what
container access does a job get, and does that leave any isolation at
all" is unresolved. So this job stays on GitHub, where a service
container is free. It is the only place that S3 contract runs live.

**`gofmt`** checks only the files a PR changed, deliberately — three
pre-existing unformatted files elsewhere are left alone, and a
repo-wide check would fail on arrival and teach everyone to ignore the
job. That needs the PR's **base SHA**, which is a GitHub concept. amadan
CI hands a job its commit and its branch and has no notion of what it
is a pull request against, so the job cannot be reproduced faithfully
here. Reproducing it *unfaithfully* — repo-wide, or diffed against a
guessed base — is worse than not running it.

Both are gaps in this runner, not in the gate. The gate is still whole
on GitHub.
