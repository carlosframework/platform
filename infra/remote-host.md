# Remote host runbook (software half)

A CARLOS host is anything that can reach the deployment bucket. A remote
host is OUTBOUND-ONLY: its whole network surface is outbound 443 to S3 and
the edge tunnel. No inbound port, no SSH path required by the platform.

Prereqs: systemd Debian-family OS, 64-bit (the artifact key is
GOOS-GOARCH — linux-arm64 or linux-amd64; a 32-bit OS resolves nothing).

## Steps

1. Provision the IAM principal + region data bucket
   (`infra/modules/region-remote-host`). Scope: deployment bucket + this
   host's own region bucket, and NOTHING else — wrong-region-fails-at-IAM
   holds off-cloud too. A scoped access key is acceptable to start; IAM
   Roles Anywhere is the long-term, hq-grade alternative (no long-lived
   key on the box at all).

2. Stage `/etc/carlos/credentials` (mode 0600):

       [default]
       aws_access_key_id=...
       aws_secret_access_key=...

   `carlos bootstrap -offcloud` refuses to proceed if this file is
   missing or not exactly 0600 — it will name this path in the error.

3. Stage `/etc/carlos/host.env` — the usual agent env, plus the
   credentials pointer and the three tunnel variables. All three tunnel
   variables are required together; if any is missing the dial-out loop
   stays inert (no crash, no retry storm — it just never dials):

       AWS_SHARED_CREDENTIALS_FILE=/etc/carlos/credentials
       CARLOS_TUNNEL_URL=https://<edge's reserved tunnel hostname>
       CARLOS_TUNNEL_TOKEN=<this host's token>
       CARLOS_TUNNEL_NAME=<this host's channel name>

4. Stage the binary at `/opt/carlos/carlos` (matching GOOS-GOARCH).

5. Run: `carlos bootstrap -offcloud`

   This does everything the normal `carlos bootstrap` does (units, dirs,
   service user, timers) and, before any of it, checks the credentials
   precondition from step 2 — a failed check leaves the box untouched. On
   a live root it also chowns the credentials file to the service user
   (still mode 0600).

6. `systemctl start carlos-edge.service`

7. Verify:
   - `journalctl -u carlos-edge` shows "tunnel connected".
   - The box appears in `carlos status -live` within one heartbeat
     (5 minutes + jitter).

## Edge side (once per edge box, not per remote host)

Set in the edge box's `host.env`:

    CARLOS_TUNNEL_HOST=<reserved hostname>
    CARLOS_TUNNEL_CLIENTS=name=token,name2=token2,...

`CARLOS_TUNNEL_HOST` must be a bare hostname — no port, no scheme. Each
name in `CARLOS_TUNNEL_CLIENTS` must match `^[a-z0-9-]{1,32}$` or the edge
refuses to boot.

`carlos route` repoints an EXISTING route — it does not create one. Add the
route first, then back it with the tunnel channel:

    carlos add <h>
    carlos route -host <h> -tunnel <name>

## Fleet boxes (customer fleets)

Fleet boxes use the same agent with the fleet env contract documented in
`infra/dev/region-pi.md` (the worked example) and specified in
`docs/superpowers/specs/2026-08-05-customer-fleets-design.md`. The `carlos add`
and `carlos route -tunnel` ceremony documented above applies only to platform
remote boxes (tito hq), NOT fleet boxes — fleet instances are placed at app
create time and boxes auto-join fleet registries.

## Managed fleets (console-provisioned EC2 boxes)

A managed fleet is different from the customer/off-cloud fleets above: the
CONSOLE provisions the boxes itself, on the deployment's own AWS account,
through its `compute.Provisioner` (AWS backend). The console box's host role
carries the provisioning authority; nothing here runs on the boxes it creates.

### 1. Apply the grant (pinfra)

The provisioning authority is a scoped inline policy on the console box's host
role: `flagship/compute-provision.tf` in the platform-infrastructure repo
(modelled on `tito/object-store.tf`). It grants EC2 launch/tag/terminate, the
`iam:*` verbs for the fleet instance profiles, and S3 for the fleet data
buckets — every statement scoped to the managed-fleet tag or the
`carlos-fleet-*` / `<bucket-prefix>-*` namespaces. **Apply is an operator
action** (same queue as the other flagship grants). Applying the grant alone
changes no behaviour — it only widens what the role MAY do once the backend
env below is set.

### 2. Set the env, then restart — in this order

