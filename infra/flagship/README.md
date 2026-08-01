# 🤖 Flagship deployment — operator notes

> 🤖 Written by an LLM (Claude), per factor X.

AWS account **271376211898** (adopted from Keymail, spec §12), profile
`keymail`, eu-west-1. State: `s3://carlos-tfstate-271376211898/flagship/`.

## State (2026-08-01)

- ✅ Base stack applied (15 resources); IE box `i-0da792cabf8951fda`,
  EIP **99.81.104.219**, `carlos-edge` ACTIVE (build 2024e50).
- ✅ Mail stack applied (13 resources): `kass.training` SES identity +
  DKIM CNAMEs in DNSimple, `kass-signin` config set, `carlos-kass-smtp`
  user. DKIM propagation/verification pending — check
  `aws --profile keymail sesv2 get-email-identity --email-identity kass.training`.
- ✅ Secrets copied and byte-verified: `/carlos/kass/{prod,devbox}/pepper`,
  `/carlos/kass/prod/smtp-{user,pass}`.
- ✅ Release keys provisioned (`/carlos/release-key`); smoke static site
  serves at `https://smoke.99.81.104.219.sslip.io/` with a real LE cert.
- ✅ Kass `aedcae3` shipped to the deployment bucket (not yet promoted).

## Operator queue

1. **Promote pending releases** (needs the SSM signing keys):

   ```
   CARLOS_BIN=./carlos bash infra/scripts/promote-pending.sh
   ```

2. **Kass rehearsal** (after 1; runs a restored copy on a rehearsal
   hostname, no production impact):

   ```
   bash infra/scripts/rehearse-kass.sh
   ```

   Needs the restored data at /tmp/claude-1001/kass-data (this session
   restored + integrity-checked it: registry ok, 3 people, 3 instances).

3. **Root email re-home** (whenever): move this account's root email to a
   carlosframework.com / carlosplatform.com address (spec §12).

## Kass cutover go/no-go checklist (Plan B task B6)

- [ ] Peppers copied to `/carlos/kass/...` SSM and byte-verified
- [ ] SES DKIM Success + test send delivered (production access, no sandbox)
- [ ] Kass restored on flagship box; `/api/library` 200 via `--resolve`
- [ ] `carlos ops restore-verify` green against `carlos-data-ie-…/kass/`
- [ ] Rehearsal freeze-to-serving time recorded (target < 10 min)
- [ ] Rollback rehearsed: DNSimple `home.kass.training` A back to old EIP
      + old `kass.service` restart

Cutover: stop old kass → final litestream delta → start new → smoke via
`--resolve` → flip DNSimple `home` A record (TTL 300) → watch cert issue +
real passkey sign-in. Old account frozen 30 days, then a teardown plan.
