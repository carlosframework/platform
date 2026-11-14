# G6 slice 1: capacity of the flagship US HA group (design, rev 3, 2026-11-11)

Rev 3 (not reviewed; the two-round budget is spent) answers Astra round 2 (`CODEX-FINDINGS-G6-R2.md`): overlap is counted per app at its swap concurrency, and pool apps are held to concurrency 1 (G6-2.6); `xlarge` and the mixed-size arithmetic are corrected (G6-2.7).

Rev 2 answers Astra round 1 (`docs/superpowers/reviews/CODEX-FINDINGS-G6-R1.md`): the launch template version pin and observation in §6 (G6-1.6), a drained rollback (G6-1.7), and the promote overlap counted in §3 and §5 (G6-1.10).

Design only. Paul approves before any apply. Parent: region HA spec
`2026-10-26-region-ha-without-claims-design.md` (cited **RHA §n**), the roll
verb spec `2026-11-09-group-roll-verb-design.md` (**verb §n**), and Fable 5.2's
G6 recommendation (`~/.cache/region-ha-next/fable52-g5g6/out.md` §3, approved by
Paul 2026-11-11: "capacity spend per recommendation").

## 1. The question

The first customer app goes into pool `ha` on the flagship US group
(`carlos-flagship-us-ha`). During a member replace (verb `replace`, RHA §25)
the member being replaced is drained and terminated before its replacement
serves, so with two members **one member carries the whole pool**. The same
holds after an unplanned death until the group replaces the member. What
size must a member be, what does it cost, and how is a change applied?

## 2. What the flagship shows now (read-only, profile keymail, 2026-11-11 ~17:15Z)

| Item | Value | Source |
|---|---|---|
| Group | 2/2/2, LT 10, both `t4g.small`, InService, Healthy | `describe-auto-scaling-groups` |
| Member memory | `mem_total_mib` 1858; free 1459 and 1479 MiB with nothing awake (about 390 MiB baseline) | `control/edges/g-*.json` headroom |
| Member memory under the G5 probe (canaries awake) | daily minimum `MemAvailablePercent` 61.7% and 75.1%, so the canaries take about 300 MiB at most | `Carlos/Host MemAvailablePercent`, 3 days |
| Member CPU | hourly average 1.5-1.8%, hourly maximum 18.7-22.4%; credit mode `unlimited`; credit balance near 0 (new members start with none) | `AWS/EC2 CPUUtilization`, `CPUCreditBalance`, 3 days |
| Disk | 20 GiB gp3; 17.4 GiB free | LT 10, edges files |
| Pool `ha` hosts | 4, all account `bab`: `g3r-ha`, `heldwitness`, `held-1`, `held-2` (the G3/G5 canaries) | member edges files |
| adi-knitting (fixed, not in the pool) | `t4g.small`, 59 awake, memory available falling 75% to 70% (daily average) over a week | edges file, CloudWatch |

Per-instance memory ceilings are the cgroup sizes (`internal/cgroup/sizes.go:18-20`):
`small` 256 MiB, `standard` 512 MiB (the default, `cgroup.go:105`), `large` 1 GiB,
`xlarge` 2 GiB (`sizes.go:21`).
`memory.max` equals `MemorySwapMax`, so an instance never exceeds its size.

## 3. The rule

Usable memory on a member = `mem_total` − baseline (390 MiB) − the eligibility
floor (15% of `mem_total`, RHA §6.3, `policy.go`). Wakes are never refused
for headroom (RHA §11), so exceeding it is not a refusal: it is OOM risk on
the survivor while it carries everything. So:

> **One member's usable memory ≥ the canaries' 300 MiB + the sum of the
> sizes of every pool instance that may be awake at once.**

Counting sizes, not observed use, is deliberate: the first app's real
footprint is unknown, and a replace is exactly when every instance lands on
one box.

| Member type | `mem_total` (est.) | Usable | Fits besides the canaries |
|---|---|---|---|
| t4g.small (now) | 1858 MiB | ~1190 MiB | one `standard` app without an overlap (812); **not** with one (1324) |
| t4g.medium | ~3800 MiB | ~2840 MiB | with each app's overlap: one `large` (2348), or two `standard` (2348); **not** one `xlarge` (4396) |
| t4g.large | ~7750 MiB | ~6200 MiB | with each app's overlap: one `xlarge` (4396), or two `large` (4396), or five `standard` (5420) |

