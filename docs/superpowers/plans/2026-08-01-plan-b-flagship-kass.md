# 🤖 Plan B: Flagship Deployment + Kass Migration Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

> 🤖 Written by an LLM (Claude), per factor X.

**Goal:** The flagship CARLOS deployment live in the Keymail AWS account (271376211898) with Kass serving production from it, off Kass's own account (640012953448).

**Architecture:** One `region` of the flagship (eu-west-1) — one Graviton box running `carlos agent`, one deployment bucket, one data bucket — with Kass as a whole-app `routed` tenant (its own internal per-person machinery unchanged, fronted by the carlos edge over a TCP upstream). Kass's litestream replicas move buckets; its SES identity re-verifies in the flagship account, which already has production access.

**Tech Stack:** OpenTofu (aws ~> 6.0, dnsimple ~> 1.5), AWS profile `keymail`, DNSimple account 74881 (`DNSIMPLE_TOKEN` env), Debian arm64 on t4g.small, `carlos` binary from Plan A.

## Global Constraints

- AWS account 271376211898 only (profile `keymail`); Kass account 640012953448 is READ-ONLY throughout (profile `kass`) — nothing there is modified or deleted in this plan.
- Buckets: `carlos-flagship-271376211898` (deployment), `carlos-data-ie-271376211898` (regional data), `carlos-tfstate-271376211898` (state). eu-west-1.
- Tofu owns boxes/buckets/IAM/static DNS; the platform owns routes/releases/dynamic DNS. Nothing account-shaped in tofu state.
- **Irreplaceable-first rule:** the SSM peppers (`/kass/prod/pepper`, `/kass/devbox/pepper`) are copied and verified before any box in the new account touches a restored `registry.db`.
- **Hostname stability rule:** `home.kass.training` keeps its exact name — passkey RP IDs bind to it; a rename without the RPID crossover drill permanently orphans training logs.
- **Cutover hold:** the production DNS flip (B6) is staged, rehearsed, and HELD for explicit user go. Everything before it is non-destructive to the running service.
- Keymail's existing infra in 271376211898 is untouched — new resources only, `carlos-` prefixed.

---

### Task B1: Flagship tofu skeleton

**Files:**
- Create: `infra/flagship/main.tf`, `infra/flagship/region-ie.tf`, `infra/flagship/host-init.sh`, `infra/flagship/outputs.tf`, `infra/flagship/.gitignore` (`*.tfstate*`, `.terraform/`)

**Interfaces:**
- Produces: outputs `ie_eip` (public IP), `deployment_bucket`, `data_bucket_ie`, `host_role_arn`.

