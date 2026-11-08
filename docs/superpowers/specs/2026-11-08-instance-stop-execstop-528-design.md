# Instance stops under PrivatePIDs: a root ExecStop (#528, option 2)

Date: 2026-11-08. Status: design for Paul's option (2), relayed by the
coordinator. Supersedes branch `instance-stop-528` (KillMode=control-group
plus a stop-policy gate), which is parked unmerged.

## Problem and cause (unchanged from the first branch)

Some instance stops end `Result=signal`: the app is SIGKILLed with no
SIGTERM grace. Cause, from the systemd v257.9 source and the dev journals:

- Under `PrivatePIDs=yes`, systemd forks once more inside the new PID
  namespace. If the manager reads the child's pidref before the intermediate
  parent has exited, it marks the main process alien ("not our child").
- At stop, `unit_kill_context_one()` sends SIGTERM to an alien main but
  returns 0 ("nothing to wait for"), and `KillMode=mixed` signals nothing
  else in that phase. So `service_enter_signal()` escalates straight to
  SIGKILL. The trampoline never gets to forward the SIGTERM.
- Every `signal` failure on dev belongs to an alien invocation (demo box
  17/17, sophie generations 73/73); no non-alien stop failed.

## Fix

Add, to the binary run, generation and sidecar templates and the claim-bound
template:

    ExecStop=-+/opt/carlos/carlos instance-stop $MAINPID
    TimeoutStopFailureMode=kill

`instance-stop` is a new root-run verb. It sends exactly one SIGTERM (and a
SIGCONT) to the main process and waits for it to exit, for up to 18 s. If
the main process is still alive at that deadline, the helper sends SIGKILL,
waits up to 1 s more for the exit, and returns: at most 19 s, inside the
unit's `TimeoutStopSec=20`.

`TimeoutStopFailureMode=kill` closes the remaining gap (Astra spec R1 P1).
systemd arms its stop timer before it spawns the helper, so a slow helper
start could still let the timer fire while the main process is alive. With
the default mode (`terminate`), a timeout in `SERVICE_STOP` enters
`SERVICE_STOP_SIGTERM` and signals the main process again: a second SIGTERM.
With `kill` it enters `SERVICE_STOP_SIGKILL` (service.c,
`service_dispatch_timer`, case `SERVICE_STOP`). The mode changes two
timeouts only:
- ExecStop running past 20 s: SIGKILL instead of a second SIGTERM.
- ExecStopPost (`instance-exit`) running past 20 s: SIGKILL to what is left
  instead of SIGTERM.
The SIGTERM phase's own timeout already ends in SIGKILL in both modes. If
the helper stalled for 20 s before it signalled (three syscalls; this would
be pathological), the app gets SIGKILL with no SIGTERM. That cell is listed
below.

Then:

- `KillMode=mixed`, `TimeoutStopSec=20`, `SuccessExitStatus=` and the
  trampoline are unchanged. No pins, locks or rollback state.
- The trampoline forwards the SIGTERM to the app as it does today (the
  trampoline is unchanged, so "old" and "new" trampolines behave alike).
- When `ExecStop` returns, systemd enters its own SIGTERM phase. In every
  case the helper saw the exit, the main process is gone: systemd signals no
  main process, and under `mixed` it goes straight to the final SIGKILL of
  anything left in the cgroup, then `ExecStopPost`. The result comes from
  the main process's exit: 0 or 143 is `success`. If the helper returned
  without seeing the exit (a main process stuck in an uninterruptible wait
  after its SIGKILL), systemd's phases go on as today. Its SIGTERM to a
  process with a SIGKILL pending is never handled. The activator's own
  observer decides completion, as below.

The phases, kept apart:
- **Graceful wait:** up to 18 s from the helper's SIGTERM.
- **Kill request:** SIGKILL through the pidfd.
- **Observed exit:** the pidfd polls readable, up to 1 s later.
- **Completed unit stop:** systemd's own phases and `ExecStopPost`, not
  bounded by the helper. A main process stuck in an uninterruptible wait
  with its SIGKILL pending does not keep systemd waiting forever: its
  kill-phase timer runs out, it runs `ExecStopPost`, and the unit ends
  failed with processes left. The safeguard is the activator's unit
  observer (`unitproc.go`). It holds the stop as unproven while the unit's
  cgroup is populated, and does not release the instance.

### How the helper finds and signals the main process

Settled on a real box (root runner, run 20261108T174833-c5142a, probe
`TestRootExecStopProbe`). A `+` ExecStop in the shipped
`carlos-instance@.service`:

- runs as uid 0 with full capabilities, **in the host PID namespace**
  (`/proc/self/ns/pid` equals PID 1's), so systemd's `$MAINPID` names the
  right process. The `+` prefix turns PrivatePIDs off for that command;
- runs in the unit's own mount namespace: the template's explicit mounts
  are kept, `/opt/carlos/carlos` is present, and `/proc` shows host PIDs;
- runs in the unit's own cgroup (it is the unit's control process);
- has **no seccomp filter** (`Seccomp: 0`). The tenant syscall filter from
  f4d9b095 does not apply to it, so pidfd calls are never filtered.

