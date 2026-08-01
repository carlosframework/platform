# 🤖 Flagship deployment — operator notes

> 🤖 Written by an LLM (Claude), per factor X.

AWS account **271376211898** (adopted from Keymail, spec §12), profile
`keymail`, eu-west-1. State: `s3://carlos-tfstate-271376211898/flagship/`.

## Operator queue (actions the agent could not take unattended)

1. **Apply the base stack** (15 resources, plan reviewed — buckets, IE
   box with SSM-only access, IAM):

   ```
   cd infra/flagship && tofu apply plan.out
   ```

   (If `plan.out` is stale, `tofu plan -out=plan.out` first and re-review:
   everything should be `carlos-*` named, nothing keymail-touching.)

2. **Apply the mail stack** (after 1; needs `DNSIMPLE_TOKEN` in env for
   the DKIM CNAMEs):

   ```
   cd infra/flagship && DNSIMPLE_TOKEN=... tofu apply
   ```

3. **Copy Kass's secrets** (blocked for the agent — credential material):

   ```
   bash infra/flagship/scripts/copy-kass-secrets.sh
   ```

   Copies both peppers + prod SMTP creds to `/carlos/kass/...` in
   271376211898, byte-verifying each. Values are never printed.

4. **Root email re-home** (whenever): move this account's root email to a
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
