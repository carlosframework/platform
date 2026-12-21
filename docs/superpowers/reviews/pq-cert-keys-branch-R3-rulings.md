# pq-cert-keys: Paul's rulings after branch review round 3

Recorded 2026-12-22. Round 3 (`CODEX-FINDINGS-pq-cert-keys-branch-R3.md`) was
NOT READY with one P1 of a single cause; the census was APPROVED. Paul chose
"fix + scoped round 4":

1. **Covered names never reach the inner chain, refused up front.** Except an
   ALPN-01 hello, a name the wildcard covers never delegates to the inner
   chain (import layer or autocert). The wildcard layer calls `coveredCert`
   with whatever import is eligible in the same snapshot, or none.
2. **Release guard.** Any `go build` outside the exact
   `CGO_ENABLED=0 GOWORK=off go build` prefix fails, including a second
   occurrence on an accepted line.
3. **GODEBUG guard.** The `UnsetEnvironment=` exception applies only in
   systemd unit files.
4. The stale "dead directory" comments are corrected.

Paul's go for one Astra round 4, limited to the fix diff. Then hosted CI
with `CI-Checks: all`, and the branch goes to Paul to say merge.