**Promote overlap.** A promote can run an old and a new generation of the
same app at once, each under its own memory limit
(`internal/instancectl/gen.go:75-80`). Rollouts are scheduled per app, not
globally (`internal/rollout/policy.go:14-15`), and an app's `SwapConcurrency`
(`policy.go:42-43`, `scheduler.go:61-75`, settable above 1 through
`internal/console/apiswap.go:67-76`) lets several of its instances swap at
once. So the sum counts, for every pool app, **its instances' sizes times
(1 + its swap concurrency)**, assuming every app promotes at once while one
member serves. To keep that bounded, the swap door refuses a concurrency above
1 for an app whose row carries a born-HA pool (pool path §3.1), with the
operator text going through copy review. The figures in the table use
concurrency 1: each app counts twice.

The medium and large `mem_total` values are estimated at the small's ratio
(91% of nominal); the first medium member's edges file gives the real number,
and the card records it.

CPU is not the constraint today: all three types have 2 vCPU, and t4g.small
and t4g.medium earn the same 24 credits an hour (t4g.large 36). In unlimited
mode a CPU-heavy app costs surplus credits ($0.04 per vCPU-hour) rather than
throttling. If the first app is CPU-bound, revisit with `m7g` or `t4g.large`.

## 4. Cost (us-east-1 on-demand, AWS Price List API, 730 h/month)

| Shape | Instances | EBS (20 GiB gp3 at $0.08) | Per month | Change from now |
|---|---|---|---|---|
| 2 × t4g.small (now) | $24.53 | $3.20 | **$27.73** | — |
| 3 × t4g.small | $36.79 | $4.80 | $41.59 | +$13.86 |
| **2 × t4g.medium** | $49.06 | $3.20 | **$52.26** | **+$24.53** |
| 2 × t4g.large | $98.11 | $3.20 | $101.31 | +$73.58 |

The NLB, alarms and SNS are unchanged by any of these.

A third small member does not help the rule in §3: it adds redundancy (two
members serve during a replace) but not the memory one member has after an
unplanned death during a replace, or in any one-member moment.

## 5. Recommendation

**2 × t4g.medium (+$24.53 a month), applied before the first app is created.**

- It carries the canaries plus a first app of one `large` instance, or two
  `standard`, each with its promote overlap (`300 + 2 × 1024 = 2348 ≤ 2840`).
  That covers every first app up to `large`. An `xlarge` first app needs
  t4g.large (`300 + 2 × 2048 = 4396`); the card then applies with that type
  instead, at $101.31 a month.
- The trigger for the next step is written down now: when the §3 sum for the
  pool passes the medium's 2840 MiB (with every app counted twice), the next resize is due (t4g.large, or a
  third member if the extra redundancy is wanted then).

If Paul prefers to spend nothing yet: 2 × t4g.small fits a single `standard`
first app without a promote overlap (§3: `300 + 512 = 812`; with an overlap
`1324 > 1190`), and the card applies once a second app, a `large` app, or a
promote while one member serves is in prospect. The cost of being wrong is OOM on the
survivor during a replace, which is the moment G6 exists to make safe, so this
is not the recommendation.

## 6. How it is applied (a resize = add a member)

The module sets `min = max = desired = box_count` (`infra/modules/region-host/group.tf:241-243`).
`instance_type` feeds the launch template resource (`group.tf:196`), but the
group launches the version pinned by `group_launch_template_version`
(`group.tf:252-255`, `variables.tf:408`), so a type change only takes effect
with a re-pin. The verb's preflight refuses unless the operator's provider
observation matches the pinned template exactly (`internal/grouproll/engine.go:852-856`,
`:927-932`), and an observation needs a member on that template (G5 lesson:
"after a re-pin the verb can't run until a member exists on the new LT").
Running members never change type in place. Per Paul's G5 ruling, a resize
adds a member first, so at least two members serve at every step:

