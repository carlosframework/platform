# Review brief: egress allows by DNS name (#1732), design + branch + census, round 1 of 3

Repo carlos/platform, branch `egress-dns-1732`, commit a026c2683910ff133563a6d83864cf6021060b2f (the brief's own commit; code at f7ac3f6b9).
Under review: the design `docs/superpowers/specs/2026-12-12-egress-names-design.md`,
the diff `origin/main...egress-dns-1732` (fetch from the amadan.net remote), and
the census card `docs/superpowers/notes/census-proposal-egress-dns-1732.md`.
Authorities (merged on main): `internal/egressaddr` (the rules for an allow),
`internal/instancectl/egress.go` (root's asserter and its header notes),
`internal/host/egress_source.go`, `internal/host/egress_nudge.go`,
`internal/provision/apppolicy_reconcile.go`, `internal/console/egressfleet.go`,
AGENTS.md ("The census: the reviewer decides", "Stopping rules", "Writing Go here").

You are an independent reviewer. Read the design, then the code it names, and
check every claim against that code. One review covers all three: the design,
the code, and a census verdict per unit and envelope on the card.

## Fixed: do not re-argue

- Resolution happens in the agent, never in root (keeps root from querying
  anything an agent can name). Names travel in the existing egress_allow
  column as `<name>=<addr>,...` tokens; no registry schema change.
- No ports (systemd IPAddressAllow is addresses only). 8 entries per app,
  names included. EgressNamesFloor v0.58.0 (may be renumbered at release).
- User-facing wording is under separate copy review; do not review prose.

## What to check

1. **Root trust boundary.** `EgressAsserter.desired` with name tokens: can a
   token make root write anything an address entry could not (a range, a
   refused class, the box's own address, more than the caps)? Does the
   existing "more than 8 address entries closes all" rule still hold exactly?
   Is anything root reads or runs new? Census: does any unit or envelope on
   the card let root open, run, query or follow anything new from agent- or
   tenant-namable input, or weaken a check root relies on?
2. **Fleet-address property** (an allow may never open a box of this fleet,
   console egressfleet.go ruling 8). The console cannot check a name's
   addresses, so the agent checks them (`egressNames.readFleet`,
   `fleetCheck`). Is that equivalent enough? The fail-open on
   `release.ErrRefused` mirrors the console's `not_checked` boxes: acceptable?
3. **Two writers of one column.** The converge (SetPolicy via
   `policyPass.forRow` + `egressaddr.MergeNameAddrs`) and the names loop
   (`SetEgressAllowIf` CAS). Any lost update, fight, or a token surviving a
   revoke / tenant change / expiry / demo? Does `MergeNameAddrs` ever carry a
   previous tenant's addresses somewhere they should not go?
4. **Failure semantics.** Last good kept on every failure, linger 5 min,
   pending after restart keeps the row. Any path where a lookup failure or an
   empty/refused answer closes an address or empties a slice (which can
   restart units, see `restartRunning`)? Any path where stale addresses are
   kept forever when they should not be?
5. **Wire compatibility and roll.** Additive `egress_names` on the signed
   policy (older box decodes it away); older root reading a token; older
   console re-signing. Is the design's roll section right? Anything an older
   box or console does that fails closed on more than names?
6. **The DNS client** (`internal/egressname/lookup.go`): reply validation (ID,
   question, response bit), CNAME chain, TTL, truncation, deadlines; anything
   that could hang the agent's loop or be spoofed more easily than the system
   resolver.
7. **Propagation to running copies**: the change reaches root through the
   egress nudge (SnapshotFingerprint) and Assert's nudge of running units.
   Confirm nothing in the path is skipped for name-only rows.
8. Tests: do they cover a resolution change, a failure, many names, and the
   root caps? Anything important untested?

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work.
  Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review. (The
  census, and review of any newly changed security, root, termination
  or production-storage behaviour, still check the fix; see AGENTS.md,
  "Stopping rules".)
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for
  another round.

A P1 states its failure scenario and the evidence (file:line). Do not
raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives the section or task, the problem,
the evidence (file:line, verified), the failure scenario, a concrete
fix and the invariant or trust boundary it breaks (that is its fault
family). Then the census: one line per unit and per re-pinned envelope on
the card, approve or reject, citing the lines read. End with exactly one
verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another
  round.
- **NOT READY**: one or more P1s, listed.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites (targeted `go test -run` on the
touched packages is fine).
