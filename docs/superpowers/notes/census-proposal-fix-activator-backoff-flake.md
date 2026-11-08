# Census approval: fix-activator-backoff-flake

Ruling `census-ruling-fix-activator-backoff-flake`. The independent reviewer approves or rejects every change below, 0 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `internal/activator/claimwake.go` `Service.startAdmitted` | body | unchanged (10) | value-identical: the backoff wait between starts gets its timer from package var claimBackoffTimer (production: time.NewTimer(d), returning timer.C and timer.Stop) instead of calling time.NewTimer inline; same claimStartBackoff << attempt duration (1, 2, 4, 8 s), same select on waitCtx.Done() (stop timer, cancelWait, return) or the timer firing (cancelWait); var replaced only by tests; no read, path or root decision added |

Envelopes re-pinned: `internal/activator`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Recorded dispositions, which each change must still satisfy:

- `internal/activator/claimwake.go` `Service.startAdmitted`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=J1,J4;basis=route-and-input;rev3=census-ruling-ci-speed-activator;identity=the agent (/opt/carlos/carlos agent, carlos-edge.service, user carlos);basis=value-identical: the start backoff time.Second << attempt reads package var claimStartBackoff (1 s, changed only by tests) << attempt; the same 1, 2, 4, 8 s waits; read sites and offsets unchanged; no root decision;rev3=census-ruling-edge-held-streams;basis=the agent (/opt/carlos/carlos agent, carlos-edge.service, user carlos): the one call p.bindProducer(producer) becomes a.bindClaimProducer(e, p, producer), which adds a pre-stop step (refuseHeldLegsOn: under a.mu mark the process as taking no held leg and cancel its entry's legs) before the producer cleanup's first Stop. Cancel funcs and an atomic flag only; no read added.

Seal: `e820ef22ac677cd49aa9ca3f70d6bca9dea061bce3184ca86f0a3fc98f8de0eb` → `feba66806ddfcbdfaf369d72413bb18e75162263b6f82f117fccf1b75497986a`.

Overlay: `internal/provision/testdata/plan14-root-reads-fix-activator-backoff-flake.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
