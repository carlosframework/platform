# Review brief: region HA P2b console plan, round 1 of 3

Repo carlos/platform, branch `region-ha-p2b-plan`, commit 77b0d81dfe9b5ea33f3d66187c0d75dadcefa62d.
Under review: `docs/superpowers/plans/2026-11-04-region-ha-p2b-console.md`.
Authorities, all MERGED on main (base 016599d5):
`docs/superpowers/specs/2026-10-26-region-ha-without-claims-design.md`,
`docs/superpowers/plans/2026-11-01-region-ha-p2-console.md` (its P2b and
HA display outlines are this plan's requirements),
`docs/superpowers/plans/2026-11-01-region-ha-p1b3-placement.md`,
`docs/superpowers/plans/2026-11-03-region-ha-p1b3b-duties.md`,
`docs/superpowers/plans/2026-11-01-region-ha-p3-group.md`, and the merged
code (P1b-3a, P1b-3b slice T, P2a, P3a 016599d, follow-ups f18da98).
P3b is NOT merged. Do not review against unmerged branches; if this work
needs one, say so as a P1 and stop.

You are an independent reviewer. Read the document, then the code it
names, and check every claim against that code.

## Fixed: do not re-argue

- Paul's rulings N-HA1 to N-HA17 and the controller rulings under Paul's
  delegation, recorded on discussion #421 (a copy is at
  /home/paulca/.cache/region-ha-p2b/d421.md). Report only mechanisms that
  fail to honour them.
- N-HA13: the HA display was cut from P2a after two rounds of P1 in family
  C1. The display slice here (P2b-3) is an outline/entry brief; do not
  review it as executable, but do flag any claim in it that is wrong
  against main.
- The deliberate G3 cut on non-home/pool HA data creates stays.
- AGENTS.md stopping rules 1-8 (rule 4: main only; rule 5: switch-on date).

## What to check

1. Every file:line, type, function and env var cited exists on 016599d5 and
   does what the plan says. Flag anything that relies on P3b or other
   unmerged work.
2. P2b-1 executable tasks T1-T4: the shared one-minute observation, the
   eligibility rule (verified live edges, effective roles, placement,
   bucket, fingerprint, freshness), metric start independent of HostClaim,
   and create refusals before ANY side effect (env binding, domain claim,
   store write, lifetime registration) on every create door (instance incl.
   --from/import, standalone sidecar, first-domain route). Existing-host
   wakes must stay outside the gate. Incomplete evidence must refuse
   without paging or publishing zero.
3. Request budget: no new per-box polling, no per-row status loads; S3,
   CloudWatch and EC2 counts and prices correct; one observation shared by
   metric and admission.
4. Trust: AWS region and region universe come from trusted configuration,
   never from file contents; unverified identities are excluded.
5. Tests are production-wired witnesses, not fakes only; per-task review
   marks follow stopping rule 3.
6. Dev switch-on card and rollback are executable and accurate about dev's
   current state (check the plan's claims about CONSOLE_HA_REGIONS on the
   dev console against #421: it was set only during drill windows and
   unset afterwards unless #421 says otherwise).
7. Open questions Q1-Q5: is each a real decision for Paul, is the
   recommendation sound, and did the plan make any silent choice that cuts
   user-visible capability or changes a spec ruling?
8. Copy deck: complete for the strings P2b-1 adds; plain; no em dashes.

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
