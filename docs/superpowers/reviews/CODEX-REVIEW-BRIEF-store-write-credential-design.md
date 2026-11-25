# Review brief: store write credential design, round 3 of 3

Repo carlos/platform, branch `store-write-credential`, at the commit named
in your prompt.
Under review: `docs/superpowers/specs/2026-11-25-store-write-credential-design.md`.
Authorities (all on main): `internal/objstore` (`aws.go` `storePolicyJSON`
and `EnsureUser`; `walk.go` grant, rotate, rotate-finish and converge
walks; `provisioner.go`; `objstore.go` the record),
`infra/modules/region-host/main.tf` (the store user boundary and
`host_store`, from "object storage provisioning"), `internal/mediaaws`
(the precedent for STS session policies), `internal/console/apistoreuploads.go`
(the precedent door and its locks), `internal/svcrole/svcrole.go`,
`.amadan/ci.d/30-minio-contract`, AGENTS.md ("Rules this repo has paid
for", the tagging lesson).

You are an independent reviewer. Read the design, then the code it names,
and check every claim against that code. This is a security gate on
production storage: a tenant must never get a credential that reaches
beyond its own store and the prefix it named, and nothing may fall back to
the store's full credential.

## Fixed: do not re-argue

- Paul asked for this on 2026-11-25: write-only, prefix-scoped, time-limited,
  provider-neutral, console door plus CLI verb, never a silent fallback.
- Never call AWS from the review.

## What to check

This is rev 3: option B, chosen by Paul on 2026-11-25. Each store that uses
write credentials gets a writer IAM user that never holds a lasting key;
the console mints with a single-use key on the writer. Paul's rulings,
fixed: option B; Service credentials may reach the doors; no refusal during
a rotation unless the design shows a reason.

1. The writer user (§2.1, §2.2): name derivation and uniqueness, path and
   boundary, creation order, teardown order. Can it ever hold a key the
   app or anyone outside the console sees? Can its policy reach anything
   outside its store's bucket, or any read, list, delete or bucket call?
2. Does option B really remove the round 1 and 2 family (retirement must
   retire derived sessions)? Is there any path left where a key that can
   call GetFederationToken outlives the console's control?
3. Write-then-validate (§2.3) for the writer's policy against the grant
   walk, the mint and the revoke, which do not share one lock. Can a stale
   write survive as the last one?
4. Revocation and clocks (§2.4) now that only the console mints. Is the
   closing of R2 2 sound?
5. The mint (§5): reaping the writer's keys before each mint, the detached
   delete, the retry. Is "no refusal during a rotation" right?
6. The 2,048-character fit, the boundary change and what it gives each
   principal (§7), and the claim that the console role needs nothing new.
7. Census and rollback (§9, §10): is anything an older console does unsafe
   rather than merely stale?

## Round 3 (the last)

Earlier rounds: round 1, `docs/superpowers/reviews/REVIEW-FINDINGS-store-write-credential-design-R1.md`
(NOT READY); round 2, `docs/superpowers/reviews/REVIEW-FINDINGS-store-write-credential-design-R2.md`
(NOT READY, two P1s in R1 2's family, which stopped the work under stopping
rule 2 until Paul chose option B).

First give one line per P1 and P2 from rounds 1 and 2: resolved, partly,
or not, or moot under option B. Carry every unresolved finding forward,
then add new findings. This is round 3 of 3: a NOT READY also says whether
the P1s share one cause, and whether refusing the case up front or cutting
part of the feature would remove them.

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

Findings ranked P1, P2, P3. Each gives the section, the problem, the
evidence (file:line, verified), the failure scenario, a concrete fix and
the invariant or trust boundary it breaks (that is its fault family). End
with exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another
  round.
- **NOT READY**: one or more P1s, listed.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites.
