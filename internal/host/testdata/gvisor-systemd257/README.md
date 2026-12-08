# systemd 257 captures

The 18 `.show`, `.all.show` and `.cat` files here are unedited systemd 257
output from root-runner run `20261201T143111-bdbcb1` (linux-arm64, instance
`i-0d281496f2de38a5d`), written by `TestRootGVisorSystemdCapture` from the
production units: the pinned runsc argv (`--platform=systrap
--directfs=true`, one `--root` per container) and the host containment of
gVisor flagship plan slice 3 after its round 2 fixes (F4: the six-capability
`CapabilityBoundingSet=`, `IPAddressDeny=any` with no `IPAddressAllow=`,
`ProtectControlGroups=strict`, which systemd shows as `yes` with
`ProtectControlGroupsEx=strict`, `InaccessiblePaths=`, and the one
filesystem contract: `TemporaryFileSystem=/data /opt /run /var` with the
per-unit `BindPaths=`, `BindReadOnlyPaths=` and `ReadWritePaths=`, which
bind back the runsc set, the platform binary and the unit's own paths),
and F9's separate streams: the run and build units' stdout and stderr are
the journal, `OpenFile=` gives their ExecStart the log socket (run, shown
as the bare path) or the diagnostics file (build, F9 round 1, opened for
appending since round 2 and shown as `<path>::append`), and `runsc run
--pass-fd=3:1,3:2` hands it to the guest; and the gVisor follow-ups'
syscall deny-list (`SystemCallFilter=`, shown with its groups expanded,
and `SystemCallErrorNumber=ENOSYS`, shown as `38`), and inference gateway
plan 3's `-/etc/carlos-inference` in `InaccessiblePaths=`, after
`-/etc/carlos-mailer`, as `execsandbox.gvisorHidden` and the three gVisor
templates list it. `capture.json` gives each file's size and sha256.

They replace the run `20261129T212337-5aea10` captures, whose
`InaccessiblePaths=` line inference gateway plan 3 (Task 6) had patched to
add `-/etc/carlos-inference`; systemd prints that line exactly as patched.
Those replaced the follow-ups' first captures (run
`20261129T201018-5ef7fa`, whose unit files still named the two kexec
calls), which replaced the F9 round 2 captures (run `20261129T181930-8ec904`),
which replaced the F9 round 1 captures (run `20261129T171517-1a57be`),
which replaced the F9 captures (run `20261129T162829-1d7230`), which
replaced the F4 round 2 captures (run `20261129T152006-cf5bb7`),
which replaced the round 1 captures (run `20261129T140528-b55171`), which
replaced the run `20261109T074820-cf2de7` captures, which slice 2 had
patched to add the two runsc flags. To refresh them, run that test on
the root runner and decode its `TASK9_CAPTURE` lines.
