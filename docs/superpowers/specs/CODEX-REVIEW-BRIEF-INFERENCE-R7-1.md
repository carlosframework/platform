# Review brief: platform inference gateway spec, revision 7, round 1 of 3

Repo carlos/platform, branch `design-platform-inference-2`, commit 5cc913cb7d1adae84100034f5ff680ebe0ffa3a2.
Under review: `docs/superpowers/specs/2026-09-21-platform-inference-design.md`
(revision 7). The diff from revision 6 is `4496848db..5cc913cb7d1adae84100034f5ff680ebe0ffa3a2`.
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

Revision 6 had seven Fable rounds; its lesson is that prose written to
close a finding is itself unreviewed. Revision 7 rewrote large parts, so
hunt first for defects revision 7 INTRODUCED:

1. **Task tokens (§4.2, §4.3, §8.3).** Can a task token do anything its
   parent cannot, or outlive its parent, its grant, or 15 minutes? Is the
   revoke acknowledgement truthful in every failure path (commit failure,
   settle failure, concurrent mint/renew during revoke, a request admitted
   between steps 2 and 3)? Does the two-live-tokens rule and app-key-only
   renewal bound a leaked token as claimed? Does the grant cap compose with
   the account balance and in-flight caps without a double count or a gap?
   Is the argument that task tokens fall outside AGENTS.md's "a credential
   never mints a credential" rule sound against the rule's text and the
   mintDoors/closedDoors tests?
2. **Signed control objects (§7).** Does the release-key signing pattern
   (internal/doorkey, internal/apppolicy/signed.go) actually fit: does the
   console hold the key where it would sign, does the gateway box have the
   public key, are the domain lines separate from every other signature,
   does rollback refusal survive restart and restore (§8.9), and does the
   72-hour lifetime plus re-sign interact correctly with the change-gated
   publish (relayAuthorityUnchanged)? Is anything the gateway acts on still
   unsigned and money-bearing?
3. **The credit record (§8.8).** Fold-by-difference with negative entries,
   currency mismatch, a restore of inference.db to an older folded pair,
   and a console DB restore that lowers the total: does the balance stay
   correct or at least bounded and visible?
4. **Change index and lease (§5.3, §10).** Does ChangeScope's shape admit
   a control/inference scope as described, does the heartbeat really sit
   outside it, is "unchanged index renews the lease" safe (could a stale
   index keep a revoked key alive past the stated bound?), and is the
   request budget table right?
5. **Cut streams and settlement (§8.4-§8.6).** Every exit path frees slots
   and settles exactly once; the observed estimate is capped at the hold;
   the crash path is consistent with the sweeper; the change from "settle
   at hold when usage is absent" to the observed estimate does not open a
   way for a client to under-pay on purpose (for example by disconnecting
   just before the usage chunk).
6. **G4 (§2.2).** Against the Pi provider description in §2.2, is anything
   Pi sends by default for a generic OpenAI-compatible host refused? Are
   message-level rules consistent with forwarding reasoning fields?
7. **Currency (§8.1, §9).** Is fixing the currency by first credit
   consistent with billingstore's currency rules (currencyFixedRefusal),
   and are the per-currency meters consistent with internal/usage and
   internal/economics?
8. **The unit (§5.1) and plumbing (§18.2 plan 3).** Does the mailer
   precedent really give what is claimed (user, key directory, IMDS deny,
   UnsetEnvironment), and can litestream still replicate a database owned
   by a different user?
9. **Citations.** Spot-check the file:line citations in §2, §3, §5, §7.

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
