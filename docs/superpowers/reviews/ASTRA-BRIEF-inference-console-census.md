# Review brief: census proposal, inference gateway console (plan 4), round 1 of 3

Repo carlos/platform, branch `inference-gateway-build`, commit 972afab4369465e2b242ecf7d8be997d12864eb2.
Under review: the census card `docs/superpowers/notes/census-proposal-inference-console.md`, its
claims `docs/superpowers/notes/census-claims-inference-console.tsv`, its overlay
`internal/provision/testdata/plan14-root-reads-inference-console.tsv` and chain lines, the
record-write census layer `internal/provision/inference_console_census_test.go`, and the
claim-authority fixture change (`internal/console/testdata/claim-authority-sites.txt` and its note in
`internal/console/claim_authority_census_test.go`). The branch diff against main is
`git diff 583fac44fb7ef7674d6fd27270c7a3b9c430e1b4..972afab4369465e2b242ecf7d8be997d12864eb2` (the merge base with the amadan.net `origin/main`). The previous census on this
branch, inference-box, was reviewed READY at 09365a4a8 (`docs/superpowers/reviews/ASTRA-FINDINGS-inference-box-census-R1.md`);
for the re-pinned envelopes `internal/host`, `internal/host/units`, `internal/inference` and
`internal/inferencebox`, the new change is `git diff 09365a4a8..972afab4369465e2b242ecf7d8be997d12864eb2 -- <dir>`.
Authority: AGENTS.md "The census: the reviewer decides" (read it whole). Context, not
authority: the spec `docs/superpowers/specs/2026-09-21-platform-inference-design.md` (revision 8)
and plan `docs/superpowers/plans/2026-11-30-inference-plan-4-console.md`. Judge the census
against the code.

You are an independent census reviewer (the author is a Claude model). Read the card, then the
diff for every unit and envelope it lists, and give a verdict for each, citing the lines you read.

Reject a unit (as a finding the author fixes) if the change lets root open, run, query or follow
anything it did not before from a path or input a tenant, an app or a box agent can create, write
or name; if it weakens a check, refusal, validation, argument or environment root relies on; if a
new disposition is wrong for the unit's reads; if a removed or left unit moved rather than went;
or if the diff cannot settle any of these. Otherwise approve it.

## Context you will need

- Plan 4 adds the console side of the inference gateway: six console tables, a fenced publisher
  that signs the authority object (`control/inference/authority.json`) under the policy writer
  lease, `authority recover`, operator and customer doors, and CLI verbs in the root package
  (`inference_*.go`) that call those doors over HTTPS. `internal/console` and `cmd/console` are
  out of the root-read census's scope; the console's bucket writes are in the record-write census.
- Root's side: the agent's config pass (`internal/appconfig`) now records the CARLOS_INFERENCE
  identity in the config-ack: one `inferenceIdentityFromVar` call in each of `renderHeld`,
  `finishHost` and `syncExecHostClaimed`, beside the existing `relaySuffixesFromRelayVar` call.
  The ack schema goes to 2. Check that the key never reaches the ack or a log line.
- Plan 3's fix wave after the box census: `PartOf=` on the replicator and `Wants=` on the gateway,
  plus code in `internal/inference` and `internal/inferencebox` that runs as carlos-inference.
- `apimode_limit.go`: `doLimit` is the old body of `getJSONHeaderLimit` split out so the new
  `postJSONLimit` can share it.
- The merge of main moved main's three overlays (stage-spool-1582, instance-senders-1,
  canary-retire-cli-1634) before inference-box in the chain, and re-sealed the inference-box line
  (a7aa484 to 06f304a) with its overlay unchanged. Check that this is purely mechanical.

## What to check

1. **Root reach.** Every path by which root runs new or changed code: the config pass, apply and
   rollback, PID 1's reading of the two changed unit files. For each, what it opens, runs, queries
   or follows, and who can write that input. In particular, `inferenceIdentityFromVar`: its input
   is the app's manifest var, which the app's members can set. Can any value make root do anything
   but decode, compare and store the identity string in the ack? Does any error quote the value?
2. **Unit files.** Confirm the two unit changes add only `PartOf=`/`Wants=` and comments.
3. **New and quiet dispositions.** `doLimit` (file:ReadAll is io.ReadAll on the HTTP body),
   `inferenceIdentityFromVar` (file:Open is appconfig.Open, the sealed-box decrypt), and
   `getJSONHeaderLimit` retired as quiet. Confirm or refute each.
4. **Envelopes.** For each of the six re-pinned envelopes, read the changed functions and what
   they reach.
5. **9B8.** Is the publisher's Put correctly `nonrecord`? Are the routeDecls and linkedPolicies
   re-digests still `key-site / lit:instances,lit:sidecars` with no record write added?
6. **Claim-authority fixture.** Is `authority.Open` correctly reviewed as a signature check, not a
   store open? Is `claimVersionedReader` the old serve body unchanged?

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for another round.

A P1 states its failure scenario and the evidence (file:line). Do not raise a P2 to P1 to keep
the review open.

## Output

First, one line per unit (changed, new, quiet) and one per envelope: APPROVE or REJECT, with the
lines read. Then the findings, ranked P1, P2, P3. Each gives the unit, the problem, the evidence
(file:line, verified), the failure scenario, a concrete fix, and the fault family. End with exactly
one verdict:

- **READY**: no P1 and no P2. Every unit and envelope approved.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another round.
- **NOT READY**: one or more P1s, listed.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of your own. Do not run
the full test suites. Leave GOCACHE unset.
