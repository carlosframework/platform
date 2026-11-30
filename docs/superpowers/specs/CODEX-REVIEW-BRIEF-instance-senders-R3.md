# Review brief: instance senders on mail submission (spec), round 3 of 3

Repo carlos/platform, branch `instance-senders-submission`, commit named in the reviewer's prompt.
Under review: `docs/superpowers/specs/2026-11-30-instance-senders-on-submission-design.md`.
Authorities: `docs/superpowers/specs/2026-11-12-platform-mail-submission-design.md`,
`docs/superpowers/specs/2026-09-15-tenant-email-senders-design.md` (both merged on main),
and the code on `origin/main` `43dce353f`. Do not review against unmerged branches; if this
work needs one, say so as a P1 and stop.

You are an independent reviewer. Read the document, then the code it
names, and check every claim against that code.

## Fixed: do not re-argue

- Paul's rulings on the submission design (its §11): the layout
  precondition is cut with the residual stated, and the cap counter is per
  box. Report only mechanisms in this spec that fail to honour them.
- The choice to build on submission rather than Plan 5 (approach B) is the
  author's proposal, put to Paul on discussion #148. Challenge it only if B
  cannot work as written.

## What to check

1. **Isolation.** Can an instance of a per-instance app send as anything
   other than its own sender: another instance's domain or address, the
   app sender's domains, or with no sender at all? Check §6's admit order
   against `internal/mailer/policy.go` and the stamp (submission §6).
2. **Ownership races.** Decisions 5 and 6: can two senders (or the app
   sender and an instance sender) both end up holding one domain or one
   address, through the claim (`internal/mail/domainclaim.go`, including
   `takeLapsedClaim` and same-account re-claims), the domain record's
   `Apps`/`Senders`, or the address index? Is the claim gate
   (`claim_gate.go`) enough for the writes named?
3. **Existing readers of the shapes changed.** `PerInstance`, `CanSend`,
   `DomainRecord.Apps`, the claim, `SenderView`: does anything that parses
   or branches on them (event fallback, plan pause, resume, policy
   refresh, teardown, status, `ListDomains` users) misbehave once instance
   senders exist? Wire additivity of every added field.
4. **Counting and pausing.** Decision 10: does `enforceMailLimits`,
   `resumeStaleCapPause`, the plan pause and `SenderOfCaller` actually work
   for an instance sender id as claimed, with the mailer's tag?
5. **Teardown.** Decision 13: instance delete, sender delete, app teardown
   and purge. Can SES identities, claims, tenants or index keys be stranded,
   or can a delete remove something another sender still uses?
6. **The `mail` role.** Decision 11: is it correctly placed in
   `internal/svcrole` (inside Admin's union), does it reach only §5's
   doors, and does anything in it let a credential mint a credential,
   raise a cap or read recipients (AGENTS.md "A credential never mints a
   credential")?
7. **SES.** Decision 9: tenants per sender, association with shared
   identities for address grants, the mailer's IAM (`infra/modules/region-host/mailer.tf`).
   Anything that would fail at send time.
8. **Order of work.** §9: does slice 1 stand alone (nothing it needs is in
   slice 2 or 3), and does each slice leave nothing dormant?

## Round 3

Earlier rounds: `docs/superpowers/specs/CODEX-FINDINGS-instance-senders-R1.md`
(round 1) and `CODEX-FINDINGS-instance-senders-R2.md` (round 2), both
Astra. **Stopping rule 2 has triggered** for three families (see the
spec's review history). Revision 3 does not write third fixes: it cuts
per-instance SES tenants (decision 9), refuses address grants on shared
domains up front (decision 6), and states two invariants enforced in one
place with guard tests (decisions 15 and 16). **This round is limited to
revision 3's diff against revision 2 (`6bb283e9a..HEAD`) and to whether
those choices remove the findings.** Do not reopen resolved findings.

First give one line per P1 and P2 from round 2: resolved, partly, or not.
Carry every unresolved or partly resolved finding forward at its current
severity, then add new findings only in the revision 3 diff. The verdict
covers everything outstanding. Appendix B maps each round-2 finding to
its answer.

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
