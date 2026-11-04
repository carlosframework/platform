# Region HA follow-ups branch: P3 follow-up list

From the per-task and branch reviews of branch region-ha-followups (2026-11-03/04). None starts a review round.

- Item 1 r1 P3-1: "unbound" means no row in this box's local identity registry; the fixed-identity config and not-yet-loaded S3 box records are not consulted. State the definition above `departureIdentities.Proof`.
- Item 1 r1 P3-2: no witness drives `AdoptHost` through a successful unbound fallback counting EC2 calls and log lines.
- Item 1 r1 P3-3: the "context error" row of the Proof classification has no test.
- Branch r1 P3-1: a binding made by the identity walk has no observation, so item 1 treats it as bound and refuses the visitor EC2 fallback on a box that never saw the peer alive.
- Item 2 r1 P3-1: every finalizer page carries the reason `termination_unproven`, including lifetime changes and a proven termination whose follow-up failed. Map causes to codes.
- Item 2 r1 P3-2: the page throttle is per box, in memory; each survivor pages hourly per host and a restart resets it.
- Item 2 r1 P3-3: the production witness does not show the second adoption attempt reached the proof check.
- Item 2 r1 P3-4: the `ref == ""` fallback in reportTakeover is unreachable.
- Item 5 r1/r2 P3-4: the P1-1 witness's "B not suspect" checks rely on B's success note landing before A's failure note; comment it.
- Item 5 r2 P3-5: time queued behind a healthy connect still comes out of the handshake budget (pre-existing).
- Census P3-2 / branch P3-6: the retained-edges page subject is now prose, not `ha_departure_edges_retained`; check alert routing filters before the roll.
- Branch r1 P3-3: the identity-map character set is enforced only by `carlos system host-env write`, not when a hand-written host.env is read.
- Branch r1 P3-4: the runbook should quote the exact `publish-record` command and name the departure log line an operator searches for.
- Branch r1 P3-5: the permission notice says "read and delete edges files"; the same fault also comes from opening the bucket and indexing the deletion.
- Branch r1 P1-1 (fixed as docs): Ruling P17 assumed an operator could replace `control/boxes/<ref>.json`; the bucket policy `BoxRecordsAreNeverDeleted` forbids it. The runbook now says a recreated fixed box takes a new reference. If reusing a reference is ever needed, it needs a ruling to lift that policy statement.
- Branch r2 P3-1: records of departed fixed references stay in the bucket for good; boxes that never bound one re-read it on each identity walk (backoff up to 300 s).
- Branch r2 P3-2: the runbook's SSM scope sentence depends on `ssm_parameter_arn`; the role-level copy route does not mention KMS decrypt for a parameter encrypted in another region.
