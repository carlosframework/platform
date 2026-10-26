# Census approval: rootfs-root-image

Ruling `census-ruling-rootfs-root-image`. Every change below keeps the disposition it already has, so it needs an approval, not a decision.

| unit | change | read sites | what changed |
|---|---|---|---|
| `internal/instanceexec/probe_rootfs.go` `rootIsImage` | body | unchanged (1) | body only: the same one read (Lstat of the probe marker); the mountinfo verdict now judges the root mount by its device (MAJ:MIN must be the loop major 7, which parseMountinfo now parses and refuses when malformed), squashfs and per-mount ro, and accepts only the sources /dev/loopN or /proc/self/fd/N (systemd 257 mounts RootImage= through the loop fd) where it took any /dev/loop prefix; a device-mapper root is refused; no read added, nothing a tenant names is opened |

Envelopes re-pinned: `internal/instanceexec`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Escalate if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. An escalation goes to the census owner as a decision.

Recorded dispositions, which each change must still satisfy:

- `internal/instanceexec/probe_rootfs.go` `rootIsImage`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-rootfs-apps-2;identity=the rootfs probe (/opt/carlos/carlos instance-probe --rootfs, carlos-instance-rootfs-probe.service, started by instance control; user carlos inside the probe image's namespace; no tenant code runs there);basis=root-input (J4): new (rootfs Plan 2 Task 7): the root-image line: the mount at / is a squashfs on a loop device, and Lstat of the marker root wrote into the probe image is a regular file; no root process runs it; decides nothing for root

Seal: `c6a920b27d3206e85ac923b308bdf287931954776681732937f7445dd88ec11b` → `eedd10a4727f2a562495cfd8ed7cffe23c568658858198ec7c8309b5f202ab5a`.

Overlay: `internal/provision/testdata/plan14-root-reads-rootfs-root-image.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
