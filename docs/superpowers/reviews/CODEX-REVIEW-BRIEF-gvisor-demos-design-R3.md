# Review brief: gVisor demos design note, round 3 of 3 (builder-check, LAST)

Repo carlos/platform, branch `gvisor-demos`, the commit named in your prompt.
Under review: `docs/superpowers/specs/2026-11-08-gvisor-demos-design.md`.
Authorities: the code on this branch (cut from main 9622c65a). Background
evidence, not authority: `~/.cache/gvisor-spike/REPORT.md` and
`~/.cache/gvisor-spike/astra-integration.md` (your own read-only analysis
from 2026-11-07). Do not review against unmerged branches; if this work
needs one, say so as a P1 and stop.

You are an independent reviewer and the builder who will implement this.
Read the note, then the code it names, and check every claim against that
code. The question is: could you build this as written, and would it be
safe? Name what is missing or wrong that would stop or mislead an
implementer.

## Fixed: do not re-argue

- Paul's rulings, §2 of the note (recorded on #527, 2026-11-08). Report
  only mechanisms that fail to honour them.
- Scope is demos only (§3). Networked gVisor is out.
- §4.1 (`auto` resolves to systemd in this build, explicit `gvisor` on the
  dev demo box) is a sequencing decision to keep flagship demos untouched.
  Report only if it fails to honour a ruling's end state or the flagship
  rule.

## What to check

1. Root trust boundary: does the bundle writer (§6.3) or any other new root
   path read, open, follow or run anything a tenant, an app or a box agent
   can create, write or name? Is "the trampoline inside the sandbox reads
   the launch JSON" (§6.4) actually how today's trampoline works
   (`internal/instanceexec`), and does it run unchanged as uid carlos under
   runsc with an empty rootfs?
2. No fallback (ruling 5): is there any start, generation, wake, probe,
   build, claim-freeze or recovery path that names a native template
   directly and would bypass `unitFamily` (§7)? List them with file:line.
3. Agent/root agreement (§4): do activator identity, `unitproc`, names
   parsing, stop and sweep paths need more than the note says to hold the
   right unit family for a handle's lifetime?
4. runsc supply (§5): is the release-asset + pointer + `ensureRunsc` path
   implementable on today's release, console mirror and box system-update
   code? Is the pointer change additive for boxes and consoles on older
   versions? Is "only when effective mode is gvisor" safe for bootstrap
   ordering on a fresh demo box?
5. Limits (§6.2) and demo policy readback: do `assertDemoUnit`,
   `demoSizeShown`, `demoCgroup`, slice sizing and overlap/generation
   budgeting (`instancectl/gen.go`, `server.go`) all get the +32 MiB
   consistently, or will one of them refuse every gVisor start?
6. Stop/exit (§6.5): with MainPID = runsc, do exit records, `observe`,
   `finaliseGen`, `freezeDemoLocal` and demo cleanup keep their proofs?
7. Demo build (§9): is the fixed-uid-plus-chown approach compatible with
   `internal/demobuild` layout, mounts and output validation?
8. Census and cross-compile: anything in the note that would put cgo,
   Linux-only types in CLI-linked packages, or an unpinned file in root's
   scope?

## Round 3 (last)

Earlier rounds: round 1 (Astra, f4ba2170, NOT READY 5 P1 / 5 P2,
`CODEX-FINDINGS-gvisor-demos-design-R1.md`), round 2 (Astra, 1fab79f8,
NOT READY 3 P1 / 4 P2, `CODEX-FINDINGS-gvisor-demos-design-R2.md`). Round 2
triggered stopping rule 2 on four families; Paul ruled "A-D as
recommended" (note header and §7, §6.2, §6.5). Those rulings are fixed:
report only mechanisms that fail to honour them, not the choices.

First give one line per P1 and P2 from round 2 (§16 of the note maps
them): resolved, partly, or not. Carry unresolved ones forward, then add
new findings. This is the last round without Paul's go: in a NOT READY,
say whether the P1s share one cause and whether refusing the case up
front or cutting the feature would remove them.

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

Findings ranked P1, P2, P3. Each gives the section, the problem, the
evidence (file:line, verified), the failure scenario, a concrete fix and
the invariant or trust boundary it breaks (that is its fault family). End
with exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another
  round.
- **NOT READY**: one or more P1s, listed.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites.
