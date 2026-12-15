# Census check: hub-restart-1981, round 2 fixes

Repo carlos/platform, branch `hub-restart-1981`, tip named in the
reviewer's prompt. Round 2 (`ASTRA-FINDINGS-R2.md`, this directory) was
READY AFTER FIXES. Per AGENTS.md "Stopping rules" rule 1, the diff the P2
fixes produced still gets two checks inside the same budget: the census,
and review of newly changed root or termination behaviour. This is that
check. It is not a new general round.

The fix diff is `90f9e2d72e658d15a1044a491733259a75ff37c0..HEAD` (ignore
the review files). Paul chose:

1. P2-1 accepted and documented: the comment at the clear in
   `internal/host/systemapply.go` (installUnits).
2. P2-2 refuse up front: `registry.ReservedUnitName` (prefix
   `carlos-instance`) and `ErrReservedUnit`. `Registry.SetUnit` and the CLI
   doors `runAdd` and `runRoute` (cli.go) refuse such a unit. Existing rows:
   `refuseReservedUnit` (internal/host/agent.go) runs first in
   `systemctlStartUnit`, `systemctlTryRestartUnit` and `systemctlVerb`
   (internal/host/unitsettle.go, every verb but reset-failed), which are
   the production systemctl calls behind every named-unit start and
   restart (`systemdUnits.TryRestart` and `.Restart`, and the legacy
   start). Tests: `TestSetUnitRefusesAnInstanceTemplateName`,
   `TestNamedUnitVerbsRefuseInstanceTemplates`.
3. P2-3: proven live on dev instead (not in this diff).
4. P3-4: template comments only.

Also in the diff: a record-write census layer
(`internal/provision/hub_restart_1981_census_test.go`) re-pinning
`claimLaunchFor` (the round 1 change, which CI caught) and `runRoute`.

## What to check

1. The census card `docs/superpowers/notes/census-proposal-hub-restart-1981.md`:
   a verdict for each new or changed unit (agent.go
   systemctlStartUnit and systemctlTryRestartUnit, unitsettle.go
   systemctlVerb, registry.go Registry.SetUnit, cli.go runAdd and runRoute,
   systemapply.go installUnits) and each re-pinned envelope, per AGENTS.md
   "The census".
2. The record-write census re-pins: is each a change with no new record
   write?
3. Root behaviour: does any production path still start or restart a
   route's unit through systemctl without one of these three helpers?
   Does the refusal break a legitimate unit (carlos-app@, a claim-bound
   unit, carlos-edge, a tenant's own named unit)? Is reset-failed the right
   exception?

Severity, output and the verdict line as in `ASTRA-BRIEF-R2.md`: findings
P1/P2/P3 with evidence, census verdicts, then APPROVE or NOT APPROVED for
the census and READY / READY AFTER FIXES / NOT READY for the root check.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites; targeted `go test -run` is fine.
