- **R1 P1-1 — Partly resolved; carried as P1.** Environment derivation is gone, but another root writer can materialize an app-chosen value into the new endpoint’s directory.
- **R1 P1-2 — Decline holds.** Rev 2 neither reads the version store nor changes the console release-provenance contract.
- **R1 P1-3 — Resolved.** The socket path does not depend on environment derivation.
- **R1 P2-4 — Resolved.** No executable-identity inference from argv remains.
- **R1 P2-5 — Resolved.** Endpoint selection observes the socket per call; the old address-refresh ordering problem is gone.
- **R1 P2-6 — Partly resolved; carried as P2.** The projection and healthy-box display are specified, but freshness, successful-call verification, and the required UX pass remain incomplete.

Reviewed the requested spec revision. Checkout `ff7c17465` differs from the requested commit only by the round-2 brief; the branch’s implementation code matches its `origin/main` base. No files edited, subagents spawned, or test suites run.

1. **P1 — §§3, 6–7: an app can claim `/run/carlos-console` through root’s capability renderer.**

   **Evidence:** The claim at spec lines 60–64 that no root writer renders such a directive from app data is false. [`internal/caps/render.go:168`](/Users/paulcampbell/github.com/carlosframework/platform-console-addr/internal/caps/render.go:168) renders `RuntimeDirectory=` directly from `s.RuntimeDir`. `internal/caps/caps.go:87–95,351–357` neither reserves `carlos-console` nor rejects its syntax. The collision check at `internal/caps/converge.go:744–761` accepts an absent directory; its scan reads only capability drop-ins for `carlos-app@` units (`775–805,837–848`), so it cannot see the proposed `console.service.d/70-…` claim.

   **Failure scenario:** While the console directory is absent—before its first restart, while stopped, or on a hub without a console—a unit-backed app claims `runtime_dir: carlos-console`. A static-user app, including an existing host-role app (`render.go:252–263`), gets a plain directory owned by its user. It can chmod that directory to 0755 and bind `fleet.sock` with connectable permissions. Both proposed edge checks pass: neither establishes that the directory belongs to the console. With no env override, fleet bearer tokens reach that app. This does not require replacing the console executable.

   **Fix:** Reserve the namespace in the capability validation gate, and define refusal/migration for already-installed conflicting claims before enabling socket selection. Adding the reserved name alone does not remove existing unit configuration. Test the real renderer/converger path, including an absent console directory and a pre-existing claim, rather than only synthetic socket fixtures.

   **Fault family:** App-controlled data becomes endpoint authority because root materialized it—the same trust boundary as R1 P1-1.

2. **P2 — §§4, 10: failed reloads have no durable recovery contract.**

   **Evidence:** Spec lines 112–118 require reload only when bytes change and say a failed write or reload changes nothing. But [`hostfloor.Durable:51`](/Users/paulcampbell/github.com/carlosframework/platform-console-addr/internal/hostfloor/disk.go:51) renames before its final directory sync; even a returned write error can follow publication. A subsequent reload failure necessarily occurs after publication. The existing config-delivery implementation explicitly records reload debt before mutation (`internal/appconfig/unitsync.go:426,484–492,507–524`).

   **Failure scenario:** The drop-in is published, then reload fails or the process exits. The next pass finds identical bytes and skips reload, reporting `unchanged` while systemd still has the old configuration. Removal has the corresponding problem.

   **Fix:** Specify durable pending-reload state and retry it independently of byte equality. Distinguish installed-on-disk from applied-to-systemd status. Add publication-error, reload-failure, and interrupted-pass recovery tests; replace the inaccurate “changes nothing” assertion.

   **Fault family:** Published configuration and effective systemd state diverge without recovery.

3. **P2 — §§3–4, 7, 10: the drop-in does not establish the stated runtime-directory lifecycle for every accepted unit.**

   **Evidence:** Spec lines 69–73 assume no preservation, but lines 108–110 do not set or validate `RuntimeDirectoryPreserve`. The only proposed probe reads `Id,LoadState,EnvironmentFiles` (`internal/host/unitops.go:302–305`). Systemd’s preservation setting applies across the unit; `RuntimeDirectoryMode` likewise applies to all listed runtime directories. [systemd.exec](https://www.freedesktop.org/software/systemd/man/latest/systemd.exec.html#RuntimeDirectoryPreserve=)

   **Failure scenario:** An existing `console.service` with preservation enabled keeps the directory during restart or stop, contradicting §7. An existing private runtime directory can also become 0755 when the new scalar mode overrides its previous setting. Accumulating directory names does not preserve their previous permissions.

   **Fix:** Define and validate the supported effective configuration, refusing incompatible preservation or existing-directory requirements with a visible reason. Add systemd-backed lifecycle/composition coverage; a temporary Unix listener alone cannot establish these semantics.

   **Fault family:** Effective systemd configuration differs from the lifecycle and permissions the design promises.

4. **P2 — §§8–10, carried from R1 P2-6: remote rollout verification remains incomplete.**

   **Evidence:** Spec lines 185–193 report the last selected source, but no selection timestamp or call result; lines 201–208 require confirming successful calls and disappearance of 503s. Selection precedes proxy completion (`internal/edge/replicaconsole.go:97–100`), and the proxy can return 502 (`84–86`). The heartbeat/API/CLI projection references are correct. However, §10 contains no projection or rendering tests, and §8 specifies copy review without the preceding UX pass required by `AGENTS.md:400–426`.

   **Failure scenario:** Status reports `socket` after a failed dial, or carries an old selection through newer heartbeats. The operator cannot establish the required fresh, successful socket call from the promised display.

   **Fix:** Include observation times and a bounded last-call result, distinguish “not observed” from success, and specify how rollout generates or waits for a fresh box call. Add heartbeat-to-API-to-CLI tests and the UX pass before copy review.

   **Fault family:** Rollout success cannot be verified through the supported operator interface.

The edge sandbox is compatible with this connection: `AF_UNIX` is allowed, systemd explicitly permits socket communication through read-only paths, and the cited `sb_permission` claim is correct. [systemd.exec](https://www.freedesktop.org/software/systemd/man/latest/systemd.exec.html#ProtectSystem=), [Linux `fs/namei.c`](https://raw.githubusercontent.com/torvalds/linux/master/fs/namei.c) The fleet handlers authenticate through headers and registry state, without requiring a TCP peer address. The guard’s drop-in changes only `ExecStart`; the stated census package scope is correct.

**Stopping rule:** Finding 1 repeats R1 P1-1’s invariant across two rounds. Under `AGENTS.md:54`, the next step needs Paul’s choice: refuse conflicting installations before enabling the source, cut automatic socket selection, or enforce exclusive namespace ownership centrally with a guard test. I recommend the third option, including refusal of existing conflicts.

**NOT READY**