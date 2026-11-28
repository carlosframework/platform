# Per-box platform update hold (#1442, B1)

Source: #1442. When a fleet box updates, its agent restarts and the copies of `--stateless --copies N` apps on it stop. Boxes update at random times within the spread, so two copy holders can restart together and the app returns a 503. Two automatic fixes are parked (fleet-update-turn, fleet-update-slots), and a console-held lease is being designed separately (design C). Operators cannot roll copy-holding boxes one at a time today: `carlos system update` has no per-box control, and copy placement is not operator-controlled. Release manager 8a3d302 approved B1 on 2026-11-28, under Paul's "go with recommended". Astra reviews, at most three rounds.

## Conditions (binding, from 8a3d302)

1. **Box-side only.** The box reads the hold from the system channel pointer it already reads (internal/release/systempointer.go; internal/host/systemleg.go observe). No new polling and no new per-box S3 reads.
2. **Status.** Holds show in `carlos system status`, with who set each one and when, plus its expiry.
3. **Expiry.** Holds expire by default. `--for` defaults to 2 h and is capped at 24 h, so a forgotten hold cannot leave a box stale. Holding a box that is not in the fleet, or not reporting (dead), is an error. The console decides this from the fleet's box rows and their status heartbeats.
4. **Old agents.** Older agents ignore the new field. `carlos system status` flags any held box whose running version is below the first version that honours holds (a constant in code), as "hold not honoured by this box's version". An operator must never believe a hold is in force when it isn't.
5. **Runbook.** A section in docs/site/cli.md, next to the "Fleets with apps that run more than one copy" section (branch docs-fleet-multicopy-roll), on rolling copy-holding boxes one at a time:
   - hold all copy holders except one;
   - update;
   - wait until `carlos system status` shows that box `current` and `carlos instances list` shows its copies Healthy;
   - release the next box, and repeat.

   Luna pass under Paul's delegation.

## Design

- **Commands.**
  - `carlos system hold --channel <c> --box <fleet>/<label> [--for 2h] [--reason "..."]` adds or refreshes a hold.
  - `carlos system release --channel <c> --box <fleet>/<label>` removes it.
  - `carlos system status --channel <c>` lists holds.

  The same permissions apply as for `update` (ops account owner, or on `CARLOS_SYSTEM_OPERATORS`).
- **Pointer.** The channel pointer gains a `holds` list. Each entry has the box identity exactly as the box knows itself (fleet and label), `set_by` (the console account or user), `set_at` and `until`. The pointer is signed as today.
  - Writing or removing a hold must NOT count as a new promotion. A box's update deadline (its spread draw), its seen watermark and the replay guard (`PromotedAt`, "of THIS write; the box's replay guard reads only this") must not treat a holds-only rewrite as a new release, or re-draw the spread.
  - Read systempointer.go and systemleg.go to find how a rewrite is told apart from a promote. If a holds-only rewrite cannot be told apart safely in the pointer, stop and report NEEDS_CONTEXT before building.
- **Box.** In the system leg's tick, a box that finds its own fleet/label in `holds` with `until` in the future does not ask root. It waits, re-checks each tick against the pointer it already has, and logs once when the hold starts and once when it ends. Moves of the pointer arrive as today, through the serial and the hourly floor. An expired hold is ignored.
  - Clock note: the box compares `until` with its own clock. Keep that tolerant: a hold expiring slightly early or late is acceptable. Say so in the doc text.
- **Expiry cleanup.** Expired entries can stay in the pointer until the next pointer write. The console drops expired entries on any write, and status labels them expired.
- **Errors.**
  - A box not in the fleet's rows, or with no status heartbeat within the usual "unreachable" window, is refused with a clear message.
  - `--for` above 24 h is refused.
  - A hold on a non-fleet (platform) box works the same way, if platform boxes follow the same pointer. Say what you found.
- **Mixed versions.**
  - An old agent ignores `holds`: status flags it, per condition 4.
  - An old console never writes holds.
  - A new CLI against an old console gets a clear error.

## Tests

- A held box does not apply, and applies after release or after expiry, with the deadline unchanged by hold writes. Test with a fake clock.
- A holds-only rewrite does not re-trigger or re-draw the spread on an unheld box.
- The console refuses an unknown or dead box and a `--for` over the cap. It records `set_by` and `set_at`.
- Status shows holds, expiry, and the old-version flag.
- Two boxes: hold one, update, then release. The rollout happens one box after the other.

## Global constraints

- Targeted tests only. Socket-binding packages need `TMPDIR=/tmp/g` with the sandbox off.
- Census: `make census-card`, CLAIMS, `make census-propose NAME=fleet-update-hold`.
- No tenant names. Journal and CLI text plain, with no em dashes. User-facing strings get the Luna pass (controller runs it).
- Commit subjects under 80 characters.
