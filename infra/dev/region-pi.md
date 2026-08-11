# Region pi — Raspberry Pi 4 host on the dev platform

Hardware: Raspberry Pi 4, 4 GB. Storage: SSD over USB3 strongly preferred;
high-endurance SD acceptable for the demo (SQLite + WAL streaming is the
I/O load, and SD I/O is the honest constraint on this board).

OS: 64-bit Raspberry Pi OS Lite — MANDATORY. Hosts pick release artifacts
by GOOS-GOARCH; this Pi resolves linux-arm64, the same artifact the
Graviton fleet runs. 32-bit resolves nothing.

Fleet boxes are now first-class in the console: the account Fleet tab
(`/a/{sqid}/fleet`) lists registered fleets and their boxes (with tags), and
`/a/{sqid}/fleet/byo` is the canonical box-add + hardening instructions —
prefer it over hand-assembling the steps below when walking someone else
through joining a box.

Follow infra/remote-host.md with these dev-platform values:

- Tofu: the customer root lives in `paulca/pi-fleet` (private), consuming
  `infra/modules/region-remote-host` by git URL. Apply from that repo; secret
  via `tofu output -raw pi_secret_access_key` there.
- /etc/carlos/credentials: the customer root's access key output (0600).
- /etc/carlos/host.env additions beyond the standard agent env:
      AWS_SHARED_CREDENTIALS_FILE=/etc/carlos/credentials
      CARLOS_HIBERNATE_BUCKET=pi-fleet-640012953448
      CARLOS_FLEET=pi
      CARLOS_REGION=fleet/pi
      CARLOS_STATUS_PREFIX=fleets/pi/
      STATUS_BOX_REGION="Pi · demo"
      CARLOS_TUNNEL_URL=https://tunnel.dev.carlosframework.com
      CARLOS_TUNNEL_TOKEN=<from carlos fleets add-box pi pi-box — shown once>
      CARLOS_TUNNEL_NAME=pi/pi-box
  `CARLOS_FLEET_BOX` is optional and defaults from `CARLOS_TUNNEL_NAME`'s
  label half.
- Fleet registration: `carlos fleets create -bucket pi-fleet-640012953448 pi`
  (a repeat answers 409 "that name is taken", safe but visibly errors) and
  `carlos fleets add-box pi pi-box` mint the fleet and box token (token shown
  once; rotation is NOT revocation — a compromised box needs detach). The dev
  edge picks up channels within ~2s, no restart required.
- No live fallback: no other host gets IAM on the pi bucket. A dark Pi
  shows UNREACHABLE in the fleet view and `carlos status -live`; instances
  resume when it re-dials. This is the approved demo posture.

**Flipping to the fleet API (issue #73, branch `worktree-fleet-api`, not yet
merged):** once that branch is on `main` and rolled to the dev edge, drop
`CARLOS_DEPLOYMENT_BUCKET` from the standard agent env on this box, and drop
the platform-bucket half of `region-remote-host`'s IAM grant
(`deployment_bucket_arn` unset on the `pi-fleet` tofu root — the module
defaults it to `""` and simply omits that statement). Keep
`AWS_SHARED_CREDENTIALS_FILE`/`CARLOS_HIBERNATE_BUCKET` exactly as above —
the Pi still owns its data bucket directly. `CARLOS_STATUS_PREFIX` becomes
optional at that point too (an unset value defaults to `fleets/<name>/` on
the door branch); keep the explicit line above until this doc is updated
post-merge, or drop it once verified.

Seeding: scripts/seed-pi-demo.sh (batches of ≤10/day — console limiter;
re-running an already-seeded batch is safe but not free, since the limiter
counts attempts, not successes, so only re-run a batch that actually
failed). Requires a carlos CLI build carrying PR #52's `apps create` verb —
seeding is blocked until #52 merges and a release ships. Apps are placed at
create via `-place fleet/pi`; records provision on the fleet's boxes
automatically once the Pi is joined.

Placement does NOT yet produce a route in the platform edge's own registry:
the Pi adopts fleet-placed records into ITS OWN registry (that's what makes
it serve them), but the platform edge routes from its own `reg.List()`, and
nothing creates that row there — `apps place`/`apps create -place` stamps
Region, it does not mint a route. Until fleet-route materialization lands
(follow-up), the edge-side step from before fleets existed is still
required: for each seeded hostname, on the dev edge box, run

    carlos add <hostname>

with NO `-tunnel` flag — placement already supplies the channel once the
route row exists and `apps place`/`apps create -place` has stamped Region,
so passing `-tunnel` here would fight that. This is a one-time step per
hostname; the dev edge's registry watcher picks up the new row within ~2s.

Target: ≥5 resident + ≥50 parked.

## Demo acceptance (run these, tick them)

- [ ] Console fleet page `/a/<sqid>/fleets/pi` shows `pi-box` with metrics + tunnel connected.
- [ ] A resident instance serves through the dev edge over the channel.
- [ ] A parked instance wakes on first request through the channel.
- [ ] Pull Wi-Fi, restore it: next request succeeds after re-dial
      (seconds — the bound the e2e test asserts in-repo).
- [ ] Power off: fleet shows UNREACHABLE (age, no stale numbers).
      Power on: serving resumes; `carlos status -live` confirms nothing
      migrated (instances still pi-resident).
