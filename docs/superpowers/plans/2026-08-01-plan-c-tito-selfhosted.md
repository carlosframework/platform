# 🤖 Plan C: Tito Self-Hosted Deployment Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

> 🤖 Written by an LLM (Claude), per factor X.

**Goal:** Tito's own CARLOS deployment live in the Tito AWS account (665106592142) — IE region first — with titogo running on it as its tenant, and the Hetzner cutover staged.

**Architecture:** Per the Tito infra spec (`../specs/2026-08-01-tito-production-infra-design.md`): IE (eu-west-1) hosts the edge/control plane; v1 stands up IE only (the other four regions are later tofu instantiations of the same module). titogo adopts in two stages: (1) whole-app tenant behind the carlos edge (like Kass in Plan B — titogo keeps its own router+instances internally), then (2) full adoption where titogo's `internal/carlos` is replaced by the platform (that stage lives in the titogo repo and is planned there once stage 1 is verified).

**Tech Stack:** OpenTofu (aws ~> 6.0), AWS profile `titogo` (assumes role `titogo-infra` into 665106592142), Route53 zone `tito.io`, Debian arm64 t4g.medium, Gotenberg on t4g.small, `carlos` binary from Plan A.

## Global Constraints

- AWS account 665106592142 (profile `titogo`), eu-west-1 first. DNS is **Route53** (`tito.io` zone exists) — not DNSimple.
- Buckets per the Tito spec: `carlos-tito-platform-665106592142` (deployment), `carlos-tito-ie-665106592142` (IE data), `carlos-tfstate-665106592142` (state).
- The Hetzner box (62.238.45.61) runs today's production untouched throughout; it has a **3.8 GB RAM redline** — never start extra processes there.
- The existing litestream bucket `titogo-litestream-665106592142` is read-only source material.
- **Cutover hold:** the `go.tito.io` + wildcard DNS flip is staged and HELD for explicit user go.
- Tofu owns boxes/buckets/IAM/static DNS; platform owns routes/releases/dynamic DNS.

---

### Task C1: Tito tofu skeleton (spec slice 1)

**Files:**
- Create: `infra/tito/main.tf`, `infra/tito/region-ie.tf`, `infra/tito/svc-pdf.tf`, `infra/tito/dns.tf`, `infra/tito/host-init.sh`, `infra/tito/outputs.tf`

