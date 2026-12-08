# Review brief: census proposal, inference gateway box (plan 3), round 1 of 3

Repo carlos/platform, branch `inference-gateway-build`, commit 09365a4a8656d1d5a6274c9aa6c9343dafa38864.
Under review: the census card `docs/superpowers/notes/census-proposal-inference-box.md`, its
overlay `internal/provision/testdata/plan14-root-reads-inference-box.tsv` and chain line, the
record-write census layer `internal/provision/inference_box_census_test.go`, and the branch's
diff against main: `git diff 7635c7d885f00c06c1def60362b6f3bf54f31bbc..09365a4a8656d1d5a6274c9aa6c9343dafa38864` (the merge
base with the amadan.net `origin/main`).
Authority: AGENTS.md "The census: the reviewer decides" (read it whole). Context, not
authority: the spec `docs/superpowers/specs/2026-09-21-platform-inference-design.md`
(revision 8, approved by Paul 2026-11-30) and plan
`docs/superpowers/plans/2026-11-30-inference-plan-3-box.md`. Both arrive with this branch;
they are not another unmerged branch. Judge the census against the code, not against them.

You are an independent census reviewer (the author is a Claude model). Read the card, then the
diff for every unit and envelope it lists, and give a verdict for each, citing the lines you read.

Reject a unit (as a finding the author fixes) if the change lets root open, run, query or follow
anything it did not before from a path or input a tenant, an app or a box agent can create, write
or name; if it weakens a check, refusal, validation, argument or environment root relies on; if a
new disposition is wrong for the unit's reads; if a removed or left unit moved rather than went;
or if the diff cannot settle any of these. Otherwise approve it.

## Context you will need

- The branch adds an inference gateway that runs on a platform box under its own static user,
  `carlos-inference`: `carlos-inference.service` (`carlos inference serve`) and
  `carlos-inference-litestream.service` (`carlos inference replicate [-flush]`), both in
  `internal/host/units/`. Both are armed fleet-wide like `carlos-relay` and are a skipped
  condition on any box without `/etc/carlos-inference/vendor-key`.
- Root's side of the change (plan 3 Tasks 4 to 6):
  - `internal/host/bootstrap.go`: a sysusers line, a `useradd` in `privilegedPlan`, two tmpfiles
    lines and two staged directories (`/etc/carlos-inference` 0750 root:carlos-inference,
    `/var/lib/carlos-inference` 0700 carlos-inference), `conditionArmed` and `enabledUnits`.
  - `internal/host/systemapply.go`: `restartInference`, called after `restartRelay` on apply and
    on rollback.
  - Every tenant template, the claim-bound template, the demo drop-in and
    `execsandbox.gvisorHidden` hide the three inference paths.
  - `internal/managedboot/units.go`: both units join `WorkloadUnits`.
  - `internal/ops/litestream.go`: `litestreamVersionOutput` is exported as
    `LitestreamVersionOutput`, and `LitestreamConfig` delegates to a shared
    `RenderLitestreamConfig`.
- The author's claim is that root runs none of the new `internal/inference/...` or
  `internal/inferencebox` read units. `inferencebox.ReadEnv` refuses euid 0 first, in `serve`,
  `replicate` and `-flush`. The only new code root runs is `carlos inference restore confirm`
  (`inference_box.go`, `internal/inferencebox/confirm.go`). It dials
  `/run/carlos-inference/control.sock` through `unixdial.Checked`, decodes a bounded JSON answer
  from the gateway and prints it. Check that claim; do not take it on trust.
- The record-write census (9B8) layer re-digests three key-sites and adds three `nonrecord` Put
  sites for the gateway's heartbeat object `control/inference-ack/<box label>.json`.

## What to check

1. **Root reach.** Find every path by which root (uid 0) runs new or changed code. That covers
   the root binary's CLI, the apply, rollback and bootstrap paths, and PID 1's reading of the new
   unit files. For each, say what it opens, runs, queries or follows, and who can write that
   input. In particular:
   - `restore confirm`: who can bind the socket, what root does with the answer
     (`renderEvidence`, `shown`), and whether any answer makes root act beyond printing.
   - `restartInference`: constant unit names, its group-maintenance check, and errors swallowed.
2. **Unit files as root reads.** PID 1 reads both new units as root. Check for a `+`/`!` prefix,
   a root `ExecStart*`, a bind source or `EnvironmentFile` a tenant, app or agent can write, and
   any path in them under `/data`, `/run/carlos` or another tenant-writable tree.
3. **tmpfiles, sysusers, useradd and the staged directories.** Can any line be made to create,
   chown or follow something a tenant, app or agent controls? `d` on an existing path,
   symlinks, and the `carlos-inference` user's own directory.
4. **Template hides.** Confirm each changed template line only adds optional
   `InaccessiblePaths=` entries and removes nothing. Confirm the gVisor templates' change
   matches `gvisorHidden`.
5. **`internal/ops`.** Is the box-wide `carlos ops litestream` output byte-identical? Did the
   rename move a check rather than delete one? `litestreamVersionOutput` is on the card as
   removed and `LitestreamVersionOutput` as new.
6. **New dispositions.** 63 new units are written `legacy`, `accepted-legacy`, frozen. Say
   whether that is right for each unit's reads. Many are the scanner matching a name: `Open`
   is `authority.Open`'s signature check, `ReadAt` is a struct field, `Query` is
   `r.URL.Query()`, and `Read` is `crypto/rand`. Confirm or refute each one you rely on.
7. **Envelopes.** For each of the 16 re-pinned envelopes, read the changed functions in the
   package and what they reach.
8. **9B8.** Are the three new Put sites correctly `nonrecord`? Are the three re-digested
   key-sites still `key-site / lit:instances` with no record write added?

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review. (The census, and review of any
  newly changed security, root, termination or production-storage behaviour, still check the
  fix; see AGENTS.md, "Stopping rules".)
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for another round.

A P1 states its failure scenario and the evidence (file:line). Do not raise a P2 to P1 to keep
the review open.

## Output

First, one line per unit (changed, new and removed) and one per envelope: APPROVE or REJECT,
with the lines read. Then the findings, ranked P1, P2, P3. Each gives the unit, the problem, the
evidence (file:line, verified), the failure scenario, a concrete fix, and the invariant or trust
boundary it breaks (its fault family). End with exactly one verdict:

- **READY**: no P1 and no P2. Every unit and envelope approved.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another round.
- **NOT READY**: one or more P1s, listed.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of your own. Do not run
the full test suites. Leave GOCACHE unset.
