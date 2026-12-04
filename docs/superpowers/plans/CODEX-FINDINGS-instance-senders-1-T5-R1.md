# Task 5 review, round 1 (Astra, gpt-6-astra, on 37f1d592a)

No P1 findings. One P2 recording fix remains.

- **P2 — Committed census card omits two envelopes.** At `37f1d592a`, `docs/superpowers/notes/census-proposal-instance-senders-1.md:5` lists only `internal/mailwire`; the overlay at `internal/provision/testdata/plan14-root-reads-instance-senders-1.tsv:3–5` re-pins all three. Landing this commit leaves the approval card incomplete. **Fix:** commit the existing working-tree correction. **Invariant:** the committed card names every re-pinned envelope.

The code preserves the app-sender path’s behavior. Per-instance selection rejects absent, mismatched, scope-missing and removing records without fallback. Pause precedence, exact-address authorization, single-app domain ownership, sender-specific rate/cap keys, encoded tags and app-derived tenant match the specified rules. The old-mailer test and persisted-record pin support fail-closed rollout.

Census verdicts:

- **APPROVE `internal/mailer`** — `policy.go:156–166,277–287` reads the route-derived sender through the existing store and cache; validates its identity, scope, host and removal state. `policy.go:169–268` and `ses.go:73–90` preserve authorization and attribution. No new filesystem path or execution authority.
- **APPROVE `internal/mailsubmit`** — `proto.go:54–59` adds only the refusal code; no new read or authority.
- **APPROVE `internal/mailwire`** — `mailwire.go:83–120` adds wire fields; `instance.go:50–158` adds pure validation, tag encoding and address authorization. The existing domain checks remain required, with an additional single-app check.

Validation was static. Targeted tests could not start: Go attempted to update `go.mod`, which this session cannot write. No files edited or full suites run.

Round 1 has no P1; apply the card fix without reopening review.

**READY AFTER FIXES**