- [ ] **Step 1:** Bootstrap `carlos-tfstate-665106592142` by hand (same three `aws s3api` commands as Plan B Step B1.1, profile `titogo`).
- [ ] **Step 2:** `main.tf` — same shape as Plan B's but: backend bucket `carlos-tfstate-665106592142` key `tito/terraform.tfstate` profile `titogo`; no dnsimple provider; deployment bucket `carlos-tito-platform-665106592142`; data bucket `carlos-tito-ie-665106592142` (both versioned, encrypted, public-blocked, `prevent_destroy`).
- [ ] **Step 3:** `region-ie.tf` — t4g.medium Debian arm64 + EIP + SG(80/443/22) + IAM role `carlos-tito-host-ie` scoped to the deployment bucket + the IE data bucket + `ssm:GetParameter` on `parameter/carlos/*`; same `host-init.sh` shape as Plan B.
- [ ] **Step 4:** `svc-pdf.tf` — t4g.small, Docker + Gotenberg pinned image behind Caddy basic-auth (port Kass's caddy-unit shape), SG ingress 443 **only from the IE box's EIP**, no bucket access, no volume beyond the OS. Outputs `pdf_url`. (Tito's invoice work can consume this immediately.)
- [ ] **Step 5:** `dns.tf` — Route53 records in the existing `tito.io` zone: `ie.go.tito.io` A → IE EIP. **NOT touched:** `go.tito.io` and `*.go.tito.io` (they keep pointing at Hetzner until cutover).
- [ ] **Step 6:** `tofu init && tofu plan` (review: nothing touches existing records or the litestream bucket) `&& tofu apply -auto-approve`; verify box + Gotenberg answer. **Commit** `infra: tito skeleton — ie region, buckets, svc-pdf, static DNS`.

---

### Task C2: Bootstrap + titogo as whole-app tenant on a canary hostname

- [ ] **Step 1:** `carlos bootstrap` the IE box (as Plan B2), host env pointing at the Tito buckets; generate Tito's own release keypair → SSM `/carlos/release-key` in 665106592142. (Separate deployment, separate trust root — by design.)
- [ ] **Step 2:** Build titogo from `origin/main` (linux/amd64 flags exist today; add arm64: `GOOS=linux GOARCH=arm64 CGO_ENABLED=0` — pure Go, no change needed), `carlos ship -app titogo`, promote to `canary/platform-adoption`.
- [ ] **Step 3:** Run titogo's OWN router as the app process on the box (`titogo router` with `TITO_REGISTRY=/data/titogo/registry.db`, dev-mode HTTP on `127.0.0.1:8443`), its instances as children exactly as on Hetzner (`titogo add` + systemd template ported by `carlos bootstrap`'s unit dir — copy `titogo@.service` from the titogo repo's `deploy/systemd/`, pointing at `/opt/carlos/live/titogo`).
- [ ] **Step 4:** `carlos add -app titogo -kind instance -addr 127.0.0.1:8443 -channel canary/platform-adoption platform.ie.go.tito.io` → seed one canary account (`titogo seed`) → **verify the full titogo canary checklist over HTTPS at `https://platform.ie.go.tito.io`** (sign-in magic link via Tito's existing SES SMTP creds, seeded event renders, checkout loads).
- [ ] **Step 5:** litestream: `carlos ops litestream` fleet config → `carlos-tito-ie-665106592142` prefix `titogo/`; `carlos ops restore-verify` green. **Commit** docs/notes.

---

### Task C3: Rehearse the Hetzner restore (no production impact)

- [ ] **Step 1:** Restore the full Hetzner fleet onto the IE box from `titogo-litestream-665106592142/hetzner/` (registry.db + every instance DB) into `/data/titogo-rehearsal/`; integrity-check all.
- [ ] **Step 2:** Boot the restored registry+instances on a rehearsal port; `curl --resolve go.tito.io:443:<eip>` through the carlos edge with a temporary route; verify sign-in + a known account's event page against production data (read-only checks only; **no emails: leave SMTP env unset in the rehearsal so sends log instead** — titogo's `mail.Logged` behavior).
- [ ] **Step 3:** Record restore duration (= cutover freeze window). Tear down the rehearsal processes.

---

### Task C4: Cutover — staged, HELD (spec slice 6)

For when the user says go:

1. Freeze: stop `titogo-router` + `titogo@*` on Hetzner (outage window begins).
2. Final litestream delta restore on IE box; start titogo under carlos.
3. Smoke via `--resolve` on `go.tito.io`: sign-in, `/api/version`, one instance page.
4. Route53: `go.tito.io` A + `*.go.tito.io` → IE EIP (TTL 60 first, raise later). **Rollback = point both records back at 62.238.45.61 and restart the Hetzner units.**
5. Existing accounts get residency `ie` in the carlos registry; Hetzner box frozen (not wiped) for 30 days.

- [ ] **Step 1:** Write the go/no-go checklist into `infra/tito/README.md` (rehearsal timing, rollback tested, restore-verify green, canary checklist passed).
- [ ] **Step 2: HOLD.** Report readiness; execute on user go.

---

### Task C5: Stage-2 adoption plan (deferred pointer)

Full adoption — titogo swaps `internal/carlos` for the platform (library or
binary contract, Tito-spec open question 1), per-instance hibernation under
the platform activator, root-domain identity port, self-serve signup,
remaining four regions — is planned **in the titogo repo** after C4
verifies, following its CLAUDE.md worktree/canary discipline. Not part of
this plan.
