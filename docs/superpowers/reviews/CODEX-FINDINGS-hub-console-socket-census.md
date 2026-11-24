Reviewed `79075f0..d477bee8492a40222553a6b22abd552db6ee1bed`, including the card, overlay and fixed spec dispositions. All 15 listed units and six envelopes are approved.

Line references below are to the reviewed tip. The checkout differs from it only by the added census brief.

| Unit or envelope | Verdict | Lines read | Reason |
|---|---|---|---|
| `ValidCapabilities` | Approve | `internal/caps/caps.go:97–111, 365–374` | Preserves existing reservations and adds the `carlos-` refusal. Existing authority disposition remains appropriate. |
| `Edge.ServeHTTP` | Approve | `internal/edge/edge.go:2253–2270`; `internal/consolefleet/consolefleet.go:117–127` | Shared `BoxDoor` preserves the previous method, path and escaping checks. |
| `runAdoptUnderRootRelease` | Approve | `internal/host/agent.go:6179–6200`; `internal/host/consolefleet.go:389–394` | Adds the fixed console step after named-unit processing; retains existing authority and failure handling. |
| `runAgent` | Approve | `internal/host/agent.go:1375–1390` | Publishes the existing edge pointer for reporting; no new direct read or authority. |
| `statusLoop` | Approve | `internal/host/agent.go:5317–5330`; `internal/host/consolefleet.go:415–465` | Agent-side reporting reads root’s public record and edge state. Nothing consumes this projection as root authority. |
| `CollectBox` | Approve | `internal/status/snapshot.go:1345–1354, 1408–1416` | Copies the supplied private metrics block; existing read disposition is unchanged. |
| `RuntimeDirClaimant` | Approve | `internal/caps/converge.go:673–682, 813–849`; `internal/host/consolefleet.go:325` | Production caller supplies the fixed systemd directory. Reads the existing generated drop-in shape; errors refuse exclusivity. `scanClaims` is unchanged. Accepted-legacy disposition is appropriate. |
| `Edge.routeReplicaConsole` | Approve | `internal/edge/replicaconsole.go:353–403` | Moved route reads are explicitly inventoried here. Socket selection uses root’s record, while the retained scan now excludes every socket route. |
| `consoleFleetSource.ready` | Approve | `internal/edge/replicaconsole.go:242–274` | Agent checks the fixed directory’s type, permissions and recorded owner, then socket type. No root read of an app-selected path. |
| `readConsoleFleetRecordIn` | Approve | `internal/edge/replicaconsole.go:207–235`; `internal/rootstate/file_linux.go:12–32, 137–146` | Trusted ancestor walk, exact public-file checks, bounded decoding and pending-marker refusal protect the record. |
| `productionConsoleFleetStep` | Approve | `internal/host/consolefleet.go:275–348`; `internal/rootstate/state_linux.go:24–145` | Fixed unit query and fixed paths; trusted root store protects marker and record. No tenant-selected command, argument or destination. Accepted-legacy accurately records these new reads. |
| `readConsoleFleetDropInAt` | Approve | `internal/host/consolefleet.go:350–385`; `internal/rootstate/file_linux.go:38–65` | Validates the directory chain before reading. Untrusted entries supply no bytes; replacement occurs at the fixed root-owned destination. |
| `readConsoleFleetRecordForStatus` | Approve | `internal/host/consolefleet.go:423–440` | Trusted public-store read by the agent, for reporting only. |
| `dirOwner` | Approve | `internal/host/consolefleet_owner_unix.go:13–31`; `internal/host/consolefleet.go:333` | Metadata-only `Lstat` of the fixed runtime directory; rejects symlinks, unsafe permissions and unavailable ownership. |
| `Edge.serveReplicaConsole` — quiet | Approve | `internal/edge/replicaconsole.go:335–339, 353–403` | Now a reporting wrapper with no direct census reads. The moved reads remain covered by the new `routeReplicaConsole` row; they have not disappeared from the inventory. |
| Envelope `.` | Approve | `system.go:351–358, 631–731` | Changes decode and display console status; no new privileged operation or input-derived filesystem access. |
| Envelope `internal/caps` | Approve | `caps.go:97–111, 365–374`; `converge.go:813–849`; `runtimedir_guard_test.go:25–293`; `runtimedir_reserved_test.go:15–99` | Namespace enforcement becomes stricter, the new claimant scan refuses read errors, and the guard covers additional rendering sites. |
| Envelope `internal/consolefleet` | Approve | `consolefleet.go:30–127` | Fixed shared names, bounded record decoder and unchanged door predicate. No external reads or execution. |
| Envelope `internal/edge` | Approve | `edge.go:119–134, 675–679, 2263–2270`; `replicaconsole.go:77–403`; `replicaconsole_peer_linux.go:15–33`; owner and non-Linux helpers | Every socket request uses a fresh connection and verifies peer UID before writing. Dial failure does not fall through to another destination; the route scan cannot bypass the peer check through a socket row. |
| Envelope `internal/host` | Approve | `consolefleet.go:47–465`; `consolefleet_owner_unix.go:13–31`; agent call sites above | Reviewed parser, reload recovery, exclusivity, persistence and reporting together. Root-console refusal, capability-claim refusal and directory checks implement the fixed dispositions. |
| Envelope `internal/status` | Approve | `snapshot.go:241–249, 425–445, 902–908, 1345–1354, 1408–1416` | Additive private reporting fields and value copying; no new authority or external read. |

The overlay’s existing authority classifications remain intact. Its eight new accepted-legacy rows describe the actual read boundaries, and its quiet retirement explicitly accounts for the relocated route reads.

**P1:** None.  
**P2:** None.  
**P3:** None within census scope.

This was a source review; I did not execute tests or independently recompute census fingerprints. No files were edited and no subagents were spawned.

**READY**