### Strengths

- All five review-focus cases are handled: unresolved group references prevent publication; fleet boxes are excluded even with invalid identities; whitespace is trimmed without lowercasing; missing names preserve the old display; collisions retain separate, labelled rows.
- Naming happens after the identity override. Storage keys, operational identities and host sorting remain label-based.
- Both pages render names safely as text. The host.env allowlist and move-environment additions are justified integration changes.
- Read-only checks passed for all eight themed lists, the three independent hash goldens, and an in-memory JavaScript rendering check covering unnamed rows, collisions and literal markup.

### Issues

#### Critical (Must Fix)

None found.

#### Important (Should Fix)

**1. The census records do not cover this diff.**

File: [agent.go:4205](/home/paulca/.cache/tmp/claude-1001/regional-labels/internal/host/agent.go:4205), with corresponding changes in `statusLoop`, `BuildFleet` and the embedded assets.

The branch changes six census-recorded units without updating their recorded digests: `statusLoop`, `statusTick`, `BuildFleet`, the status HTML and CSS, and the console fleet template. Read-only digest calculations confirm that none of their new digests appears in the census inventories. Package envelopes also change.

`TestPlan14RootReadCensus` explicitly rejects these mismatches, so this tip cannot satisfy the merge gate. Complete the census proposal and independent approval on #280, including the changed envelopes, then obtain green CI on the resulting tip.

**2. The word-list approval step remains unresolved.**

File: [design.md:219](/home/paulca/.cache/tmp/claude-1001/regional-labels/docs/superpowers/specs/2026-10-25-regional-box-names-design.md:219).

The executor retained all four taste flags without taking them to Paul, although [plan.md:67](/home/paulca/.cache/tmp/claude-1001/regional-labels/docs/superpowers/plans/2026-10-25-regional-box-names.md:67) explicitly requires that decision before Task 2.

The distinction between taste and rule breaches does not justify this departure: taste decisions are precisely what that step reserves for Paul. Post-release replacements also change existing display names despite unchanged labels and region codes. Resolve and record those decisions before landing the lists.

#### Minor (Nice to Have)

None requiring a code change.

### Recommendations

- Correct Task 2’s rationale: `[40]string` permits fewer than 40 initializers and fills the remainder with empty strings. The existing hygiene test catches those empty entries, so the implementation remains adequately guarded.
- The remaining executor rulings are reasonable: test placement, escaping coverage, environment documentation and label `nowrap` introduce no identified defect.
- I did not run Go tests or builds because they write files. The census finding follows from source and digest inspection, not a reported test run. I inspected the named mint-refusal test and found no connection between its build helper failure and this diff.

### Declined to judge

- Deployment-repository configuration, agent restarts and live rollout: explicitly separate follow-up work, absent from this diff.
- Regional operational identities and names in logs, alerts, roles or CLI output: explicit non-goals; preserving their existing labels was checked.
- Final aesthetic acceptance of the four regional-word flags: reserved to Paul; the missing decision is reported above.

### Assessment

**Ready to merge?** With fixes.

**Reasoning:** The display-name implementation preserves identity, compatibility and safe rendering. The reviewed tip still needs its census updates and approval, plus resolution of the explicitly deferred word-list decisions.

No files were modified.