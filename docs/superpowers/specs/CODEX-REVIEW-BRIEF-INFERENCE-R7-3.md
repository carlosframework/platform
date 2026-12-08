# Review brief: platform inference gateway spec, revision 7, round 3 of 3

Repo carlos/platform, branch `design-platform-inference-2`, commit 66d72b732c9779bfc909be9e2d27a549b7191e9a.
Under review: `docs/superpowers/specs/2026-09-21-platform-inference-design.md`
(revision 7.2). The diff from round 2's text is `9224f8cca..66d72b732`.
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

Revision 7.2 answers round 2. Three round-2 P1s repeated round-1 fault
families, so under stopping rule 2 revision 7.2 replaced patches with one
invariant enforced in one place, or a refusal up front. Hunt first for
defects revision 7.2 INTRODUCED, then carry rounds 1 and 2 forward.

1. **Token-bound streams (§4.2).** A stream ends when the token that
   admitted it ends. Does that close R2-3 without breaking G1's expiry
   fallback or G5?
2. **Credits by id (§8.8, §7).** Entries applied exactly once by id, the
   90-day window in the signed object, adopt importing entries: is there
   any path to a double application, a lost credit, or a silent stall?
3. **Fenced publishing and adopt (§6.3).** Is the policy writer lease the
   right fence (read internal/console/policylease.go)? Does "stop when
   behind, adopt with revocation-wins" close R2-1 for takeover and
   restore, and is adopt's merge rule well-defined (in particular
   "minted after its last publish")?
4. **Identity lifetime (§6).** Does tying inference_apps to the app row id
   and forgetAppTx close R2-7?
5. **Currency (§8.1).** With the inference currency decoupled from
   billing, is any race left?
6. **Restore gate and replica trust (§5.1, §13, §16 q10).** Is gating
   restore behind an operator confirmation a coherent refusal up front?
   Is the residual risk stated honestly?
7. **Off-cloud credentials (§5.1).** Does SupplementaryGroups=carlos
   close R2-6 without undoing the key and database isolation?
8. **Request budget (§10).**

## Round 3

Earlier rounds: `docs/superpowers/specs/CODEX-FINDINGS-INFERENCE-R7-1.md`
and `docs/superpowers/specs/CODEX-FINDINGS-INFERENCE-R7-2.md` (this design
was also reviewed seven times by Fable as revision 6; see spec §19).

First give one line per P1 and P2 from round 2
(`CODEX-FINDINGS-INFERENCE-R7-2.md`), and per round-1 finding round 2
marked partly or not resolved: resolved, partly, or not. Carry every
unresolved or partly resolved finding forward at its current severity,
then add new findings. The verdict covers everything outstanding.

This is the last round. A NOT READY must say whether the P1s share one
cause, and whether refusing the case up front or cutting the feature
would remove them.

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
