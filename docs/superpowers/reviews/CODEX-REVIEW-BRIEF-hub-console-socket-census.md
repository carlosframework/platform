# Review brief: census for branch `console-addr-from-install`, round 1 of 3

Repo carlos/platform, branch `console-addr-from-install`, commit d477bee8492a40222553a6b22abd552db6ee1bed.
Under review: the census card `docs/superpowers/notes/census-proposal-console-addr-from-install.md`,
its overlay `internal/provision/testdata/plan14-root-reads-console-addr-from-install.tsv`,
and the diff `79075f0cae57a0e8354b3404ce1f6c044c78066f..d477bee8492a40222553a6b22abd552db6ee1bed` on the amadan.net remote (`origin`).
Authorities: AGENTS.md, "The census: the reviewer decides"; the spec
`docs/superpowers/specs/2026-11-24-hub-console-address-from-install-design.md`
(rev 3, decisions and dispositions in §12, §14, §15) and the plan
`docs/superpowers/plans/2026-11-24-hub-console-socket.md`, both on this
branch; the code on `main`.

You are the census reviewer, from the other model family than the author
(Claude). Read the card, then the diff, and give a verdict for every unit
and every re-pinned envelope the card lists, citing the lines you read.

## Fixed: do not re-argue

- The design and Paul's rulings in spec §12, §14 and §15, including his
  cuts of 2026-11-24 (reserve the `carlos-` runtime-directory prefix in
  `internal/caps`; check the console socket's listener with
  `SO_PEERCRED`; no root console; the kept route scan takes only loopback
  TCP console routes for its last release).
- The design and task reviews are closed (their findings files are in
  `docs/superpowers/specs`, `docs/superpowers/plans` and
  `docs/superpowers/reviews`). This is the census, not another design round.

## What to check (AGENTS.md's census rules)

Reject, as a finding, if the change:
1. lets root open, run, query or follow anything it did not before from a
   path or input a tenant, an app or a box agent can create, write or
   name (root's new reads: `systemctl show console.service`, the
   `/var/lib/carlos-console-fleet` store, `/run/carlos-console`, the
   capability drop-ins under `/etc/systemd/system`, root's own drop-in);
2. weakens a check, refusal, validation, argument or environment root
   relies on (`ValidCapabilities` now refuses more; `scanClaims` is
   unchanged);
3. gives a new unit a disposition that is wrong for its reads;
4. moves rather than removes a removed or left unit;
5. cannot be settled from the diff.
Otherwise approve. The edge (`internal/edge`) runs as the agent
(`carlos`), not root, but is in the root binary's scope.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work.
  Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Goes on a follow-up list.

A P1 states its failure scenario and the evidence (file:line).

## Output

A table: unit or envelope, verdict (approve or reject), the lines read,
the reason. Then findings ranked P1, P2, P3. End with exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another
  round.
- **NOT READY**: one or more P1s, listed.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites.
