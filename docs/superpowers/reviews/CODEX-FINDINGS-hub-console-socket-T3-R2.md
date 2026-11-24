R1 P1 — **Partly resolved:** foreign-owned directories are refused, but systemd can change ownership without replacing the legacy listener.
R1 P2-2 — **Resolved:** the edge refuses an affirmative record while `reload-pending` exists.
R1 P2-3 — **Partly resolved:** reads now validate trust, but symlinks are not replaced as claimed.

1. **P1 — Changing directory ownership does not establish the listener’s identity.** Spec §3, §4 step 5.

   **Evidence:** [consolefleet.go:222](/Users/paulcampbell/github.com/carlosframework/platform-console-addr/internal/host/consolefleet.go:222) accepts an existing directory once its UID matches. [replicaconsole.go:217](/Users/paulcampbell/github.com/carlosframework/platform-console-addr/internal/edge/replicaconsole.go:217) checks that UID and the socket’s type; [line 87](/Users/paulcampbell/github.com/carlosframework/platform-console-addr/internal/edge/replicaconsole.go:87) connects without authenticating the peer. Systemd [recursively changes ownership of existing runtime directories and their contents](https://www.freedesktop.org/software/systemd/man/latest/systemd.exec.html#RuntimeDirectory=).

   **Failure scenario:** A legacy app retains its bound `fleet.sock` after its on-disk claim disappears. Starting the console with the new drop-in changes the directory’s ownership to the console UID, but does not close the app’s listener. A subsequent pass certifies exclusivity. During console startup—or persistently if the still-old console binary does not implement the socket—the edge sends fleet tokens to that legacy listener. Chowning the socket inode does not change which process holds its listening descriptor.

   **Concrete fix:** Authenticate the connected Unix peer against the authorized console UID before writing any HTTP bytes, with connection reuse respecting identity changes. Add a regression covering an attacker’s live listener surviving directory/socket chown.

   **Fault family:** **Same as R1 P1: live socket ownership must follow the console’s identity.** Filesystem ownership alone does not prove that identity.

2. **P2 — Symlinked drop-ins are rejected but never repaired.** Plan Task 3; carried from R1 P2-3.

   **Evidence:** [consolefleet.go:332](/Users/paulcampbell/github.com/carlosframework/platform-console-addr/internal/host/consolefleet.go:332) recognizes only `fs.ErrPermission` as a replaceable untrusted file. However, [safefile/file_linux.go:83](/Users/paulcampbell/github.com/carlosframework/platform-console-addr/internal/safefile/file_linux.go:83) rejects a symlink or multiply linked file with an ordinary formatted error.

   **Failure scenario:** A symlink at the fixed drop-in path causes every pass to fail instead of replacing it, contrary to the stated repair behavior.

   **Concrete fix:** Validate the directory chain separately, then distinguish replaceable invalid final entries using structured errors or descriptor-relative inspection. Test symlink and hard-link cases through the real reader.

   **Fault family:** Root configuration trust validation and repair.

3. **P2 — The inactive-console directory refusal was dropped.** Spec §4 step 5.

   **Evidence:** [consolefleet.go:218](/Users/paulcampbell/github.com/carlosframework/platform-console-addr/internal/host/consolefleet.go:218) checks ownership and returns true without consulting `ActiveState`.

   **Failure scenario:** An inactive console with a leftover, console-owned directory is certified exclusive. The spec explicitly requires refusal when the console is inactive and the directory remains.

   **Concrete fix:** Restore that check alongside the UID check, and test an inactive console with a matching-owner directory.

   **Fault family:** Socket authorization must respect the specified console lifetime.

4. **P2 — Numeric `User=` values cannot resolve.** Spec §4 step 5; round 2 identity check.

   **Evidence:** [consolefleet.go:297](/Users/paulcampbell/github.com/carlosframework/platform-console-addr/internal/host/consolefleet.go:297) always calls `user.Lookup`, which looks up a username. Systemd also [accepts numeric UIDs](https://www.freedesktop.org/software/systemd/man/latest/systemd.exec.html#User=).

   **Failure scenario:** A valid `User=997` console is refused because the code searches for a username literally named `997`.

   **Concrete fix:** Parse and validate numeric UIDs separately; use username lookup for names. Cover numeric zero and a nonzero UID.

   **Fault family:** The identity resolver must implement systemd’s `User=` semantics.

The repeated P1 family triggers stopping rule 2: do not proceed directly to a third repair iteration. Paul’s choices are an upfront refusal gate with operator-visible recovery, cutting automatic socket selection, or enforcing peer identity in one place with a regression test. I recommend the third.

Static review against `65e1bf21379b9904d3741666dd605cd42c3a8870`; no files edited, subagents spawned, or test suites run.

**NOT READY**