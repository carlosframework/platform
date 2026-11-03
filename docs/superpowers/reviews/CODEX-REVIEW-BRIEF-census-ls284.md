# Review brief: census ruling ls284 (litestream-oom-284), round 1 of 3

Repo carlos/platform, branch `litestream-oom-284`, commit
67042203fb9f30c71fbe0682058c56f35d70eef9 (the census proposal; this brief is
the commit after it and changes nothing in scope).
Under review: the census card
`docs/superpowers/notes/census-proposal-ls284.md` and the diff
`origin/main...67042203` for the files it names:

- `internal/host/units/carlos-litestream.service`
- `internal/ops/ops.go`, `internal/ops/litestream_memory.go`,
  `internal/ops/flock_unix.go`, `internal/ops/flock_windows.go`
- `internal/host/restartwatch.go`, `internal/host/metrics_loop.go`,
  `internal/host/alertsink.go`
- `internal/metrics/alert.go`
- `internal/alerting/ruletext.go`

`origin` is amadan.net. Run `git diff origin/main...67042203 -- <file>`.

Authorities, merged on main: AGENTS.md, "The census: the reviewer decides"
(read all of it), and the census card itself. This is a census ruling, not a
code review: the question is only what root reads, runs or follows.

You are an independent reviewer from the other model family. Paul does not
rule on census units (#280, 2026-10-26); your verdict is the approval.

## Fixed: do not re-argue

- The feature (discussion #284): `carlos ops litestream` writes a systemd
  drop-in sizing the replicator's MemoryMax from the database count, and
  the box agent alerts on platform units that restart in a loop. Whether the
  feature is wanted is not in question.
- The sizing numbers (256M + 8M per database, floor 512M, GOMEMLIMIT three
  quarters) are not a census matter.

## What to check

For every unit and every re-pinned envelope on the card, give approve or
reject, citing the lines you read.

1. `writeMemoryDropIn` and `runLitestream`: what decides the drop-in path
   and the `.reload-pending` marker path? Can a tenant, an app or a box
   agent create, write or name either path, or the directory locked with
   `os.Open`, so that root's `MkdirAll`, `Lstat`, `Open`, `ReadFile` or the
   safefile write follows something it did not before? Note the default path
   is used only when `--out` is the default config path.
2. `configDBCount`: it reads the config at `--out` after this run wrote it.
   Is that file anything other than root's own output? What does its count
   decide (only the size of the cap)?
3. `systemdDaemonReload` and `platformUnitRestarts`: are the argv fixed, with
   no caller input? Is the `carlos-*.service` pattern passed to systemctl as
   an argument (no shell)?
4. `loadRestartWatch`: it reads `<dataDir>/monitor/restarts.json`. Who can
   write that path on a box? What does the parsed content decide? The claim
   is: only the restarts alert's count, and a malformed file is an empty
   watch.
5. `carlos-litestream.service`: MemoryMax 256M to 512M, GOMEMLIMIT, and
   RestartSteps/RestartMaxDelaySec. Confirm ExecStart, User, sandboxing and
   the files the unit reads are unchanged, and nothing weakens a check the
   recorded basis (`accepted-legacy;rev3=J4;basis=root-input`) relies on.
6. Envelopes `internal/alerting`, `internal/host`, `internal/host/units`,
   `internal/metrics`, `internal/ops`: read every changed function and what
   it reaches. The alerting, metrics and alertsink changes are text and
   alert evaluation; say if any of them reads or runs anything.
7. New dispositions (`legacy`, `accepted-legacy`, frozen) for the five new
   units: right for their reads?

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work.
  Blocks merge. For the census, a rejected unit is a P1.
- **P2**: wrong or missing. Fixed without reopening this review. (The
  census, and review of any newly changed security, root, termination
  or production-storage behaviour, still check the fix; see AGENTS.md,
  "Stopping rules".)
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for
  another round.

A P1 states its failure scenario and the evidence (file:line). Do not
raise a P2 to P1 to keep the review open.

## Output

First a table: `unit or envelope | verdict (approve/reject) | lines read`.
Then findings ranked P1, P2, P3. Each gives the unit, the problem, the
evidence (file:line, verified), the failure scenario, a concrete fix and
the invariant or trust boundary it breaks (that is its fault family). End
with exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another
  round.
- **NOT READY**: one or more P1s, listed.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites.
