# Review brief: no saved copy, ask the owner (#1969), design, round 3 of 3

Repo carlos/platform, branch `never-saved-start-1969`, the commit that adds
this file. Under review:
`docs/superpowers/specs/2026-12-14-no-saved-copy-ask-the-owner.md`.
Nothing is built yet.

You are an independent reviewer. Read the document, then the code it names,
and check every claim against that code. Look for ways to LOSE DATA, or to
start an instance empty that nobody agreed to start empty.

## Fixed: do not re-argue

- Paul, ruling 46: ask the owner; the platform never guesses. Scope: the owner
  sees the reason; tying, draining, removing and adding a box name the
  instances with no known saved copy first, and unknown counts as none;
  `--stateless` is one way out and must rescue an already refused instance,
  swaps off included; an owner confirming once is the other.
- The confirm step must: be plain that data on another box won't come back,
  cover one instance, be recorded with who and when, be spent by one start or
  go stale when the instance moves again, and never override a set-aside copy.
- An owner who confirms knowingly may lose data held on another box. That is
  the decision, not a finding. Losing data they were NOT told about is.
- The start rule's existing weaknesses for instances with a database are not
  findings unless this design makes one worse. Say which instance and how.

## Round 3

Earlier rounds, both NOT READY, both on designs that are now cut:
`CODEX-FINDINGS-never-saved-1969-R1.md` (evidence that an instance never wrote)
and `CODEX-FINDINGS-never-saved-1969-R2.md` (placing an empty database).
Give one line per P1 and P2 of round 2: gone with the cut, or still applies here.

## What to check

1. **Press hardest here: section 4, the confirm step.** Try to make it start an
   instance empty: twice; on the wrong box; after a re-tie, a drain, a
   maintenance round trip or a region move; for a deleted and recreated host;
   with a set-aside copy; with a replica, staged copy or quarantined file that
   exists but was not seen; while the old box still runs, uploads or holds an
   expired lease; across a lost reply, SDK retry, crash or agent restart at
   every step; through a wake path that does not go through
   `restorePlainStaging`; with clock skew. Is the record really read under the
   lease, and can it be handed to `Restore`? Is the create-only put with a
   nonce a sound "once" on the stores boxes use (S3, and the fleet store
   proxy)? Does anything purge or mirror away `empty-starts/`?
2. Is the owner told everything they accept? What else is lost or run again
   (seed command, files, schedules) that the text leaves out?
3. Section 3, the rescue: does `wakeModeChange` from the `Restore` refusal
   really reach a stateless start in `doWake`, with swaps off, on a row that
   has `Stateless=false` and a `GoodVersion`? What stops it: adoption of the
   new build on a refused or asleep row, the lease give-back, `declarationRoute`,
   the manifest hint, `StorageDeclaration`, gates, residents? With swaps on?
   Does a stateless wake really leave database paths and set-aside copies alone?
4. Section 3, `--from-release --version --stateless`: does the console accept
   it unchanged for binary and rootfs releases? Is any setting lost?
5. Section 2: does each door's set match what it really moves? Is a door or an
   automatic path missing? Can "known saved copy" be a false yes? Can the
   answer change between the check and the write in a way that matters?
6. Section 1: staleness, caps, joins, leaks.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish.

A P1 states its failure scenario and the evidence (file:line). Do not raise a
P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives the section, the problem, the evidence
(file:line, verified), the failure scenario, a concrete fix, whether that fix
is simple, and the invariant it breaks. Mark each finding **[confirm]** if it
is about section 4 and **[rest]** if not.

End with exactly one verdict for the whole (READY, READY AFTER FIXES, NOT
READY), and one more line each for:

- sections 1 to 3 alone, without section 4;
- section 4 alone: sound, sound after simple fixes, or cut it.

This is the last round. If NOT READY, say whether the P1s share one cause and
whether cutting section 4 removes them.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of your
own. Do not run the full test suites.
