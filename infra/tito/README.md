# 🤖 Tito deployment — operator notes

> 🤖 Written by an LLM (Claude), per factor X.

AWS account **665106592142** (Tito's own; self-hosted deployment), profile
`titogo`, eu-west-1 (IE) first. State: `s3://carlos-tfstate-665106592142/tito/`.

## State (2026-08-01)

- ✅ Stack applied (21 resources): IE box `i-025a0b70f3d93304d`, EIP
  **54.228.234.85**, `carlos-edge` ACTIVE (build 2024e50);
  `ie.go.tito.io` → the EIP; svc/pdf Gotenberg box up
  (`i-0bb7069abfa36b2aa`, private 172.31.11.159). Hetzner DNS untouched.
- ✅ Release key provisioned (`/carlos/release-key` in 665106592142).
- ✅ titogo `ff61d3b` shipped to the deployment bucket (not yet promoted).

## Operator queue

1. **Promote pending releases**: `bash infra/scripts/promote-pending.sh`
   (also covers the flagship's Kass promote).
2. **titogo canary** (after 1): stage a canary instance at
   `platform.ie.go.tito.io` per Plan C task C2 — route via
   `carlos add -app titogo -kind instance -addr 127.0.0.1:8443
   -channel canary/platform-adoption platform.ie.go.tito.io` on the box,
   plus a Route53 A record for `platform.ie.go.tito.io` (or reuse the
   `ie.go.tito.io` alias with a CNAME).
3. **Set svc/pdf basic-auth** via SSM session: write a
   `user bcrypt-hash` line to `/etc/caddy/pdf-basicauth` on the svc-pdf
   box and `systemctl restart caddy`.

## Hetzner cutover go/no-go checklist (Plan C task C4)

- [ ] titogo canary green at `https://platform.ie.go.tito.io`
      (full canary checklist: magic-link sign-in, seeded event, checkout)
- [ ] Fleet restore rehearsed from `titogo-litestream-…/hetzner/`;
      duration recorded (= freeze window)
- [ ] `carlos ops restore-verify` green against `carlos-tito-ie-…/titogo/`
- [ ] Rollback rehearsed: Route53 `go.tito.io` + `*.go.tito.io` back to
      62.238.45.61 + restart Hetzner units

Cutover: stop `titogo-router` + `titogo@*` on Hetzner → final litestream
delta restore on IE → start under carlos → smoke via `--resolve` → flip
Route53 A records (TTL 60) → watch. Hetzner box frozen 30 days.