The order is load-bearing: **grant applied → env set → console restart.**
Setting the backend before the grant is applied makes every launch fail at IAM;
setting env without restarting the console leaves the old process running the
old (no-compute) config. Set on the console box's `host.env`:

    CARLOS_COMPUTE_BACKEND=aws
    CARLOS_COMPUTE_BUCKET_PREFIX=carlos-fleet-flagship
    CARLOS_BOXES_QUOTA_DEFAULT=2

`CARLOS_COMPUTE_BUCKET_PREFIX` **must equal** `local.compute_bucket_prefix` in
`compute-provision.tf` — the S3 grant is scoped to `<prefix>-*`, so a mismatch
means the console can create no fleet bucket it can then reach. Fleet data
buckets are named `<prefix>-<fleet>`. `CARLOS_BOXES_QUOTA_DEFAULT` is the
per-account default box quota (`2` if unset). Like `CARLOS_STORE_*`, a set
`CARLOS_COMPUTE_BACKEND` with missing siblings is fatal at boot, not silent.

Then restart the console so it re-reads the env (see the console-restart rule
in the deploy runbook).

### 3. Pin the catalog AMI per region — never float it

Catalog AMI rows are pinned to an explicit `ami-…` id **per region, by the
operator.** Do NOT wire the catalog to a "most recent Debian" lookup: on
2026-08-03 a floating AMI selection silently re-pointed a box to a newer image
mid-fleet, and a box's image must never change under it without an operator
deciding so. The `region-host` module's own `data.aws_ami` lookup is for the
console box itself; managed-fleet catalog rows are hand-pinned.

Look up the current Debian arm64 AMI id for a region (Debian owns account
`136693071363`; the module's default name pattern is `debian-13-arm64-*`):

    aws ec2 describe-images --region eu-west-1 --owners 136693071363 \
      --filters 'Name=name,Values=debian-13-arm64-*' 'Name=architecture,Values=arm64' \
      --query 'sort_by(Images, &CreationDate)[-1].[ImageId,Name]' --output text

Record that exact `ami-…` id in the catalog row for that region, and update it
only when you deliberately choose to roll the fleet image.

### Per-account facts to confirm before enabling a region

Each of these fails a launch (or over/under-grants) if unmet, and none is
enforced by the grant itself:

- **A default VPC must exist in every catalog region.** The provisioner
  launches with no explicit subnet, so RunInstances fails `VPCIdNotSpecified`
  in any region whose default VPC was deleted. Confirm (or recreate) it per
  region before adding that region to the catalog.
- **AMIs and SSM parameters are region-scoped.** An `ami-…` id, and any
  `/carlos/*` SSM parameter the box reads, exist only in the region they were
  created in. Pin/stage them per region — a copied id from another region
  resolves to nothing.
- **Default EBS CMK.** The provisioner launches `Encrypted:true` with no
  `KmsKeyId`, which uses the AWS-managed `aws/ebs` key and needs no KMS grant.
  If the account has a **default EBS customer-managed key** set (EC2 → Settings
  → "Always encrypt new EBS volumes"), launches fail unless the console box
  role also gets `kms:CreateGrant` on that key. Confirm the setting per
  account; add the KMS grant to `compute-provision.tf` only if a default CMK
  is in force.

## Security note

In `-dev` (HTTP) edge mode the registration bearer token travels in clear
text. Tunnel hosts must only ever dial a real-TLS edge in production —
never point `CARLOS_TUNNEL_URL` at an HTTP edge outside a dev sandbox.

## Known limitations

- **Apps see the edge's IP, not the real client's.** A tunnel-backed request
  crosses two reverse-proxy hops: client → edge (over the internet), then
  edge → app (over the tunnel, on the remote host's own local edge). The
  second hop re-stamps `X-Forwarded-For`/`X-Forwarded-Proto` from its own
  immediate peer, so an app on a tunnel-backed host sees the edge's IP as
  client, and `X-Forwarded-Proto: http` even though the original request was
  TLS. This fails safe — client identity is dropped, never spoofed — but any
  app on a tunnel-backed host that logs or gates on client IP will be wrong
  today.
- **No WebSockets to a tunnel-backed host.** The tunnel transport can't carry
  a `Connection: Upgrade` handshake; every WebSocket attempt to an app on a
  tunnel-backed host fails with a 502 (loud, not a hang). Plain HTTP request/
  response is unaffected. RFC 8441 extended CONNECT is the likely future fix.

## Related

The hq PHYSICAL half (racking, power, network uplink for a region-hq box)
lands separately in `infra/tito/region-hq.md`. For the dev-platform Pi
instantiation of this runbook (concrete values, seeding), see
`infra/dev/region-pi.md`.
