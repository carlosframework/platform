# Review brief: s3-polling-5 census card, round 1 of 3

Repo carlos/platform, branch `s3-polling-5`, commit 52236aa975c34fee0fe4a7db4573263031a77f81.
Under review: the census card `docs/superpowers/notes/census-proposal-s3-polling-5.md` and the overlay
`testdata/plan14-root-reads-s3-polling-5.tsv`, against the diff `afb3390c6..52236aa975c34fee0fe4a7db4573263031a77f81` for the files the card names.
Authority: AGENTS.md "The census: the reviewer decides".

You are the census reviewer (other model family than the author). For every unit and envelope on the card,
give approve or reject, citing the diff lines you read. Reject, as a finding the author fixes, if the change
lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box
agent can create, write or name; if it weakens a check, refusal, validation, argument or environment root relies
on; if a new disposition is wrong for the unit's reads; if a removed or left unit moved rather than went; or if
the diff cannot settle any of these. The author flags one item for you: syncExecHostClaimed's new Lstat targets a
path inside the tenant-owned instance directory for a nested row (reads no content; decides only whether a removal
confirms first).

## Output
A table: unit/envelope | class | verdict | evidence. Then findings (if any) as P1/P2/P3 with file:line. End with
exactly one verdict: **APPROVED**, **APPROVED AFTER FIXES**, or **REJECTED** (findings listed).

Do not edit files. Do not spawn subagents.
