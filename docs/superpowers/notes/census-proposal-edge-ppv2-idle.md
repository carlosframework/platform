# Census approval: edge-ppv2-idle

Ruling `census-ruling-edge-ppv2-idle`. The independent reviewer approves or rejects every change below, 1 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `internal/proxyproto/conn.go` `Conn.parse` | body | unchanged (1) | A trusted connection whose header read times out with no byte read, and sentAnything finds no byte either, closes and counts idle instead of timeout. Same close, same state (failed); no new read beyond sentAnything. Edge (uid carlos), not root. |

Envelopes re-pinned: `internal/edge`, `internal/host`, `internal/proxyproto`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Recorded dispositions, which each change must still satisfy:

- `internal/proxyproto/conn.go` `Conn.parse`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-edge-ppv2;basis=Edge (uid carlos), not root. Detects the signature, reads at most one header with ReadHeader (under the header deadline on a trusted peer), and resolves the connection's state (an untrusted peer: plain, or failed on a malformed header; a trusted one: proxied, no client or failed), consulting the barrier flag when it resolves. The scanner's +file:Command is the comparison h.Command != CommandProxy (the header's command nibble), not a process; no file, nothing run.

New dispositions, which census-propose wrote and the reviewer checks against the unit's reads and the diff:

- new `internal/proxyproto/peek_unix.go:queuedBytes`: reads +file:Read; written legacy, accepted-legacy, frozen

Seal: `c6d366dcf2211b714977b7a69180289555b362dfe5f36a5780af90b5ece82998` → `5d4a5eea79394145fdd59aa5eb87115cc1ee396e02e0ab4b21decd2b3a10e3b4`.

Overlay: `internal/provision/testdata/plan14-root-reads-edge-ppv2-idle.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