The helper:

1. takes `$MAINPID` from argv (systemd expands it; empty when there is no
   main process, for example after the main process has already exited).
   With no PID it exits 0 and does nothing;
2. `pidfd_open(MAINPID)`. A failure (`ESRCH`: already gone) exits 0;
3. reads `/proc/self/cgroup` and `/proc/<MAINPID>/cgroup`, and refuses
   unless they are the same cgroup, then checks the pidfd is still alive
   (`pidfd_send_signal(fd, 0)`). Because the pidfd holds the PID until
   that process is reaped, a live pidfd after the read means the cgroup
   read was of the same process. A PID reused by a stranger can never be
   signalled;
4. `pidfd_send_signal(fd, SIGTERM)` once, then `SIGCONT`. As systemd's own
   stop does, a stopped main process must run to forward the SIGTERM;
5. polls the pidfd for exit, up to 18 s. On timeout it sends
   `pidfd_send_signal(fd, SIGKILL)`, waits up to 1 s for the exit, and
   returns.

It reads nothing a tenant writes: argv from systemd, its own and the main
process's `/proc/.../cgroup` (kernel-provided), and a pidfd. It always exits
0 once its arguments parse; the `-` prefix makes any failure harmless.

`systemctl kill --kill-whom=main` was evaluated. It does reach the main
process (15/15 on the runner; none of those starts was alien, so alien reach
is unproven). It is not chosen: it puts a D-Bus round trip to the manager
inside the manager's own stop job, and it still needs a separate way to wait
for the exit.

### Why the SIGKILL comes from the helper

An app that ignores SIGTERM has two possible endings:

- **The helper returns at its deadline with the main process alive.**
  systemd's own SIGTERM phase then signals the main process again, so the
  app gets a second SIGTERM. Then it waits a further `TimeoutStopSec` (40 s
  in all), or SIGKILLs at once if the main process is alien. The two
  endings are inconsistent, and a draining app can be hit by the second
  SIGTERM.
- **The helper SIGKILLs at its deadline (chosen).** The app gets exactly
  one SIGTERM and 18 s, then SIGKILL, whether or not the main process is
  alien. The helper is done within 19 s, inside today's 20 s. A process that
  dies on its SIGKILL ends the stop there; one stuck in the kernel is
  bounded by systemd's own phases, as today. The unit's
  result is `signal` (main killed by 9). Today the same app ends `timeout`.
  Both say "did not stop on SIGTERM".

## The mix matrix

Unit **old** = today's template (no `ExecStop`). Unit **new** = this
branch's. Binary **old** = a `/opt/carlos/carlos` without the
`instance-stop` verb: it prints usage and exits 2. Binary **new** has the
verb. The trampoline is the same code in both, and every row is the same
for the run, generation and sidecar templates.

The binary that matters for ExecStop is the one on disk at stop time.
systemd runs `/opt/carlos/carlos` fresh, via the unit's bind of it. The
trampoline that matters is the one that started the instance.

