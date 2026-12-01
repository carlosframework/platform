# Whole-branch review, round 3 (Astra, gpt-6-astra, on a62d5cc37)

- **R2 P1 — Resolved.** `SetAppPause` selects and writes the pause target under the lock held by `SetPerInstance`, preserving the compatibility sentinel ([perinstance.go](internal/mail/perinstance.go:161)). The signal-controlled test covers both orderings for switching on and off.
- **R2 P2 — Resolved.** Combined requests now apply the cap and pause; the HTTP regression test asserts both persisted changes ([apiinstancesender_test.go](internal/console/apiinstancesender_test.go:477)).

No new P1, P2 or P3 findings in `bb78b3eb5..a62d5cc37`. The Task 3 R4 fixes remain intact: SwitchOn/SwitchOff hold the app lock, unpinning checks dependencies under the domain lock, and serialization tests use signals.

Census verdicts at `a62d5cc3708bc5886449366758d9a34879c31125`:

| Envelope | Verdict | Evidence and basis |
|---|---|---|
| `.` | **APPROVE** | `accounts.go:872`, `mail_instance_cli.go:113`, `mail_cli.go:215`, `services.go:173`: API requests, validation and rendering; no additional root-local authority. |
| `internal/mailer` | **APPROVE** | `policy.go:156–226`, `ses.go:80–90`: stamped sender selection, exact-address checks, instance holds and app-derived tenant. |
| `internal/mailsubmit` | **APPROVE** | `proto.go:54–61`: additive refusal code. |
| `internal/mailwire` | **APPROVE** | `instance.go:50–158`, `mailwire.go:83–120`: additive fields and validation retain domain verification and exclusive-app enforcement. |
| `internal/svcrole` | **APPROVE** | `svcrole.go:90–107`; console registrations at `routedecls.go:1436–1440` admit `mail` to exactly five doors. |

The record-write classifications at `internal/provision/instance_senders_1_census_test.go:23–24` remain appropriate: SwitchOff is a reference writer; the address-key writer is nonrecord.

Validation was static: targeted tests could not start because the read-only sandbox denied Go’s work-directory creation. The round-3 diff passes `git diff --check`; the whole-branch check reports whitespace in earlier findings documents. No files changed, reviewers spawned, or full suites run.

**READY**