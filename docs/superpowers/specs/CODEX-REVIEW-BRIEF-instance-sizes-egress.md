# Review brief: instance sizes and egress allows (rev 1)

Review `docs/superpowers/specs/2026-10-21-instance-sizes-and-egress-design.md`
at the commit you are run on, against the code in this repository.

You are an independent second reader. The spec's §0 rulings are Paul's and
fixed: do not argue them. Report only mechanisms that fail to honour them,
or that fail the spec's own anti-goals (§2), against the real code.

Look hardest at:
- whether any path lets an app, a build, an instance or a non-operator reach
  an allow or a size (bucket writers of `apps/<sqid>/<app>/instances.json`
  and instance records, console doors, the agent-to-control-service calls);
- whether a per-host slice `IPAddressAllow=` really is confined to that
  host's units and combines with the resolver allow on
  `carlos-instances.slice` (internal/instancectl/hardening.go, the
  carlos-instance* templates, the claim unit's effective check in
  internal/host/claimunit_effective.go);
- start paths that would miss the allow or the size (run, gen, seed,
  sidecar, cmd, parent, claim launch, moves, layout migrate/revert);
- the address validation in §3.2 (anything that can still open loopback,
  link-local, metadata, the box's own or another fleet box's addresses);
- the size changes against internal/cgroup, parseRequest, ValidParentLimit,
  swap overlaps and the shrink rule in §4.4;
- anything the spec claims about the code that is false. Cite file:line.

Output: a numbered list of findings, each with severity (P1 blocks
building, P2 must fix in the spec, P3 worth fixing), the evidence with
file:line, and the smallest fix. Then one line: ACCEPT or REJECT
(reject if any P1). No preamble.

## Round 2 and later

The spec now carries a disposition table (§9) for the previous round's
findings (`CODEX-FINDINGS-instance-sizes-egress-R<n>.md`). First give one
line per previous finding: RESOLVED, PARTLY (say what is left) or NOT
RESOLVED, judged against the code. A declined finding with a stated reason
counts as resolved unless the reason is wrong on the facts. Then list only
NEW findings in the same format, and end with ACCEPT or REJECT.
