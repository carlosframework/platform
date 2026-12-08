# Inference gateway: follow-ups after plans 1 to 4

Branch `inference-gateway-build`, whole-branch review closed READY at
Astra round 3 (ff9ca0ce9, 2026-12-02). None of these blocks the dev
end-to-end; each is either a design item, a known edge with a ruling, or
polish. Review files: `.superpowers/sdd/2026-11-30-inference-plan-4-console/`
(`final-astra.md`, `final-fable.md`, `final-rereview.md`,
`final-rereview-r3.md`).

## Design items

1. **Failed publications burn revisions** (Fable final P2-2). Every
   attempt takes `revision + 1`, so a long Put outage (or a bucket object
   that keeps failing verification) pushes the console's revision far
   past the bucket's. A backup taken then and restored later is not seen
   as behind until the bucket catches up, which weakens the behind gate.
   `recover` is mandatory after a restore regardless, so this is lost
   defence in depth, not a direct hole. A first fix (reuse the unlanded
   revision) was cut under stopping rule 2: it lost recover's revision
   floor after an interruption (Astra round 2 P1). The design needs a
   persisted reservation that retries reuse, plus a persisted recovery
   floor that survives restarts until publication succeeds, with a
   simulation covering both.
2. **Bounded conditional bucket read** (plan 3 Task 4 I1, plan 2 P3). The
   gateway reads the authority object without a size bound before
   allocating; only a compromised platform box can write an oversized
   object, and MemoryMax bounds the damage. Needs an `internal/release`
   change.
3. **Exit before the first byte charges the full hold** (plan 1 F25, spec
   §8.5 text, kept as written). Resolved 2026-12-08: Paul ruled that an
   exit before the first byte releases the hold (`exit_release`, charge
   0); spec revision 8.4.
4. **Recover cannot pass the gateway's revision when the bucket object is
   absent or unverifiable** (Fable P3-2). It publishes at database + 1,
   which a gateway that saw a higher revision refuses until the counter
   catches up. Suggested: warn in the plan when `object_found` is false
   and add an operator `-revision-floor`; never trust the unsigned
   heartbeat for it.
5. **Ruling M1 can make recover refuse forever** (Fable P3-3): a first
   credit saved before behind is detected, in a currency other than the
   lost timeline's, conflicts on every run, and no verb removes an
   `inference_accounts` row. Document the manual repair, or let recover
   drop a currency whose only credits came after `behind_seen_at`.
6. **Credit POST has no idempotency** (Fable P3-4): a timeout after the
   commit and a re-run is a second credit. A client-drawn id in the body,
   answered from the stored entry on a duplicate.

## Behaviour polish

- Repeated `enable` on a row in `publish` re-mints (Fable P3-1): retry
  `publishInference` only.
- File-delivery (`tcp-exec-file`) routes read "pending" forever (Fable
  P3-5): add a "file delivered; restart it yourself" state as the relay
  does.
- `recover -confirm` prints counts only (Fable P3-6): print the retire
  list, enabled rows marked.
- The tick resumes before it publishes (Fable P3-7): publish, resume,
  publish again if rows moved.
- Disable refuses before retiring when the lease store is unavailable
  (Fable P3-8): retire first on "unavailable" and answer 202.
- An enabled row left unfinished from before the publisher went off still
  says "still turning on ... within a few minutes" (fix-wave report).
- Credit currency validation order (Astra P3): unsupported currency wins
  over behind and fixed-currency refusals; reorder.
- `inference_identity_test.go` matches SQLite fault text (Astra P3): use
  the typed error code.
- `configack.go:68` says the schema constants are equal; they are 2 and 1
  (Astra P3).
- `inference_ops_test.go:260` builds the expected identity with the
  production helper (Astra P3): build it independently.
- `inference_box.go` leaves `FlushDeps.Check` nil, which defaults to
  `ops.CheckRestoredDB`; set it explicitly (plan 3 note; touches the
  census envelope ".").

## Copy (one Luna pass before release)

- The doubled CLI prefix in `cli.needs_*` (`inference_console_copy.go:302`).
- Disable can answer a generic 500 after partial progress; give it the
  enable timeout's "check status, then run it again" guidance.
- The hung-store 500 and the recover busy-lock wording.
- Not ours: the existing `carlos usage` line says `carlos login`, which is
  not a command.

## Docs

- `docs/site` never says how an operator sets `CONSOLE_INFERENCE_URL` or
  finds the box label (Fable P3-9); only `cli.md:2867` mentions it.
- Spec §10: a console start costs one bundle GET per enabled app (drift
  generations live in memory).