- [ ] **Step 1: Bootstrap the state bucket by hand** (state can't store its own bucket):

```bash
aws --profile keymail s3api create-bucket --bucket carlos-tfstate-271376211898 \
  --region eu-west-1 --create-bucket-configuration LocationConstraint=eu-west-1
aws --profile keymail s3api put-bucket-versioning --bucket carlos-tfstate-271376211898 \
  --versioning-configuration Status=Enabled
aws --profile keymail s3api put-public-access-block --bucket carlos-tfstate-271376211898 \
  --public-access-block-configuration BlockPublicAcls=true,IgnorePublicAcls=true,BlockPublicPolicy=true,RestrictPublicBuckets=true
```

- [ ] **Step 2: Write `main.tf`:**

```hcl
terraform {
  required_version = ">= 1.10"
  backend "s3" {
    bucket       = "carlos-tfstate-271376211898"
    key          = "flagship/terraform.tfstate"
    region       = "eu-west-1"
    profile      = "keymail"
    use_lockfile = true
  }
  required_providers {
    aws      = { source = "hashicorp/aws", version = "~> 6.0" }
    dnsimple = { source = "dnsimple/dnsimple", version = "~> 1.5" }
  }
}
provider "aws" { region = "eu-west-1", profile = "keymail" }
provider "dnsimple" { account = "74881" } # DNSIMPLE_TOKEN from env, never a file

locals { account = "271376211898" }

resource "aws_s3_bucket" "deployment" {
  bucket = "carlos-flagship-${local.account}"
  lifecycle { prevent_destroy = true }
}
resource "aws_s3_bucket" "data_ie" {
  bucket = "carlos-data-ie-${local.account}"
  lifecycle { prevent_destroy = true }
}
# versioning Enabled + full public-access block + AES256 on BOTH buckets
# (four aws_s3_bucket_versioning / _public_access_block / _server_side_encryption_configuration
#  resources, same shape as Kass's infra/main.tf backups bucket — copy that shape)
```

- [ ] **Step 3: Write `region-ie.tf`** — Debian 13 arm64 AMI (data lookup, owner `136693071363` Debian, name `debian-13-arm64-*`), `aws_instance` t4g.small 20GB gp3 encrypted, `aws_eip`, SG (80/443 world, 22 world for now), IAM role `carlos-flagship-host` with policy: full object CRUD on both buckets + `ssm:GetParameter` on `arn:aws:ssm:eu-west-1:271376211898:parameter/carlos/*`; instance profile; `user_data = host-init.sh` (`user_data_replace_on_change = true`).
  `host-init.sh`: create `carlos` user, dirs `/data /opt/carlos /run/carlos` (tmpfiles.d for /run), install nothing else — the binary arrives in B2. Debian: `apt-get install -y unattended-upgrades`.
- [ ] **Step 4:** `cd infra/flagship && tofu init && tofu plan` — review: creates only `carlos-*` resources; nothing keymail-named in the plan. Then `tofu apply -auto-approve`.
- [ ] **Step 5: Verify** `aws --profile keymail ec2 describe-instances --filters Name=tag:Name,Values=carlos-flagship-ie --query '...PublicIpAddress'` answers; `ssh` reachable.
- [ ] **Step 6: Commit** `infra: flagship skeleton — ie region, buckets, host role` (never commit tfstate).

---

### Task B2: Bootstrap the box with carlos

- [ ] **Step 1:** Build `carlos` for linux/arm64 (`make build GOOS=linux GOARCH=arm64`), scp to the box, `sudo ./carlos bootstrap`, confirm `systemctl status carlos-edge` active, `curl -s http://127.0.0.1/healthz` (edge answers on :80 for unknown-host probe → fallback; healthz endpoint on the edge itself).
- [ ] **Step 2:** Host env `/etc/carlos/host.env`: `CARLOS_DATA_DIR=/data`, `CARLOS_HIBERNATE_BUCKET=carlos-data-ie-271376211898`, `CARLOS_HIBERNATE_REGION=eu-west-1`, `CARLOS_RELEASE_PUBKEY=<generated>` — generate the deployment's Ed25519 release keypair now: seed → SSM `/carlos/release-key` (SecureString), pubkey → host env + committed to `infra/flagship/README.md`.
- [ ] **Step 3: Smoke:** ship the Plan A `testdata/echoapp` through the real bucket (`carlos ship`/`promote`/`add echo.<eip>.sslip.io -addr ...`), GET it over HTTPS with the ACME cert. This proves edge+release+adopt on real infra before Kass arrives.
- [ ] **Step 4: Commit** any host-config docs; record box + EIP in `infra/flagship/README.md`.

---

### Task B3: Kass ships as an app

**Interfaces:** Kass runs as ONE route: `Kind=instance`, `App=kass`, `Addr=127.0.0.1:8080`, `Hibernate=false` (resident v1 — Kass's own internal activator keeps doing per-person hibernation inside the app).

- [ ] **Step 1:** Build Kass from `origin/main` in a throwaway worktree of `/home/paulca/github.com/kasstraining/kass` (linux/arm64, `CGO_ENABLED=0`, ldflags version stamp — same flags as its `scripts/deploy.sh`).
- [ ] **Step 2:** `carlos ship -app kass -kind binary -version <sha>` + `carlos promote kass <sha> stable`.
- [ ] **Step 3:** On the box: systemd unit `kass.service` from Kass's `infra/prod/prod-init.sh` (User=kass, `EnvironmentFile=/data/kass.env`, `ExecStart=/opt/carlos/live/kass serve`), where `live/kass` is the adopt symlink — **Kass's updates now ride carlos channels.** `/data/kass.env`: `KASS_ADDR=127.0.0.1:8080`, `KASS_ORIGIN=https://home.kass.training`, `KASS_RPID=home.kass.training`, `KASS_DATA=/data/kass`, pepper + SMTP from SSM (B4/B5).
- [ ] **Step 4:** `carlos add -app kass -slug kass -kind instance -addr 127.0.0.1:8080 -channel stable home.kass.training` — route registered; edge will request the cert on first hit (post-DNS; until then a staging hostname `kass.<eip>.sslip.io` route serves for verification).

---

### Task B4: Move the irreplaceables

- [ ] **Step 1: Peppers** (the single point of data loss — do first, verify byte-equality):

```bash
for p in /kass/prod/pepper /kass/devbox/pepper; do
  v=$(aws --profile kass ssm get-parameter --name $p --with-decryption --query Parameter.Value --output text)
  aws --profile keymail ssm put-parameter --name /carlos$p --type SecureString --value "$v"
  n=$(aws --profile keymail ssm get-parameter --name /carlos$p --with-decryption --query Parameter.Value --output text)
  [ "$v" = "$n" ] && echo "$p OK" || echo "$p MISMATCH — STOP"
done
```

- [ ] **Step 2: SES in the flagship account** (add to `infra/flagship/mail.tf`, apply): `aws_ses_domain_identity` `kass.training` + `aws_ses_domain_dkim` + 3 `dnsimple_zone_record` DKIM CNAMEs (new tokens — the old account's records stay until teardown; DNSimple allows both), `aws_sesv2_configuration_set` `kass-signin` (same event destinations shape as Kass's, SNS topic `carlos-ses-deliverability` → email `paul@rslw.com`), IAM SMTP user `carlos-kass-smtp` (ses:SendRawEmail/SendEmail), SMTP creds → SSM `/carlos/kass/smtp-{user,pass}`. **Production access already enabled in this account — Kass's open sandbox case (178507863100598) becomes moot.**
- [ ] **Step 3: Verify** DKIM shows `Success` (`aws --profile keymail ses get-identity-dkim-attributes --identities kass.training`) and a test send from the box delivers (to `paul@rslw.com`).

---

### Task B5: Data rehearsal — restore, run, verify (no production impact)

- [ ] **Step 1:** On the flagship box, restore Kass prod from its live replica (read-only against the old bucket — grant via bucket policy is NOT needed: run the restore locally with the `kass` profile creds exported temporarily, or `aws s3 sync` the `prod/` prefix; never write to the old bucket):
  `litestream restore -o /data/kass/registry.db s3://kass-litestream-640012953448/prod/registry.db` + each `prod/instances/<ref>.db`; `PRAGMA integrity_check` on every restored DB.
- [ ] **Step 2:** Start `kass.service` with the copied pepper; `curl -s https://kass.<eip>.sslip.io/api/library` returns 200; sign-in email arrives (production SES!); a seeded smoke account's data reads correctly.
- [ ] **Step 3:** Point Kass's litestream (the box's `carlos ops litestream` fleet config) at `carlos-data-ie-271376211898` prefix `kass/` and prove `carlos ops restore-verify` green — **the flagship now holds a complete, verified, independently-replicated copy.**
- [ ] **Step 4:** Record rehearsal timing (restore duration = the cutover freeze window; expect minutes — Kass is small).

---

### Task B6: Cutover — staged, rehearsed, HELD

The flip itself, for when the user says go (everything above leaves the old prod untouched and serving):

1. Freeze: stop `kass.service` on OLD box (5-min outage window begins; users see connection errors, no data risk).
2. Final sync: `litestream restore` the last generation on the flagship box (delta only — litestream replays from the old bucket).
3. Start `kass.service` on flagship; smoke `/api/library` + a real sign-in via `https://home.kass.training` resolved via `curl --resolve home.kass.training:443:<eip>`.
4. DNS: DNSimple `home.kass.training` A → flagship EIP (TTL 300). **Rollback = flip the record back and restart old `kass.service`** — old box and bucket remain intact for weeks.
5. Watch: edge issues the cert on first real hit; passkey sign-in verified by a real user (RP ID unchanged, must Just Work); `carlos ops restore-verify` green next morning.
6. Old account: litestream on the old box now double-writes nothing (service stopped) — leave everything in 640012953448 frozen for a 30-day cooling period; teardown is a future plan.

- [ ] **Step 1:** Rehearse steps 1–3 against the *rehearsal copy* (B5) with `--resolve`, timing it.
- [ ] **Step 2:** Write the go/no-go checklist into `infra/flagship/README.md` (pepper verified ✓, SES delivering ✓, restore-verify green ✓, rehearsal < 10 min ✓, rollback command tested ✓).
- [ ] **Step 3: HOLD.** Report readiness to the user; execute on their go.
