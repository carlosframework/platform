# Instance sizes and egress allows, plan 3: copy deck (approved by delegation, Luna pass 2026-10-26)

Every user-facing string plan 3 (`2026-10-21-instance-policy-3-sizes`)
added or changed and that still exists, for the one copy review that covers
plans 1 to 3 before the branch merges (rulings C10/C11: plan 3's Task 14
folds into PM-1). After the review, the approved text goes into the code
verbatim and `approved_instance_policy_copy_test.go` pins it, beside plan
1's and plan 2's decks (`copy-instance-policy-plan1.md`,
`copy-instance-policy-plan2.md`).

Collected from the plan's Task 14 table, the Task 5, 6, 9, 10 and 12a
reports, and from the current code (`git diff e5ab0e8a..HEAD`, non-test
files, plan 3's own first-parent commits; plan 3 starts at e5ab0e8a). Ruling
12 (spec rev 10: no live memory change) removed Task 5's door string 6 and
its in-flight variant (`memory never shrinks while the slice is
populated...`) and Task 6's log strings 2, 3 and 7, and added string 7
(task-12a-report.md). They are not listed. Columns:

- **id**: this deck's id, for the review and the approved-copy test.
- **where**: the Go constant or call site, `file:line` at the PM-1 base
  commit 879a9c4a.
- **text**: the current text, exactly. `%s` and `%d` are filled at run time.
- **seen**: where a person reads it.
- **base**: how many non-test Go files held this exact text at plan 3's base
  commit `e5ab0e8a` (a shared string needs its own review, and a rewrite
  must not hit its other uses). `0` means new in plan 3.

Who sees what: `carlos status --layout` is an operator view (ops account
owners and `CARLOS_SYSTEM_OPERATORS`). The size door and the lines printed
after a size change are seen by system operators, the only people who may
set a size. A door message reaches a person as the CLI prints the console's
JSON `error` after `apps set: ` or `instances set: `; it is also what an API
caller reads in the response body.

## 1. The size door (Task 9, `internal/console/policysize.go`)

A size above `standard` is checked against every box the app can run on.

| id | where | text | seen | base | approval |
|---|---|---|---|---|---|
| IP3-01 | internal/console/policysize.go:39 `sizeQuarterMsg` | %s is more than a quarter of the memory on %s (%d MiB). Choose a smaller size. | 409 on `apps set --size` / `instances set --size`; the size, the smallest box, its memory total | 0 | approved by delegation (Luna pass, 2026-10-26): %s is more than a quarter of the memory on %s (%d MiB). choose a smaller size |
| IP3-02 | internal/console/policysize.go:40 `sizeNoTotalMsg` | %s does not publish its memory total, so only small and standard can be set. Upgrade the box, then try again. | 409; the box. A platform box on a release from before plan 3, or a box with no total from its edges file, headroom or its own fresh status report (Task 9 fix round: a fleet box takes its total from its status report, so it is refused only when all three are missing) | 0 | approved by delegation (Luna pass, 2026-10-26): %s does not publish its memory total, so only small and standard can be set. upgrade the box, then try again |
| IP3-03 | internal/console/policysize.go:41 `sizeUnreadMsg` | Could not read every box's memory total, so only small and standard can be set. Try again in a minute. | 503 (C7b): the box listing or a fleet roster could not be read | 0 | approved by delegation (Luna pass, 2026-10-26): could not read every box's memory total, so only small and standard can be set. try again in a minute |

## 2. `carlos status --layout` (Task 10, `status_instances.go`; Task 7, `internal/host/sizestatus.go`)

| id | where | text | seen | base | approval |
|---|---|---|---|---|---|
| IP3-04 | status_instances.go:159 `statusLayoutHeading` | `BOX  HOST  LAYOUT  SIZE  EGRESS  REASON` | the heading. Replaces plan 2's `BOX  HOST  LAYOUT  EGRESS  REASON` (IP2-01), itself a change to the isolated-exec layout's approved `BOX  HOST  LAYOUT  REASON` | 0 (plan 2's heading: 1) | approved by delegation (Luna pass, 2026-10-26), unchanged |
| IP3-05 | internal/host/sizestatus.go:95 | swap | SIZE cell: a swap holds the instance's parent slice at the overlap size | 8 (common literal) | approved by delegation (Luna pass, 2026-10-26), unchanged |
| IP3-06 | internal/host/sizestatus.go:97 | ? | SIZE cell: the size in force could not be read | 23 (common literal) | approved by delegation (Luna pass, 2026-10-26), unchanged |
| IP3-07 | internal/host/sizestatus.go:101 | `<in force>><wanted>`, e.g. `standard>large` | SIZE cell: the instance runs at one size and its policy wants another; the wanted one takes effect later (IP3-09) | 0 | approved by delegation (Luna pass, 2026-10-26), unchanged |
| IP3-08 | internal/host/sizestatus.go:114, :118; status_instances.go:256 | - | SIZE cell: a row that is not nested, or not awake, or a box that reports no sizes | 102 (common literal) | approved by delegation (Luna pass, 2026-10-26), unchanged |
| IP3-09 | status_instances.go:160 `statusLayoutSizePending` | A size after > takes effect when the instance next starts cold. Restart the instance to apply it now. | printed once after the table when any SIZE cell holds `>`, before the box warnings | 0 | approved by delegation (Luna pass, 2026-10-26): A size after > is the wanted size. A larger size takes effect at the instance's next start or deploy; a smaller size waits for a cold start. Restart the instance to apply the new memory size now. |
| IP3-12 | status_instances.go:276 (was `dashIfEmpty`, routes_cli.go:128) | — | REASON cell when the row has no reason | 8 calls of `dashIfEmpty` in 3 files (shared; the change is local to this table) | approved by delegation (Luna pass, 2026-10-26): - |

### Reviewer items for this section

- **`-` beside `—`.** An empty SIZE or EGRESS cell is `-` (hyphen), but an
  empty REASON cell is `—` (an em dash glyph, from `dashIfEmpty`,
  routes_cli.go:128, shared with `carlos routes` and `carlos restart`:
  8 calls in 3 files at base). A row with nothing to say reads `nested  -  -  —`. Choose
  one glyph for this table; a change can be local to `status --layout`
  (status_instances.go:276) without touching the shared helper.
- **The `>` footnote.** It prints after the table and before the `WARNING:`
  paragraphs about mixed boxes and box modes, separated by a blank line. The
  cell order is in force first, wanted second (`standard>large`); the
  footnote says "a size after >", that is the wanted one. Choose whether the
  footnote stays there, and whether it explains the order.
- **The footnote's facts after ruling 12.** Memory never changes live. A
  growth lands at the next start (a wake or a cold start) or at the next
  deploy (a swap starts its successor at the larger of the new size and the
  running one). A shrink waits for a cold start: a deploy keeps the larger
  memory. CPU and IO weights change at once, so the cell shows only the
  memory size. "Restart the instance to apply it now" is true for both.

## 3. Lines after a size change (Tasks 10 and 12a, `apps_policy.go`)

After a successful `apps set --size` (set or `default`) or `instances set
--size` (set or `default`), the CLI prints IP1-38/IP1-39 or IP1-42/IP1-43,
then one IP3-10 line per box the console checked, then IP3-11.

| id | where | text | seen | base | approval |
|---|---|---|---|---|---|
| IP3-10 | apps_policy.go:110 `sizeCommittedLine` | %s: %d MiB committed to awake instances, of %d MiB. %d MiB free. | stdout, one per box; box, committed, total, free | 0 | approved by delegation (Luna pass, 2026-10-26): %s: %d MiB committed to awake instances, of %d MiB. %d MiB free |
| IP3-11 | apps_policy.go:115 `sizeTakesEffectLine` | The new memory size applies when an instance next starts or is deployed. CPU and IO apply now. | stdout, after the committed lines (ruling 12, string 7) | 0 | approved by delegation (Luna pass, 2026-10-26): the new memory size applies at the next start. a larger size also applies at the next deploy; a smaller size waits for a cold start. CPU and IO apply now |

Example:

    shop instances run at large unless an instance has its own size
    kass-1: 2304 MiB committed to awake instances, of 3884 MiB. 1200 MiB free.
    The new memory size applies when an instance next starts or is deployed. CPU and IO apply now.

## 4. Left out, and why

- Root's `/size` refusals and errors (`size %q is not a platform size`,
  `memory_max %q is not a platform size's memory`, `gen %q is not a
  generation`, `host %q is not a host`, `<unit> is not active (...)`,
  `show <name>: MemoryMax %q is not a number`, `control drop-in: ...`,
  `memory_max is not a size parameter: memory changes only at a start`):
  internal error fragments between root and the agent, logged only.
- `activator: no live size change for this host` and the activator's and
  instance-control's size log lines (`... cpu and io applied live`,
  `... retried next sweep`, `... no swap until a write settles it`,
  `size %q is not one this box knows; using the build's tier`): log lines.
