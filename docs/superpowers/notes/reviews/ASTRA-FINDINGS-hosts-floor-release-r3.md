R2 P1-1 — **Resolved:** Git invocations discard inherited `GIT_*` variables, disable replacement objects and commit graphs, and refuse repository grafts before checking ancestry ([hostsused_floor.go:197](/home/paulca/amadan.net/carlos/platform-hosts-floor-release/internal/console/hostsused_floor.go:197), lines 197–210 and 262–285).

R2 P1-2 — **Resolved:** both commits must match the checkout’s hash format and resolve to their exact object IDs before ancestry checking ([hostsused_floor.go:287](/home/paulca/amadan.net/carlos/platform-hosts-floor-release/internal/console/hostsused_floor.go:287), lines 287–306).

No outstanding or new P1, P2, or P3 findings. Within the stated operator-mistake threat model, I found no remaining unsafe acceptance. Conditional writes preserve conflict handling; activation refuses non-release builds before writes; the CLI’s acceptance predicate remains unchanged. The 31-release ancestry claim is verified, including exclusion of every earlier release tag.

Targeted Go tests could not start: creating Go’s temporary work directory failed with `read-only file system`. Review proceeded by reading and read-only checks. Changed Go files pass formatting checks; Windows package listing excludes the constrained binary test. No repository files were changed.

**Census envelope `.`: APPROVE.** I read [accounts_hostsused.go:33](/home/paulca/amadan.net/carlos/platform-hosts-floor-release/accounts_hostsused.go:33), lines 33–70, and [internal/provision/hostsused.go:205](/home/paulca/amadan.net/carlos/platform-hosts-floor-release/internal/provision/hostsused.go:205), lines 205–218. The change affects refusal wording only, introducing no new root access or weakened check. The independently recomputed envelope matches `8d732496b55a5967e0f7328c1afe6a1466c1ff427d49ad73932b84cbc5db3695`; no census unit changed.

**READY**