# Raspberry Pi Instance Host (dev platform) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking. **Depends on the remote-host-agent plan (`2026-08-04-remote-host-agent.md`) being merged first** — everything here consumes its machinery.

**Goal:** A Raspberry Pi 4 (4 GB) joins the dev platform (Kass account, 640012953448) as the instance host for region `pi`, serving a demo fleet of ≥5 resident + ≥50 parked instances through the dev edge over the reverse channel.

**Architecture:** No new placement machinery — the Pi is a region with its own data bucket (the hq pattern from Plan C Task C6); its activator is the only one pointed at that bucket, so residency IS placement. No live fallback: Pi instances are Pi-resident, and a dark Pi renders unreachable. Spec: `docs/superpowers/specs/2026-08-04-remote-host-pi-design.md`.

**Tech Stack:** OpenTofu (module in this repo, root in the private platform-infrastructure repo), bash + `carlos` CLI (v0.4.0+ console-API verbs), 64-bit Raspberry Pi OS Lite.

## Global Constraints

- The off-cloud IAM principal is scoped to exactly the deployment bucket + the `pi` region bucket — wrong-region-fails-at-IAM must hold (spec; C6 decision 6).
- The module must be reusable as-is for tito's hq Step 1 (same shape, different account/names).
- 64-bit OS is mandatory: hosts resolve artifacts by `runtime.GOOS + "-" + runtime.GOARCH` (`internal/release/adopt.go:22`); 32-bit Raspberry Pi OS resolves nothing.
- Demo instances are created via the console-API path (`carlos apps create`, PR #52) — no hand-rolled signup.
- No live fallback wiring for region `pi` (approved design decision — a Wi-Fi blip must never migrate the demo).
- Tofu roots live in the private `carlosframework/platform-infrastructure` repo (per `infra/README.md`); this repo carries only the module + documentation of the root's instantiation.
- Website-feature-sync rule applies at merge: "run CARLOS on a Raspberry Pi" is website material — tag/tap + website PR in the same batch.

---

### Task 1: Tofu module `infra/modules/region-remote-host`

**Files:**
- Create: `infra/modules/region-remote-host/main.tf`, `variables.tf`, `outputs.tf`, `README.md`

**Interfaces:**
- Consumes: nothing in-repo (standalone module; mirrors `infra/modules/region-host`'s conventions — read its `main.tf`/`variables.tf` first and match style, provider constraints, and tagging).
- Produces: a region data bucket + an IAM user with a scoped inline policy + an access key, for a host with no instance profile. Outputs: `bucket_name`, `access_key_id`, `secret_access_key` (sensitive).

- [ ] **Step 1: Write the module.** `variables.tf`:

```hcl
variable "region_code" {
  description = "Short region code this host serves (e.g. pi, hq)."
  type        = string
}

variable "data_bucket_name" {
  description = "Name of this region's data bucket (created here)."
  type        = string
}

variable "deployment_bucket_arn" {
  description = "ARN of the existing deployment bucket the host reads releases/status from and writes heartbeats to."
  type        = string
}
```

`main.tf` (adapt provider/tag boilerplate from `infra/modules/region-host/main.tf` so the two modules read as siblings):

```hcl
resource "aws_s3_bucket" "data" {
  bucket = var.data_bucket_name
}

resource "aws_s3_bucket_public_access_block" "data" {
  bucket                  = aws_s3_bucket.data.id
  block_public_acls       = true
  block_public_policy     = true
  ignore_public_acls      = true
  restrict_public_buckets = true
}

# The off-cloud host principal. No instance profile exists off EC2; this
# user + access key is the C6 decision-6 shape (IAM Roles Anywhere is the
# later hardening — the policy below is what either principal would carry).
resource "aws_iam_user" "host" {
  name = "carlos-remote-host-${var.region_code}"
}

resource "aws_iam_access_key" "host" {
  user = aws_iam_user.host.name
}

# Scope: the deployment bucket + THIS region's data bucket and nothing
# else — wrong-region-fails-at-IAM, same property as every cloud host.
resource "aws_iam_user_policy" "host" {
  name = "carlos-remote-host-${var.region_code}"
  user = aws_iam_user.host.name
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [
      {
        Sid    = "DeploymentBucket"
        Effect = "Allow"
        Action = ["s3:GetObject", "s3:PutObject", "s3:DeleteObject", "s3:ListBucket"]
        Resource = [var.deployment_bucket_arn, "${var.deployment_bucket_arn}/*"]
      },
      {
        Sid    = "OwnRegionData"
        Effect = "Allow"
        Action = ["s3:GetObject", "s3:PutObject", "s3:DeleteObject", "s3:ListBucket"]
        Resource = [aws_s3_bucket.data.arn, "${aws_s3_bucket.data.arn}/*"]
      },
    ]
  })
}
```

`outputs.tf`:

```hcl
output "bucket_name" { value = aws_s3_bucket.data.bucket }
output "access_key_id" { value = aws_iam_access_key.host.id }
output "secret_access_key" {
  value     = aws_iam_access_key.host.secret
  sensitive = true
}
```

`README.md`: one paragraph — what it is, the two consumers (dev `pi`, tito `hq` Step 1), and that S3 actions in the policy must be reconciled against what `region-host`'s policy grants (if region-host's policy names a different/narrower action set, MATCH IT — read `infra/modules/region-host/main.tf:60-116` while writing and copy its action list verbatim; the list above is a starting point, region-host is the authority).
- [ ] **Step 2: Validate** — `tofu -chdir=infra/modules/region-remote-host init -backend=false && tofu -chdir=infra/modules/region-remote-host validate` → valid. (Sandbox may block the provider download; if `init` cannot fetch providers offline, record that validation ran only `tofu fmt -check` and flag the full validate for the operator.)
- [ ] **Step 3: Commit** — `infra: region-remote-host module — data bucket + scoped off-cloud principal (pi now, hq later)`.

---

### Task 2: Demo seeding script

**Files:**
- Create: `scripts/seed-pi-demo.sh`

**Interfaces:**
- Consumes: `carlos apps create` (console-API verb, PR #52; rate limit is 10 apps/address/day — the script must respect it), `carlos route -tunnel` (remote-host-agent plan Task 1).
- Produces: an idempotent script an operator runs from a dev-credentialed machine, in batches across days (55+ apps vs. the 10/day limiter), plus edge-side tunnel route backing.

- [ ] **Step 1: Write the script:**

```bash
#!/usr/bin/env bash
# Seed the Pi demo fleet on the dev platform: N resident + M parked demo
# instances, all resident in region "pi" (the Pi's own data bucket — no
# placement machinery, residency IS placement), edge routes backed by the
# Pi's reverse channel.
#
# The console API's app-create limiter is 10/address/day, so run this in
# daily batches: seed-pi-demo.sh <start-index> <count>. State is the dev
# platform itself — re-running an already-created index is a no-op.
set -euo pipefail

START=${1:?usage: seed-pi-demo.sh <start-index> <count>}
COUNT=${2:?usage: seed-pi-demo.sh <start-index> <count>}
TUNNEL_NAME=${CARLOS_PI_TUNNEL_NAME:?set CARLOS_PI_TUNNEL_NAME (the Pi's channel name)}
if (( COUNT > 10 )); then
  echo "warning: console API limits app creation to 10/address/day" >&2
fi

for i in $(seq "$START" $((START + COUNT - 1))); do
  app=$(printf 'pi-demo-%03d' "$i")
  if carlos apps ls | grep -q "^${app}\b"; then
    echo "exists: $app"
  else
    carlos apps create "$app"
    echo "created: $app"
  fi
done

echo
echo "Next, on the DEV EDGE box, back each new hostname with the Pi channel:"
echo "  carlos route -host <hostname-of-app> -tunnel ${TUNNEL_NAME}"
echo "and on the PI, add the matching local routes (carlos add / adopt as usual)."
echo "First 5 apps stay resident (no hibernate flag); the rest get the"
echo "hibernate flag on their Pi-local routes so they park."
```

  Before committing, verify the verb names against the CLI actually on main (`carlos apps -h` / cli.go): if the listing verb is `carlos apps list` rather than `ls`, or create takes flags (account, region), match reality — the PR #52 branch is the authority. Adjust the grep accordingly.
- [ ] **Step 2:** `chmod +x scripts/seed-pi-demo.sh && bash -n scripts/seed-pi-demo.sh` → syntax-clean.
- [ ] **Step 3: Commit** — `scripts: pi demo fleet seeding (batched under the 10/day app-create limit)`.

---

### Task 3: Region-pi runbook (concrete env, dev values)

**Files:**
- Create: `infra/dev/region-pi.md` (create the `infra/dev/` directory; it mirrors where the hq physical runbook will live for tito)

**Interfaces:**
- Consumes: `infra/remote-host.md` (the generic software half, remote-host-agent plan Task 8); this file is the dev-Pi-specific instantiation.

- [ ] **Step 1: Write the runbook:**

```markdown
# Region pi — Raspberry Pi 4 host on the dev platform

Hardware: Raspberry Pi 4, 4 GB. Storage: SSD over USB3 strongly preferred;
high-endurance SD acceptable for the demo (SQLite + WAL streaming is the
I/O load, and SD I/O is the honest constraint on this board).

OS: 64-bit Raspberry Pi OS Lite — MANDATORY. Hosts pick release artifacts
by GOOS-GOARCH; this Pi resolves linux-arm64, the same artifact the
Graviton fleet runs. 32-bit resolves nothing.

Follow infra/remote-host.md with these dev-platform values:

- Tofu: instantiate infra/modules/region-remote-host in the dev root
  (platform-infrastructure repo) as:
      module "region_pi" {
        source                = "git::https://github.com/carlosframework/platform.git//infra/modules/region-remote-host"
        region_code           = "pi"
        data_bucket_name      = "carlos-dev-pi-640012953448"
        deployment_bucket_arn = <dev deployment bucket ARN>
      }
  Apply from the platform-infrastructure checkout (operator step — the
  root module is not in this repo).
- /etc/carlos/credentials: the module's access key output (0600).
- /etc/carlos/host.env additions beyond the standard agent env:
      AWS_SHARED_CREDENTIALS_FILE=/etc/carlos/credentials
      CARLOS_HIBERNATE_BUCKET=carlos-dev-pi-640012953448
      STATUS_BOX_REGION="Pi · demo"
      CARLOS_TUNNEL_URL=https://<dev tunnel hostname>
      CARLOS_TUNNEL_TOKEN=<from the edge's CARLOS_TUNNEL_CLIENTS entry>
      CARLOS_TUNNEL_NAME=pi-box
- Dev edge host.env additions:
      CARLOS_TUNNEL_HOST=<dev tunnel hostname, DNS → dev edge>
      CARLOS_TUNNEL_CLIENTS=pi-box=<token>
  (Restart the dev edge to pick these up. Mint the token with
  `openssl rand -hex 32`; it lives only in these two env files.)
- No live fallback: no other host gets IAM on the pi bucket. A dark Pi
  shows UNREACHABLE in the fleet view and `carlos status -live`; instances
  resume when it re-dials. This is the approved demo posture.

Seeding: scripts/seed-pi-demo.sh (batches of ≤10/day — console limiter).
Target: ≥5 resident + ≥50 parked.

## Demo acceptance (run these, tick them)

- [ ] Pi appears in `carlos status -live` with metrics + tunnel=connected.
- [ ] A resident instance serves through the dev edge over the channel.
- [ ] A parked instance wakes on first request through the channel.
- [ ] Pull Wi-Fi, restore it: next request succeeds after re-dial
      (seconds — the bound the e2e test asserts in-repo).
- [ ] Power off: fleet shows UNREACHABLE (age, no stale numbers).
      Power on: serving resumes; `carlos status -live` confirms nothing
      migrated (instances still pi-resident).
```

- [ ] **Step 2: Commit** — `infra: region-pi runbook — Pi 4 as dev-platform instance host`.

---

### Task 4: Final verification + PR + website batch

- [ ] **Step 1:** `go build ./... && go vet ./... && go test ./... -count=1` (unchanged code, but the gate is unconditional) + `tofu fmt -check infra/modules/region-remote-host` → clean.
- [ ] **Step 2:** Open the PR: "Raspberry Pi instance host: region pi on the dev platform". Body links the spec, the remote-host-agent PR it stacks on, and lists the operator steps that remain manual (tofu apply in platform-infrastructure, token mint, Pi hands-on, seeding batches). Draft until the remote-host-agent PR merges.
- [ ] **Step 3:** At merge: website-feature-sync batch — the "CARLOS on a Raspberry Pi" story (tag/tap + website PR together; apex deploy stays manual).
- [ ] **Step 4:** After the live demo acceptance boxes in `infra/dev/region-pi.md` are ticked by the operator, record actual measured numbers (resident count achieved, wake latency, reconnect time) back into that file — measured, not asserted.
