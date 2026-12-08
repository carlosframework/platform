# Review brief: platform inference gateway spec, revision 7, round 2 of 3

Repo carlos/platform, branch `design-platform-inference-2`, commit 9224f8ccae3d0d2a48a3e72eab95bc5ccd02e9b4.
Under review: `docs/superpowers/specs/2026-09-21-platform-inference-design.md`
(revision 7.1). The diff from round 1's text is `5cc913cb7..9224f8cca`.
Authorities: the code on this branch, which is origin/main f50cb04c3 plus
this spec. Merged specs it leans on: `2026-09-07-relay-stun-turn-design.md`,
`2026-11-02-pdf-service-design.md`, `2026-10-20-plans-caps-packs-design.md`,
`2026-11-19-platform-accounts-design.md`, `2026-11-25-dpa-and-retention-design.md`
(all under docs/superpowers/specs/), and AGENTS.md. Do not review against
unmerged branches; if this work needs one, say so as a P1 and stop.

You are an independent reviewer. Read the document, then the code it
names, and check every claim against that code.

## Fixed: do not re-argue

- Paul's five rulings, recorded in spec §15: apps on the platform are the
  first caller; the operator's own vendor account is resold, not BYOK; one
  deployment-scoped gateway counts the tokens; a prepaid balance with a
  hard stop; an OpenAI-compatible subset with model aliases. Report only
  mechanisms that fail to honour them.
- The five needs G1-G5 (spec §14, from carlos/platform discussion 1279):
  per-task tokens minted by the app, at most 15 minutes, renewable, revoked
  within 60 s with an acknowledgement; a spend cap per token with usage by
  person and task; an exact stable hostname and protocol an egress proxy
  can pin; accepted fields covering the Pi harness's requests; a cut stream
  releases its hold correctly. Check the design meets them; do not argue
  whether they are wanted.
- The gateway must stay general-purpose platform functionality, not a
  special case for one consumer.
- Section 16 lists open questions for Paul with recommendations. Do not
  answer them for him; flag only a recommendation that is unsafe or that
  contradicts the code.

## What to check

Revision 7.1 rewrote the authority model (one signed object projected
from console tables, signed one-hour expiry, no change index), the
revocation gate, cut-stream settlement (read upstream to the end), the
unit's storage and replicator, and the credit fold. Prose written to
close a finding is itself unreviewed: hunt first for defects revision
7.1 INTRODUCED, then carry round 1 forward.

1. **Authority (§5.3, §6, §7).** Is "nothing the console signs is read
   from the bucket first" actually achievable given the console's own
   reconcile and appconfig bundle handling? Do the three-tier disable
   bounds hold, including after an inference.db restore? Does the
   15-minute re-sign plus one-hour expiry interact safely with console
   restarts and two consoles (writer lease)?
2. **The grant gate (§4.2, §8.3).** Is the admission/revoke/renew
   ordering now race-free as written? Does "a request lives while its
   grant has an unexpired token" bound a leaked token as G1 needs? Does
   retiring the oldest token without cutting its streams reopen R1-3?
3. **Read-to-the-end settlement (§8.5).** Can a client still change what
   it pays? What happens to draining reads at grant revoke, lease lapse,
   gateway_box mismatch and SIGTERM? Do account and grant counters and
   the held/spent figures stay consistent while draining? Is the
   settlement queue consistent with the sweeper and the startup rule?
4. **Credit fold (§8.8).** Forward-only totals with reconcile: any path
   to an unintended credit or debit, or a silent stall?
5. **Unit and storage (§5.1, §7.1).** Is the dedicated replicator
   feasible (bucket credentials, replica path, restore), and does
   leaving IMDS reachable undo the isolation claim?
6. **Currency (§8.1).** Is FixBillingCurrency consistent with
   SetBillingCustomer and checkout as cited?
7. **Request budget (§10)** and the departure from the change-index rule.

## Round 2

Earlier rounds: `docs/superpowers/specs/CODEX-FINDINGS-INFERENCE-R7-1.md`
(this design was also reviewed seven times by Fable as revision 6; see
spec §19). The round number counts every earlier review of this design
under any file name or reviewer.

First give one line per P1 and P2 from round 1
(`CODEX-FINDINGS-INFERENCE-R7-1.md`): resolved, partly, or not. Carry
every unresolved or partly resolved finding forward at its current
severity, then add new findings. The verdict covers everything
outstanding, earlier rounds included.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work.
  Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review. (The
  census, and review of any newly changed security, root, termination
  or production-storage behaviour, still check the fix; see AGENTS.md,
  "Stopping rules".)
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for
  another round.

A P1 states its failure scenario and the evidence (file:line). Do not
raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives the section or task, the problem,
the evidence (file:line, verified), the failure scenario, a concrete
fix and the invariant or trust boundary it breaks (that is its fault
family). End with exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another
  round.
- **NOT READY**: one or more P1s, listed.

In round 3, a NOT READY also says whether the P1s share one cause, and
whether refusing the case up front or cutting the feature would remove
them.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites.
