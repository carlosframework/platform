# Census approval: devbox-macos

Ruling `census-ruling-devbox-macos`. The independent reviewer approves or rejects every change below, 7 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `devbox_cli.go` `runDevboxServe` | body | unchanged (3) | devbox on macOS (#488): serve now parses flags; --env-file PATH loads the service user's own env file (loadDevboxEnvFile) before reading the same environment as before; with CARLOS_DEVBOX_LAUNCHD_SOCKET set it takes launchd's listening socket (launchd.Listeners, macOS only; elsewhere it refuses) and holds it to CARLOS_DEVBOX_LISTEN (edge.CheckDevboxListener) before making anything; the socket path comes from devboxSocketPath (CARLOS_DEVBOX_SOCKET, or the OS default). Runs as the unprivileged service user (carlos-devbox on Linux, _carlos-devbox on macOS), never root; no new read beyond the env file named on its own command line |

Envelopes re-pinned: `.`, `infra/devbox`, `internal/edge`, `internal/fileacl`, `internal/launchd`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Recorded dispositions, which each change must still satisfy:

- `devbox_cli.go` `runDevboxServe`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-devbox-mode;basis=new: carlos devbox serve, run by the carlos-devbox unit as the unprivileged carlos-devbox user, reads its config from the environment (CARLOS_DEVBOX_LISTEN, CARLOS_DEVBOX_DOMAIN, CARLOS_DATA_DIR, CARLOS_WILDCARD_DOMAINS, CARLOS_DEVBOX_SOCKET) and opens registry.db and links.json under its own StateDirectory. Not root

New dispositions, which census-propose wrote and the reviewer checks against the unit's reads and the diff:

- new `devbox_envfile.go:loadDevboxEnvFile`: reads +file:ReadAll, +file:Stat; written legacy, accepted-legacy, frozen
- new `devbox_envfile_unix.go:openDevboxEnvFile`: reads +file:OpenFile; written legacy, accepted-legacy, frozen
- new `infra/devbox/com.carlosframework.devbox.plist:external`: reads +file:external; written legacy, accepted-legacy, frozen
- new `internal/fileacl/fileacl_darwin_amd64.s:external`: reads +file:external; written legacy, accepted-legacy, frozen
- new `internal/fileacl/fileacl_darwin_arm64.s:external`: reads +file:external; written legacy, accepted-legacy, frozen
- new `internal/launchd/activate_darwin_amd64.s:external`: reads +file:external; written legacy, accepted-legacy, frozen
- new `internal/launchd/activate_darwin_arm64.s:external`: reads +file:external; written legacy, accepted-legacy, frozen

Seal: `c86929d08b9b2038fa103d1c7311ab2958e7100e92dc550d36daeb364affd029` → `67b54b219f990c3dcfe32c6ffb11a80a4ca3898aec060fe9f4450e21098af714`.

Overlay: `internal/provision/testdata/plan14-root-reads-devbox-macos.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
