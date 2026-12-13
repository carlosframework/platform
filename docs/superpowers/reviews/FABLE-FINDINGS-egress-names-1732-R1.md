# Fable whole-branch review, egress names (#1732), round 1

Reviewer: Fable (claude -p --model claude-fable-5-2, read-only tools), tip b00573697. Final answer verbatim below.

**Verdict up front: READY AFTER FIXES.** No P1. The root boundary, wire compatibility, failure semantics and propagation all hold for the Tito fleet-box ElastiCache case; two P2s are worth fixing before merge.

## What I ran

- Passed: `internal/egressname`, `internal/egressaddr`, `internal/apppolicy` (whole packages); `TestEgressDesired*` in `internal/instancectl`; the `EgressName*` tests in `internal/host`; `TestReconcileKeepsResolvedNameAddresses`; the two console door tests; `TestForward*` in `internal/registry`.
- Not run: the root-package CLI tests (`TestAppsPolicyNames`, `TestEgressReasonNames`) — the sandbox's Go cache is read-only for that package — and the darwin/windows cross-builds.
- A wider `-run Name` in `instancectl` hit `TestPlan14ExecPeerNamespaceTransition`, which fails here only because the sandbox refuses unix sockets.

## P1

None.

## P2

**P2-1. The import swap resets a live row's name tokens to empty.**
- Evidence: `internal/provision/reconcile.go:2092` passes `policies.cols(rec)` (unmerged) to `swapImport`, which writes it over the existing row at `internal/provision/seedswap.go:192`. Only `forRow` merges (`apppolicy_reconcile.go:243`).
- Failure: a seed import on a host with a name allow rewrites the column to `<name>=`. Root revokes every resolved address until the names loop refills the token and the nudge lands, about 2 to 4 s. If the name was the only allow and `carlos-instances.slice` holds none, the units restart (`egress.go:702-709`).
- Fix: `ap.EgressAllow = egressaddr.MergeNameAddrs(ap.EgressAllow, row.EgressAllow)` in `swapImport`, plus a test.
- Invariant: "a converge never undoes a resolution" (forRow's own comment).
- Related, P3: freshly minted rows (`reconcile.go:2151`, `2218`) start with the name closed for the same few seconds. Seeding from a sibling row of the same account and app on the box would close that.

**P2-2. DNS-driven revokes inherit "a revoke whose nudge fails restarts the units".**
- Evidence: `internal/instancectl/egress.go:716-718`. A lapsed address is a removal, so it is owed as `dueRevoke` (`egress.go:630`).
- Failure: five minutes after every failover the old node's address leaves the token (`egressname/cache.go:231-235`). If `set-property` on a running unit fails transiently then (systemd slow under load), root try-restarts tito-classic/pro/billing. Until now only an operator's deliberate revoke could reach that path; now a DNS change does, unattended.
- Fix: either rule it accepted in the design's Root section, or have root keep a revoke owed and retry the nudge for a few passes when the removed addresses came only from name tokens. Root can remember each host's last name-derived set in memory.
- Invariant: brief item 4, no lookup-driven path may restart units. Low likelihood, high impact; a ruling is enough to downgrade it to P3.

## P3 (follow-up list)

1. **Store read on every pass.** `readFleet` runs each pass that has names (`egress_names.go:178`), so one `ListETags` of `control/edges/` every 15 to 30 s per platform box. On a fleet box it is one door request each pass that always answers 404 (`fleetapi.go:366-368`). Cache the inventory, and the refusal, for a few minutes.
2. **Dead names keep their addresses indefinitely.** A persistent NXDOMAIN keeps the last addresses until the policy changes (`cache.go:208-216`). That follows the design, but a deleted cluster's addresses stay open and only `status --layout` shows it. Add an alert on `FailingSince` beyond some hours.
3. **Refresh blocks the token rewrite.** During a nameserver outage, 40 names can hold the loop for about 50 s (8 at a time, 10 s each), which delays filling a new row from names already resolved. Rewrite from the cache before `Refresh` as well as after.
4. **Restart drops lingering addresses.** The first good answer after an agent restart replaces the token wholesale, because `seen` starts empty. Seed `seen` from the row's token.
5. **Converge can briefly overwrite a fresh resolution.** A re-sign's `SetPolicy` (`reconcile.go:1184`) writes the token it read at the start of the pass. The loop restores it within one beat, but the new address is revoked for about 4 s. A compare-and-swap on the egress part would remove the window.
6. **Zone-owner trust.** Granting a name lets whoever controls its zone point the allow at any private address the box can reach, bar fleet boxes, loopback and metadata. Worth one line in the design; fleet boxes are also unchecked against other boxes (accepted, as `not_checked`).
7. **`IsName` edge.** `abc.de:6379` (only a-f letters before the port) falls through to the address parser and gets the wrong refusal (`names.go:65-77`).
8. **Test gaps.** No test for P2-1's writers, for an answer whose addresses are all refused emptying a token, or for nudge-to-root on a name-only row.

## Checked and sound

- **Root boundary.** `desired` (`egress.go:978-1050`) takes single addresses only from a token and runs each through `ParseEntry`, `AllowedPrefix` and the local-address check. It caps a name at 8 and the host at 64, and the 8-entry close-all rule is unchanged. Root reads nothing new.
- **Fleet boxes.** They open the door store (`agent.go:5464-5467`); the door's 404 maps to `ErrRefused`, so names resolve unchecked rather than never.
- **Two writers.** Merge plus compare-and-swap gives no standing fight. A dropped name, an expired policy or a demo clears the token.
- **Wire.** The signature covers the payload bytes and older boxes decode `egress_names` away. An older root refuses the token alone.
- **DNS client.** ID, question and response bit are checked; TCP on truncation; every exchange and lookup is bounded.
- **Failover timing.** A new node address reaches running copies in about 20 s worst case (15 s minimum TTL, 2 s loop beat, 2 s nudge), with no swap.
