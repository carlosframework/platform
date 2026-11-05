R1 P1-1 — **Resolved:** the requested release must equal the running console’s release, and its tag must match the stamped commit (`hostsused_floor.go:125–150`).
R1 P1-2 — **Resolved:** the binary test now shares its helper’s `!windows` constraint; Windows `go list` excludes it.
R1 P2-3 — **Resolved:** C14 specifies `make build-console SHA=<tag>`, matching the Makefile’s version stamping.

1. **P1 — Raise-floor: Git grafts can falsify the ancestry proof.**

   **Evidence:** [hostsused_floor.go:177](/home/paulca/amadan.net/carlos/platform-hosts-floor-release/internal/console/hostsused_floor.go:177) inherits Git’s environment and repository configuration. [Line 226](/home/paulca/amadan.net/carlos/platform-hosts-floor-release/internal/console/hostsused_floor.go:226) accepts Git’s ancestry result without excluding grafts or replacement objects.

   **Failure scenario:** a release console’s genuine commit lacks the existing floor commit, but the operator’s checkout supplies rewritten ancestry. The tag still matches the stamped commit; `Contains` succeeds; the verb writes a release floor that admits a build lacking the old floor. Read-only reproduction confirmed the mechanism: ancestry of `50c0cb14` in `v0.28.28` returned exit 1 normally and exit 0 with an inherited `GIT_GRAFT_FILE`, without changing either object or tag.

   **Fix:** refuse grafted history before checking ancestry and disable replacement objects for every Git invocation. Cover repository-local grafts and inherited overrides, with a regression proving refusal leaves the floor unchanged.

   **Fault family:** authentic ancestry—the accepted release must contain the original floor commit.

2. **P1 — Raise-floor: “full commit” validation permits ref substitution across hash formats.**

   **Evidence:** [hostsused_activate.go:302](/home/paulca/amadan.net/carlos/platform-hosts-floor-release/internal/console/hostsused_activate.go:302) accepts either 40 or 64 hex characters without checking the checkout’s object format. [hostsused_floor.go:217](/home/paulca/amadan.net/carlos/platform-hosts-floor-release/internal/console/hostsused_floor.go:217) passes these strings directly to `cat-file` and `merge-base`. Git treats a hexadecimal string as an exact object ID only when its length matches the repository’s hash format; otherwise ref lookup remains possible. Verified in Git’s resolver: [https://raw.githubusercontent.com/git/git/v2.43.0/object-name.c](https://raw.githubusercontent.com/git/git/v2.43.0/object-name.c).

   **Failure scenario:** a SHA-256 checkout contains a branch named after the old floor’s 40-character SHA-1 ID, pointing at an ancestor of the running console’s genuine 64-character commit. Both Git checks follow that branch and succeed, although the old floor object is absent. The tag/stamp equality check does not catch this substitution.

   **Fix:** require both commits to match the checkout’s object format and resolve them through object-only lookup, requiring exact identity before ancestry checking. Add SHA-256 and mismatched-format ref regressions.

   **Fault family:** object identity—a ref must never substitute for the stored floor commit.

Targeted Go tests could not start: Go’s temporary work directory was denied by the read-only sandbox. Review proceeded by reading and read-only checks. The 31-release ancestry claim and changed Go files’ formatting were verified. HEAD `109c4f97` differs from reviewed implementation `c5a9a576` only by the round-2 brief.

**Census envelope `.`: APPROVE.** I read [accounts_hostsused.go:33](/home/paulca/amadan.net/carlos/platform-hosts-floor-release/accounts_hostsused.go:33) through line 70 and [hostsused.go:205](/home/paulca/amadan.net/carlos/platform-hosts-floor-release/internal/provision/hostsused.go:205) through line 218. Acceptance and reads remain unchanged; only refusal wording changes. No new root access or weakened check appears. The independently recomputed envelope matches `8d732496…bc5db3695` in the overlay, and its files are unchanged since round 1.

**NOT READY**