| Step | Who | What | Expected counts / result |
|---|---|---|---|
| 0 | release agent | If the group's pinned version and the observation differ (every G5 roll needed this), pin back first. | 0/1/0, standing approval |
| 1 | carloku-infrastructure PR, targeted | `instance_type = "t4g.medium"` (the template resource gains version N+1), `group_launch_template_version = N+1`, `box_count = 3`. **First-of-kind apply: needs a GO.** | 0/2/0 (template, group); the group launches one member from N+1; the two small members are untouched |
| 2 | operator | Check the new member's type is t4g.medium (`describe-auto-scaling-groups`), wait for the lifecycle hook and its edges file, record `mem_total_mib`. Then `carlos system group probe start` against it and write the observation for template N+1. | 3 members serving; observation matches N+1 |
| 3 | verb | `carlos system group replace --member <small A>`: drained; the replacement launches from N+1. Check its type. | holds ≤ 10 s, 0 non-2xx (G5 bar) |
| 4 | verb | `carlos system group remove --member <small B>`: drained scale-in; the runbook's rule (at least two members remain) holds. | holds ≤ 10 s, 0 non-2xx; 2 medium members |
| 5 | carloku-infrastructure PR | `box_count = 2` to match the live group (runbook: set `box_count` after `remove`). | 0/1/0, no instance change, standing approval |

The capacity alarm fires once per launch until the damping pin (4fe12300,
v0.34.46) reaches the flagship; that is expected noise, not a finding.

Steps 1 to 5 run in one flagship window under the #421 lock, with the G5
probe running against the canaries. The exit test: **one medium member
carries the canaries plus a `large` heldwitness load and one promote of it
through step 4's remove, the capacity alarm is quiet after the last launch,
and the probe shows 0 non-2xx.**

**Rollback** never lowers `box_count` while a member is undrained, because
an apply that lowers desired starts an undrained scale-in.
- Before step 3: pin back to version N (0/1/0; the template resource keeps
  N+1, unused), write the observation for N, then `remove` the medium member
  through the verb (three members, so two remain), then `box_count = 2`.
- After step 3: roll forward.

## 7. Provider boundary

Instance types, launch templates, Auto Scaling sizes and EC2 prices are the
AWS adapter (RHA §12, `infra/modules/region-host`). The rule in §3 is
provider-neutral: a self-hosted fleet sizes each box so that one box carries
its pool's instance sizes above the 15% floor. A deployment without AWS adds
or retires boxes by hand and runs the verb's provider-neutral phases (verb §5.4).

## 8. Open for Paul

1. 2 × t4g.medium now (recommended), or stay on 2 × t4g.small until the first
   app's size is known.

## 9. Applied (2026-11-14)

Window under the #421 flagship lock 06:17Z to 07:15Z, GO from 8a3d302, release S351 (v0.35.1).

| Step | Result |
|---|---|
| 1 | carloku-infrastructure #54 merged 04d9b41: `t4g.medium`, launch template 14 to 15, `box_count` 3. Plan 0/2/0 on the branch and on merged main; applied 06:18Z. |
| 2 | New member i-0041c51f76f8f1c2e is `t4g.medium`. `mem_total_mib` **3847** (the smalls report 1858; the section 3 estimate holds). `probe start` passed (no return hook); LT 15 observation placed. |
| 3 | `replace` i-0772648f: hold 0 ms, 0 hosts moved, 1,359/1,359 probe requests 200. Replacement i-02c02583adbf8dd85 is `t4g.medium`. The replacement woke idle `heldwitness` at start-up and wrote an unclean, never-replicated marker (txid 0, nothing else written); ruled harmless by 8a3d302 on the bucket evidence, follow-up #1011. |
| 4 | `remove` i-0fce1542 (the holder): hold 3,117 ms, 3 hosts moved, every release marker clean, 1,224/1,224 200. |
| 5 | carloku-infrastructure #57 merged 566ad90: `box_count` 2. Plan 0/1/0 (`max_size` only); applied 07:13Z. |

End state: 2/2/2 on LT 15, two `t4g.medium` members, LT 15 observation in place. Probe on one NLB address for the whole window: 10,315 requests, 0 non-2xx, 0 timeouts, 0 SSE gaps, 6,876 writes acknowledged and 0 missing. No alarm changed state; the capacity alarm did not fire.

**Owed:** the section 6 exit test's `large` heldwitness load, left until the first app's size is known (8a3d302, 2026-11-14).
