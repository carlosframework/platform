# Census approval: rootfs-image-cache

Ruling `census-ruling-rootfs-image-cache`. The independent reviewer approves or rejects every change below, 0 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `internal/host/bootstrap.go` `const tmpfilesConf` | body | unchanged (7) | two constant lines: "d /etc/systemd/system.conf.d 0755 root root -", and an f+ line that writes /etc/systemd/system.conf.d/50-carlos-loop.conf (root:root 0644) with [Manager] ManagerEnvironment=SYSTEMD_LOOP_DIRECT_IO=0. PID 1 reads that file at boot and on a daemon-reload, and passes the variable to its executor, which then sets RootImage= loop devices up without direct I/O. Both paths are under /etc/systemd, which only root can write, and the content is constant: no input, no path or name from a tenant, an app or an agent, no read added. |

Envelopes re-pinned: `internal/host`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Recorded dispositions, which each change must still satisfy:

- `internal/host/bootstrap.go` `const tmpfilesConf`: authority, task A,C,G,J4. Basis: root-input;kept=A,C,G;scope=protected-decision-only;rev3=census-ruling-platform-mail-submission;basis=Task 3: two constant lines, "d /run/carlos-mailer 0750 root carlos -" (the mailer's socket directory, beside /run/carlos-control and shaped like it) and "d /etc/carlos-mailer 0750 root carlos-mailer -" (the key directory, which uid carlos cannot traverse). Root creates two root-owned directories; no file inside either is created, owned or seeded (the key is the operator's, by hand). No input; no read added.;rev3=census-ruling-inference-box;basis=two constant lines, d /etc/carlos-inference 0750 root carlos-inference - (the vendor key's directory, root-owned, group carlos-inference, which uid carlos cannot traverse) and d /var/lib/carlos-inference 0700 carlos-inference carlos-inference - (the gateway's database directory, its own, not under /data). Root creates two directories; nothing inside either is created, owned or seeded by root (the key is the operator's, by hand; the database is the gateway's). No input; no read added;rev3=census-ruling-inference-console;basis=Merge of main (2026-12-08): main added the pusher's two d lines (/run/carlos-pusher 0750 root carlos, /etc/carlos-pusher 0750 root carlos-pusher); the merged constant keeps them and this branch's two inference d lines (/etc/carlos-inference 0750 root carlos-inference, /var/lib/carlos-inference 0700 carlos-inference) unchanged, as the inference-box census approved. Fixed literal paths; no new read.

Seal: `016422c649b2d1f88c76aca589d11593ed55314a12b1909b9571c84eb36a8904` → `016422c649b2d1f88c76aca589d11593ed55314a12b1909b9571c84eb36a8904`.

Overlay: `internal/provision/testdata/plan14-root-reads-rootfs-image-cache.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