| unit | binary at stop | main | app | what the app gets |
| --- | --- | --- | --- | --- |
| old | any | non-alien | drains / fast / ignores | today: one forwarded SIGTERM; an app that ignores it gets SIGKILL after 20 s (`timeout`) |
| old | any | alien | any | today: SIGTERM then SIGKILL at once (`signal`, #528) |
| new | new | non-alien or alien | drains | one SIGTERM from the helper, forwarded by the trampoline; exits 0 or 143 (`success`) |
| new | new | non-alien or alien | exits fast | one SIGTERM; exits; `success` (the helper's poll returns at once) |
| new | new | non-alien or alien | ignores | one SIGTERM; SIGKILL from the helper at 18 s (`signal`) |
| new | new | any | stopped (SIGSTOP) trampoline | one SIGTERM, then SIGCONT; drains as above |
| new | new | any | helper stalls 20 s before signalling | no SIGTERM; SIGKILL at 20 s (`TimeoutStopFailureMode=kill`); pathological, never a second SIGTERM |
| new | old | any | any | ExecStop exits 2 (unknown verb), which `-` ignores; then today's row for its alien state |

The cases around a roll:

- **A roll's `daemon-reload` with instances running** (new units over old):
  ExecStop is read at stop time, so a running instance started under the
  old unit stops through the helper, with whatever binary is on disk. That
  is the "new unit" rows: one SIGTERM, or today's behaviour if the binary
  on disk is old. The edge restart that ends every apply stops instances
  this way.
- **Rollback** (old units back over new, old binary back): a running
  instance loses its ExecStop at the reload and stops as today. In the
  window where the binary is already old and the units are still new, the
  "new unit, old binary" row applies: today's behaviour.
- **A box whose binary is older than its units** (any order a manual roll
  script uses): "new unit, old binary", today's behaviour.

No cell gives the app two SIGTERMs. Once the helper has signalled, the app
gets exactly one. The only cells with no SIGTERM to a live main process are
today's (old units, or an old binary) and the pathological stall where
systemd's timer fires before the helper signals; there the app gets SIGKILL
and no SIGTERM, never a second. Every other cell is either exactly one
SIGTERM or today's behaviour.

## Stop paths (when ExecStop runs, and when it does not)

From `service.c` v257.9 (Astra spec R1 P2):

| path | ExecStop? | what the app gets |
| --- | --- | --- |
| `systemctl stop` of an active unit (hibernate, deploy swap, demo takedown, `BindsTo=` edge stop) | yes (`service_stop` → `service_enter_stop`) | the matrix above |
| `RuntimeMaxSec=` expiry | yes (`service_enter_stop`). Seen on the runner: one SIGTERM, drained, `Result=timeout` | demos keep their bound: SIGTERM, at most 18 s, SIGKILL |
| main process exits cleanly by itself | yes, with `$MAINPID` empty (`service_enter_running` → `service_enter_stop`) | nothing: the helper has no PID and exits 0 |
| main process fails, crashes, is OOM-killed | per systemd's normal failure paths, signal phases or stop with no main process | today's behaviour; the helper, if run, has no live PID |
| `systemctl stop` while the unit is still starting (start/start-post) | no (`service_stop` signals directly) | today's behaviour (Type=simple is active almost at once) |
| instance-control's `killGen` (SIGKILL, then stop) | the stop runs it with the main process already dead | today's: an intentional kill |
| `systemctl kill` | no | unchanged |

## Scope

- **In scope:** the binary `carlos-instance@`, `carlos-instance-gen@` and
  `carlos-instance-sidecar@` templates and `claimBoundTemplate`. Demo
  instances are binary instances, so they are covered.
- **Out of scope, recorded on #528:**
  - The oneshot templates (seed, cmd, tty). A oneshot's stop while it runs
    goes straight to the SIGTERM phase, without ExecStop.
  - The rootfs templates. `+` under `RootImage=` is unproven on a real
    box, and the rootfs witness needs an image. They keep today's
    behaviour, and get a follow-up.

## Tests

- **Unit:** the verb's argument handling (empty, junk, own PID), the
  cgroup-match refusal, signal-once-then-wait, kill-at-deadline, and
  continuing a stopped main process. All run against real child processes.
- **Templates:** an invariant. Every template in scope carries exactly
  `ExecStop=-+/opt/carlos/carlos instance-stop $MAINPID`, keeps
  `KillMode=mixed`, and its `TimeoutStopSec=` exceeds the helper's budget.
- **Root-runner witness** `TestRootInstanceStopExecStop`, on the shipped
  template with only its `[Unit]` couplings removed. It requires:
  - **old unit, new binary:** the race reproduces (at least one alien start
    ends `Result=signal`);
  - **new unit, new binary:** 40 draining and 40 fast-exit stops, all
    `success` with exactly one SIGTERM, with at least one alien start in
    each set;
  - **ignores SIGTERM:** one SIGTERM, then a kill within the bound;
  - **new unit, old binary:** the old binary (built from origin/main) at
    `/opt/carlos/carlos`, under the new unit, behaves as today, with no
    second SIGTERM;
  - **old trampoline started, new unit at stop:** start under the old unit
    with the old binary, then install the new unit and binary and
    `daemon-reload`; the stop delivers one SIGTERM;
  - **rollback:** start under the new unit and binary, then put the old unit
    back and `daemon-reload`; the stop behaves as today;
  - **RuntimeMaxSec=:** the unit expires through the helper, with one
    SIGTERM;
  - **stopped main:** the trampoline is SIGSTOPped, then the unit is
    stopped; the app drains on one SIGTERM;
  - **main exits by itself:** ExecStop runs with no `$MAINPID` and the unit
    ends `success`;
  - **manager timeout before the helper signals** (a stalled ExecStop under
    a 3 s `TimeoutStopSec=`): no SIGTERM, SIGKILL at the timer, empty
    cgroup;
  - **manager timeout after the helper's SIGTERM** (an app that ignores
    it, 3 s `TimeoutStopSec=`): exactly one SIGTERM, then SIGKILL, empty
    cgroup;
  - for every stop, the final unit result, `ExecMainStatus`, the
    ExecStopPost exit record in the run directory, and an empty cgroup.
    The activator's completion and retention are unchanged code
    (`unitproc.go`), which the unit tests of that package already cover.
    The witness drives systemd directly.

## Census

`instance-stop` is a new root-run unit. It reads only argv (systemd's
`$MAINPID`), `/proc/self/cgroup` and `/proc/<MAINPID>/cgroup`, and acts only
through a pidfd. The three templates and the claim-bound template change by
one ExecStop line each. `make census-card`, CLAIMS, `census-propose`, then
Astra's cross-family verdict on #280.
