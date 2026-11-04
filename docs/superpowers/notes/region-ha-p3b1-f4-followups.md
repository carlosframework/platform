# P3b-1 F4 controller handoff

F4 review round 1 remains closed: Opus reviewed a81a885c against amadan
origin/main f6f91e2a, READY, 0 P1 / 0 P2 / 4 P3. It approved the external
`group-init.sh.tftpl` census unit and the `infra/modules/region-host` envelope.
The controller records that approval on #280. No implementer amadan write
or new review was made in rounds 2–4.

Implementer round 4 completes the witness lifecycle under Paul's final
rulings: `floor=absent-expected (Paul 2026-11-04 21:09Z)`, the artifact SHA-256
pin for both renders, the supplied dev public key verified through Go's
release package, exact S3 object reads and the approved bucket-list statement.
`LIVE_BLOCKERS` is empty. Execution requires both `--execute --i-have-budget`
and an unused slot in the durable two-run ledger. The implementer ran no
live witness and spent no live-run budget.

The new AWS lifecycle code needs the controller's review before execution.
The prior staging review did not cover live resource creation or cleanup.
Carry the closed round history forward; implementation round 4 is not review
round 4. Root source and census fingerprints are unchanged in this round.

The four P3 items from the closed review now stand as follows:

1. Exec-site audit: fixed the trailing `bootstrap.sha256` comment bypass and
   added direct-exec, shell-wrapper and unverified-exec mutations.
2. Staging lifetime: unchanged safe refusal. A failed boot may retain its
   root-only staging directory. Rerunning user data refuses existing helper
   or exclusive output files; never reuse those inputs. The witness always
   terminates its instance, including on boot failure.
3. Witness evidence: a separate cloud-boothook observer records the actual
   staging leaf before ingress, its removal and the parent mount afterward.
   Part 1 remains byte-identical to the module render. The collector waits
   for the denied-publication journal event. The observer reports final
   `cloud-init status --long` to the console after scripts finish.
4. Render hygiene: each render uses a fresh module copy. Provider downloads
   are cached outside that copy. The copy is removed in `finally`.

P8 is explicitly inferred from successful W4. P10 checks effective installed
edge/control unit settings, the live edge process's privileges and bind-mount
flags. It does not repeat the separate active tenant/sidecar kernel drill or
claim reboot coverage. No W/P real-AMI assertion has passed in this round;
the dry-run table marks them NOT RUN.

The controller's round-4 report, read-only preflight, dry-run call plan,
assertion table and test logs are under
`/home/paulca/.cache/p3b1-f4-work/`. The report is `astra-4-report.md`.
Pending creates with no recoverable owned id remain LEAKED/unknown; a missing
response never licenses declaring an instance terminated or deleting a
same-name foreign resource. `--cleanup-only RUN` uses the original journal
and baseline without spending a run; it preserves the original boot verdict
and assertion table. Adding `--dry-run` only prints its plan.

## Implementer round 5: lifecycle R1 fixes

The lifecycle Opus R1 at `e8c9cd00` is NOT READY; its census verdict is
APPROVED. This is separate from the closed staging R1 above. The round-5
brief authorizes implementation fixes, targeted checks and local commits,
with no live execution, push, amadan write or new review.

P1-1 now passes raw gzip MIME through a private file and `--user-data
fileb://...`; launch JSON contains no UserData. P2-1 writes redacted operator
logs to the run directory and makes console output best-effort. P3-2,
P3-3, P3-4, P3-5, P3-6, P3-7 and P3-10 are implemented and tested: exact
bootstrap-line guards, the sysctl directory walker, a bounded independent
observer service with monotonic observations, delete-marker chronology,
resource-by-resource leak reporting, the fixed live budget path and SSM
create rejection handling. The AWS adapter also preserves console text
already decoded by botocore.

The template changed by adding only `/etc/sysctl.d` to the existing walker.
The census proposal was regenerated with the same name. The earlier census
approval does not cover this new fingerprint; the controller owns the next
review step. No implementer review was commissioned.

The following lifecycle R1 findings remain notes only, as the round-5 brief
requires. Their descriptions were not included in that brief, and no local
copy of the lifecycle R1 findings was available; preserve the review's IDs
without inventing their content:

- P3-1 — carried forward from lifecycle R1; no code change in this round.
- P3-8 — carried forward from lifecycle R1; no code change in this round.
- P3-9 — carried forward from lifecycle R1; no code change in this round.

The implementation report, per-call AWS encoding audit and validation logs
are under `/home/paulca/.cache/p3b1-f4-work/`, starting with
`astra-5-report.md`. Real-AMI assertions remain NOT RUN; all 24 simulated
resources were confirmed gone. No live budget slot was consumed.

## Implementer round 6: F6 and witness assertions

Live run `f4w1` completed cloud-init but edge failed with 203/EXEC: the
script's umask 077 reached the released v0.34.2 installer, which created
`/opt/carlos` as root:root 0700. The installed binary itself was 0755.
Only the host-env install exec now runs in a subshell with umask 022;
the parent and both hairpin bootstrap calls retain 077. The template also
chmods its new instance-control drop-in directory to 0755. Go explicitly
chmods host.env to 0600; no released Go code changes in this branch.

W20 was a false failure: the live journal records successful resets through
edge's ExecStartPre and ExecStopPost. The later inactive unit had lost its
execution timestamp. W20 now requires completed current-boot reset journal
entries and successful result/status, including when that timestamp is zero.
P10 correctly failed only its missing live edge process check; its installed
unit and mount checks passed. W8 now refuses an exec attempt without an
active edge PID. The selected f4w1 evidence and first budget reservation are
committed test fixtures; the original evidence remains unchanged.

**Deferred release work, not part of this branch:** make install modes
independent of the caller's umask, using the existing descriptor-based
path checks. Explicitly set `/opt/carlos`, `/opt/carlos/system` and
`/opt/carlos/system/router` to 0755; do not fix only the final directory.
Audit the other no-chmod creations listed in `astra-6-report.md`: host-env's
missing `/etc/carlos`, any newly created intermediate bootstrap directory,
`registry.db` (0640), embedded units and sysusers/tmpfiles/journald files
(0644), and a newly created edge drop-in directory (0755). Preserve private
0700/0600 runtime, journal, lock and consumption files, ownership handoffs,
and host.env's explicit 0600. Cover the unit-refresh helper's mkdir paths
too. Add a process-isolated install test under umask 077 that checks every
mode and proves the carlos user and a separate DynamicUser-like principal
can traverse the executable paths, while neither gains private-state
access. Deliver that work in a new release; the third window must use this
template fix with the existing v0.34.2 binary.

The read-only recheck confirmed f4w1's terminated instance, absent IAM
role/profile, empty parameter subtree and absent scratch bootstrap versions
and delete markers. The original evidence object is deliberately retained.
The live ledger still contains only f4w1; a new run ID can use the single
remaining slot. No live execution, AWS write, push, amadan write or review
was performed in round 6. The controller owns review of the changed template
and census fingerprint, then the remaining live run. This implementation
round does not reopen or reset the review histories above. Full audit and
validation evidence: `/home/paulca/.cache/p3b1-f4-work/astra-6-report.md`.