- `console: size check ...` log lines: diagnostics.
- The JSON keys `size`, `committed`, `committed_mib`, `total_mib`,
  `free_mib`, `box_mem_total_mib`, `size_committed_mib`.
- Task 2's notes on `memory_max %d is not a platform tier` and `memory_max
  %q is not one tier or two` (instancectl): internal fragments.

## 5. Approved strings this plan changed

- The `status --layout` heading (IP3-04). No JSON record holds it;
  `status_instances_test.go` pins it.
- None of `zdd.*` beyond plan 2's `zdd.list.header`: plan 3 leaves `SIZE`
  out of `instances list`.

## 6. Approval (PM-1, 2026-10-26)

Approved by delegation (Luna pass, gpt-5.6-luna, 2026-10-26), applied
verbatim: brief `docs/superpowers/specs/LUNA-COPY-BRIEF-INSTANCE-POLICY.md`,
result `docs/superpowers/specs/LUNA-COPY-RESULT-INSTANCE-POLICY.md`. Each
row's last column holds its approved text. Luna flagged nothing for a
human. The reviewer items: the empty REASON cell in `status --layout` is
now `-` like SIZE and EGRESS (IP3-12; local to that table, `dashIfEmpty`
is unchanged); the `>` footnote stays under the table and now says which
size is wanted and that a deploy also applies a larger size (IP3-09).
