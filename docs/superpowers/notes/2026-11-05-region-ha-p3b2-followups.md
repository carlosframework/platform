# P3b-2 follow-ups

Whole-branch review round 1: READY AFTER FIXES, no P1. These P3 follow-ups
do not start another review round. The apply freeze and pointer-version
wording are fixed in the operator note and witness design.

- (a) `scripts/region-group-roll.py:1090`: when a permit is present,
  unconsumed, bound to the same transaction and action, and past `expires`,
  journal a revoke and install a fresh permit. Preserve the refusal for a
  consumed permit or a different transaction or action.
- (b) `internal/host/group_maintenance_protocol_test.go:333`, `:440`, `:457`:
  `TestGroupStandbyExitPendingWait`, `TestGroupStandbyReturnAttemptBudget`
  and `TestGroupStandbyReturnAmbiguousCompletion` still encode operator
  CONTINUE. Invert them to assert zero completions and the divergence
  outcome required by Paul's 2026-11-05 ruling.
- (c) `docs/superpowers/plans/2026-11-04-region-ha-p3b-group.md:152`, `:200`:
  the Standby return table and Task 7 bullets still describe CONTINUE,
  superseded by the Rulings row at `:28`. Mark those passages as superseded
  in a later plan revision; the operator must never complete a return hook.
- (d) `scripts/region-group-roll.py:845` and
  `internal/edgesfile/admission.go:26`: require edges `drained` to be false
  in readiness, as `HomeEligible` already does. This is cosmetic while
  group drain remains blocked under D2.
- (e) `infra/modules/region-host/group-init.sh.tftpl:144`: root installs an
  unpinned, unsigned SSM-agent package with `dpkg -i`, as scanner/pdf hosts
  do. Consider a versioned download path and a pinned SHA256 checked before
  installation.
- (f) `infra/modules/region-host/tests/group_operator.tftest.hcl:168`:
  the B1 review reported an expected edges ARN built from a variable; keep
  the expectation independent of the implementation by using a literal
  fixture ARN. The current line already uses a literal, so retain that
  check when updating the fixture.
- (g) `infra/modules/region-host/README.md:163`: expand the incomplete
  description of `UpdateAutoScalingGroup` powers to cover changes to the
  launch template and health-check settings as well as capacity and
  lifetime limits. State that the operator command's restrictions do not
  constrain those API request parameters in IAM.
- (h) `scripts/region-group-roll.py:1054`: after a cut session, the first
  root-status read can encounter a still-running apply and produce ALERT.
  Add a bounded observation path that retains Standby and the same journal
  until completion is known, without replaying the consumed action.
- (i) `scripts/region-group-roll.py:1266`: rollback can record
  `already_restored` while a cut session's apply still runs, leaving a
  journal edit as the only recovery. Define a controller-approved recovery
  procedure on the dated card, including proof that apply has stopped and
  preservation of the original journal, before attempting such recovery.
- (j) `scripts/region_group_roll_test.py:186`: the fake retains a dead
  `complete` handler as a tripwire. Make that purpose explicit and preserve
  the assertions that any operator lifecycle completion fails the tests.
- (k) `docs/superpowers/notes/2026-11-05-region-ha-p3b2-standby-witness.md:124`,
  `:285`, `:140`, `:54`: only the approved dev card can settle refusal of
  StartSession without a document, data-channel access from the real operator
  identity, `BoolIfExists` behavior, a pre-Exit observation at most five seconds
  old with real session latency, 7(b) served by a `g-` member with the fixed
  holder legitimately out, and SNS email confirmation. Record the live
  evidence and keep missing results unresolved.
