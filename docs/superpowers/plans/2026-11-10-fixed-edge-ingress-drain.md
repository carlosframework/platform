# W6 ingress drain: implementation plan

Spec: `docs/superpowers/specs/2026-11-10-fixed-edge-ingress-drain-design.md` (rev 4). Not approved for build until Paul says so. Build with SDD: Opus implementers, Astra reviews each task, Astra and Fable review the branch (units, the socket, the verbs and IAM are on the security list). TDD throughout. Review rounds: at most three per review.

Branch `w6-ingress-drain` from `origin/main`. One amadan task per plan task. Local tests: changed packages with `-run`; CI runs the full suite.

## Task 1: the `ingress-drain` condition

- `internal/lbhealth`: `CondIngressDrain = "ingress-drain"`; `State.SetIngressDrain(bool)`; `Failing` lists it last. The zero value does not fail it.
- Tests: listed and ordered; nil state unchanged.

## Task 2: the target-health adapter

- `internal/ingresshealth` (new, provider-neutral interface): `Withdrawn(ctx, self) (Verdict, error)` over a list of target groups, returning per-group state and the count of other healthy targets.
- AWS adapter: `DescribeTargetHealth` per target group with no target filter, through the SDK client and credentials the agent already uses for EC2 reads (`ec2:DescribeInstances`, region HA §12.2); this box's entries by instance id and registered port; the count of other `healthy` targets from the same response. Only `unhealthy` and `unhealthy.draining` count as withdrawn; everything else, `draining` and `unused` included, does not. `DescribeTargetGroupAttributes` once per drain: termination off and draining interval >= 180 s, or `unverified: target group retention`.
- Config: `CARLOS_INGRESS_TARGET_GROUPS` (comma-separated ARNs; each must parse as an `elasticloadbalancing` target group ARN in the box's own account and region, or the drain is `not_armed` with the reason logged once at start).
- Tests: state mapping; parse refusals; a fake client.

## Task 3: the edge's drain calls

- `internal/edge`: `Edge.BeginIngressDrain()` sets `connDrain.draining` (Connection: close) without the barrier and without touching keep-alives' ownership by §25; refuses if §25's drain is on.
- `Edge.CloseIngress(ctx, wait)`: closes edge-held streams (`closeAllHeld`), then calls `Shutdown` on both servers with a `wait` context, then cancels and closes what is still running as `DrainConnections` does at its bound, and joins within `drainJoinBound`. Returns the counts.
- `DrainConnections` refuses while an ingress drain is on (the guard).
- The SIGTERM path (`edge.go:4976-4981`) is unchanged: `Shutdown` on an already-shut server returns at once. Confirm the serve goroutines' `ErrServerClosed` handling with a test.
- Tests: spec §9 "Edge, step 1 and step 3" and "Guard", with real `http.Server`s on loopback, HTTP/1 and HTTP/2 (TLS) clients.

## Task 4: the drain driver

- `internal/host/ingressdrain.go`: spec §4.1 arming and §4.2 steps with a clock seam. Fixed: poll 2 s, settle 10 s (states must hold through it), cap 90 s, connection wait 30 s, exit 3 minutes after step 3. One drain per process; join.
- The 3-minute exit: `log.Printf` then `os.Exit(1)` through a seam.
- Tests (fake clock, fake edge, fake adapter): spec §9 "Arming" and "The drain state machine".

## Task 5: the socket routes and serving it on fixed boxes

- `internal/host/hadrain_socket.go`: `POST /v1/ingress/drain` (bounded 140 s; the drain continues on the agent if the caller goes away, and a repeat joins it) and `GET /v1/ingress/status`.
- `internal/host/agent.go:1236-1243`: serve the socket when the ingress drain is armed too; mount the `/v1/drain/*` routes only on group members (404 otherwise).
- Tests: routes; 404 for group routes on a fixed box; the peer rule unchanged (existing SO_PEERCRED tests).

## Task 6: `carlos __ingress-drain` and the verbs

- Private entry point beside `__drain-call`, before CLI dispatch. Run by the unit as the agent's user: dials the socket, prints the report, exits 0 in every case (no socket, refused, 404, timeout, error answer), each with one line saying why.
- `systemapply.go`: `apply` and `rollback` ask for the drain through the existing drain-call child (pinned `/proc/self/exe`, privilege drop) after their refusals and preflight, before `quiesce` and the binary swap, and only when they will restart the edge. They print the report. A 404 or no socket is logged and the verb goes on.
- Tests: each exit path of `__ingress-drain`; the verbs' order and the no-drain cases with `systemapply`'s fakes.
- Transition test: a pre-W6 to W6 apply with a forced gate failure rolls back undrained and leaves the box serving (spec §5.3).

## Task 7: units

- New `internal/host/units/carlos-edge-drain.service` per spec §5.2; hardening copied from the edge, empty `CapabilityBoundingSet`, no `AmbientCapabilities`.
- `carlos-edge.service`: `Upholds=carlos-edge-drain.service`.
- Every tenant unit with `BindsTo=carlos-edge.service` (twelve today): `Before=carlos-edge-drain.service`.
- `systemapply.go`: install and enable the unit with the others; start it after `daemon-reload`. Check that rollback's unit diff removes a unit present only in the newer set, as for other added units.
- Check the systemd version on every AMI in use on dev and flagship (`Upholds=` needs 249); record it in the task report.
- Check the SSM command timeout of every caller of `carlos system apply` and `rollback`, including `region-group-roll.py`'s and the Go group verb's apply steps: each must allow 150 s more than today. Raise any that do not.
- Tests: the unit lint of spec §9; systemapply's install order.

## Task 8: tofu

- `infra/modules/region-host/ingress/main.tf`: the `target_health_state` block on `aws_lb_target_group.target` per spec §8.
- `infra/modules/region-host`: a fixed-mode variable naming the target groups the box is attached to; when set, the box role gains `elasticloadbalancing:DescribeTargetHealth` and the host-env parameters gain `CARLOS_INGRESS_TARGET_GROUPS`. Confirm against the AWS service authorization reference whether the action takes a resource ARN; use it if so, else `*`.
- `internal/hostenv`: add `CARLOS_INGRESS_TARGET_GROUPS` to the allowlist (`hostenv.go:74`, assembly at 223 and 419) with the ARN validation of Task 2; assembly and seed tests.
- The role statement carries both read actions.
- Card order (for 8a3d302's cards, recorded in the runbook): attributes and role first, checked with `describe-target-group-attributes`, then the host-env key.
- Committed module tests for both (OpenTofu 1.13.9, as for the operator-policy test).
- No live apply. Dev pinfra and flagship carloku-infrastructure applies are card steps for 8a3d302 after merge.

## Task 9: root runner

- `TestRootIngressDrainOrder` in the `TestRootHATerminateRelease` harness (`internal/host/haterminate_rootrunner_linux_test.go`), with a fake target-health adapter seam that turns `unhealthy` 10 s after the drain starts: spec §9 "Root runner" in full, including rollback from a W6 build to a pre-W6 build.

## Task 10: docs

- Region HA spec: pointers from §10 and §25.2 step 1 to this spec; §12.1's target group line gains the two attributes; §12.2 gains the fixed-box read right.
- Runbook "Restarting a fixed box": planned stops drain on their own; expect 30 to 60 s; the journal line to read; what `unverified` means; the 3-minute exit.

## Task 11: census

- `make census-card`; claims for every new or changed root-binary package and unit (`internal/lbhealth`, `internal/ingresshealth`, `internal/edge`, `internal/host`, `internal/hostenv`, the new and changed units); `make census-propose NAME=w6-ingress-drain CLAIMS=<file>`; independent review of the overlay against the final diff by Astra and Fable; verdict recorded on #280 with the tip, per AGENTS.md "The census: the reviewer decides".

## Witness (after a release Paul schedules)

Spec §10, by 8a3d302's card. Not part of the build.
