# Review brief: DPA and customer-set retention spec, round 3 of 3

Repo carlos/platform, branch `dpa-and-retention`, commit TIP (named in the prompt).
Under review: `docs/superpowers/specs/2026-11-25-dpa-and-retention-design.md`.
Authorities: the code on this commit (its base is main edaed836). Relevant
merged work: the visitor-statistics prune (`internal/console/analyticsprune.go`,
`internal/analytics/prune.go`), box log retention (`internal/host/logretention.go`,
`internal/host/logship.go`), console delivery (`internal/console/delivery.go`,
`consolemail.go`), the owner-notice pattern (`notifyPlanOwners` in
`internal/console/plangracepass.go`), account deletion (`internal/console/ownership.go`),
route declarations (`internal/console/routedecls.go`), the operator gate
(`operatorOnly`), step-up auth (`internal/console/stepup.go`), and AGENTS.md.
Do not review against unmerged branches; if this work needs one, say so as a P1 and stop.

You are an independent reviewer. Read the document, then the code it
names, and check every claim against that code.

## Fixed: do not re-argue

- Paul's rulings, 2026-11-25 (spec §1): the DPA is accepted in the console
  with no operator approval step; every promise in the privacy policy and
  DPA is built; customers set retention per account and per app, default
  indefinite. Report only mechanisms that fail to honour them.
- Logs may only be shortened, not lengthened past the box's retention
  (§5.3). You may argue the mechanism, not the scope.
- The DPA legal text (§7) is boilerplate pending a lawyer; review whether
  §7 matches what the platform actually does (subprocessors, regions,
  deletion, breach), not its legal drafting.

## What to check

1. §2: is every "built" claim true on this commit? Is any privacy-policy
   promise (the policy text is quoted in §2 and §8) missing from the table?
2. §3: gate order and roles against the existing owner-only settings POSTs
   and `requireFreshAuth`; whether the acceptance record proves what was
   accepted (§3.4 digest fetch: SSRF, redirects, size, timeouts — the URL
   comes from an operator, but the console fetches it).
3. §4: the notice pass against `notifyPlanOwners`: retry, duplicates on
   restart, accounts created after publish, owner changes, deleted accounts,
   and whether "bounded per tick" can starve.
4. §5.4: whether `analytics.Prune`'s walk can take a per-app resolver as
   described (does it walk per app? where do account and app names come
   from in the key layout?), and whether an app with no setting really costs
   no listing. The daily admission and cursor semantics must still hold.
5. §5.5: the box read of `apps/<sqid>/<app>/retention.json`. Is there an
   existing per-app record the agent already reads on the serial bump that
   this can ride, or does it add per-box polling of new keys (S3 request
   cost is a standing concern: no new per-box polling)? Old-box/new-console
   and new-box/old-console behaviour; the census implication.
6. §6: deleting a user — every table that references a person's address
   (grep the store for address/user columns), what breaks for sole owners,
   in-flight sessions and CLI tokens, Keymail links, and whether "one
   transaction" is achievable given the store's layout.
7. Anything in the spec that contradicts AGENTS.md (gate order, wire-shape
   additivity, "every carlos command is designed for a user with no infra
   access", provider-neutral core).

## Round 3

Earlier rounds: round 1 `CODEX-FINDINGS-dpa-and-retention.md` (4 P1, 10 P2);
round 2 `CODEX-FINDINGS-dpa-and-retention-R2.md` (3 P1, 5 P2). Rev 3 marks
responses (R2-n).

Stopping rule 2 triggered in round 2 for two fault families, and Paul ruled
(2026-11-25, recorded in the spec's review history). Treat these as fixed
scope; report only mechanisms that fail to honour them:
- deletion revocation: one `identityGate` plus a guard test (§6.2);
- notice before change: the console sets the terms/privacy date from actual
  deliveries; the website itself is held back by a written rule, not code (§4.3);
- app deletion: the trash sweep calls the Trash page's own purge (§6.5);
- console backups: the policy says 15 days (§6.4).
New in rev 3 at Paul's request: the record as a PDF on headed paper (§3.6, §3.8).

First give one line per P1 and P2 from round 2: resolved, partly, or not.
Carry every unresolved finding forward, then add new findings. A NOT READY
must also say whether the P1s share one cause, and whether refusing the case
up front or cutting the feature would remove them.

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

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites.
