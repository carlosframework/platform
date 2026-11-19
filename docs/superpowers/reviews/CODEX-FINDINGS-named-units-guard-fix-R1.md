Round 1, reviewed `origin/main...933016ff8748007c2678033242ce4e351bfa8ce1`. **No P1, P2 or P3 findings.**

The change follows the ruling:

- Existing `OpenTrustedFile` callers retain their checks. The split uses the same directory traversal and file validation. Directory symlinks and non-directory components return errors that remain refusals.
- Permission failures from the directory stage become unguarded; permission failures from the marker-file stage still refuse.
- An agent-owned `/opt/carlos` cannot supply declaration bytes or establish a trusted console binding. The fetch hold still checks hosts in the installed declarations and includes the trusted guard’s host. `proofnamed.go` is unchanged.
- Installed and unchanged fetch outcomes preserve the unguarded reason in status and journal output. The local install verb prints it after a successful install.

Census verdicts for the reviewed commit:

| Unit or envelope | Verdict and evidence |
|---|---|
| `RunSystemNamedUnitsInstall` | **APPROVE** — `internal/host/unitops.go:254–273`: retains the root-only gate and operator-selected input; adds successful-install reporting. |
| `consoleGuardHost` | **APPROVE** — `internal/host/unitops.go:195–228`: implements the directory/file distinction; retains marker size, host and exact-path checks. |
| `OpenTrustedDir` — new disposition | **APPROVE**, `legacy / accepted-legacy` — `internal/rootstate/file_linux.go:38–43`, `state_linux.go:24–116`: reuses the existing trusted walk without creating directories. |
| `OpenTrustedFileIn` — new disposition | **APPROVE**, `legacy / accepted-legacy` — `internal/rootstate/file_linux.go:50–63`, `internal/safefile/file_linux.go:61–104`: opens one name relative to the trusted descriptor and checks type, ownership, links and permissions. Production supplies a root-owned descriptor. |
| `.` envelope | **APPROVE** — `system_namedunits.go:46`: pickup wording changes; command authority and dispatch remain unchanged. |
| `internal/host` envelope | **APPROVE** — `unitops.go:58–103,195–273`; `namedunitsfetch.go:137–190,229–245,350–378`: validation, locking, source selection and rollback protection remain intact. |
| `internal/rootstate` envelope | **APPROVE** — `file_linux.go:12–64`: existing opener unchanged; new helpers preserve its production checks. |

By inspection, the untrusted-chain regression tests would fail under the previous refusing behavior. Trusted-chain tests cover malformed and oversized markers, symlinks, writable files and hard links.

**Verification limit:** targeted tests could not start because the read-only sandbox blocked Go’s module update and build-directory creation. Runtime results and census-test execution are therefore unverified. `git diff --check` passed. No files were edited, reviewers spawned or full suites run.

**READY**