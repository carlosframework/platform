# Review brief: census card for app-policy-propagation (#1357), round 1 of 3

Repo carlos/platform, branch `app-policy-propagation`, commit 330877d43508f8c0cfe45891e72b2ba9f4887aac.
Under review: the census card `docs/superpowers/notes/census-proposal-app-policy-propagation.md`,
its overlay `internal/provision/testdata/plan14-root-reads-app-policy-propagation.tsv`,
and the record-write census layer added in 330877d43, against the diff `baf94e4d1..330877d43508f8c0cfe45891e72b2ba9f4887aac`.
Authority: AGENTS.md "The census: the reviewer decides" and "Getting a change approved".

You are the independent census reviewer (Astra, other family than the Claude author). Give a verdict for every unit and every re-pinned envelope on the card (internal/host, internal/provision, internal/release), citing the lines you read. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; if a new disposition is wrong for the unit's reads; or if the diff cannot settle either. Otherwise approve.

Note: control/serial is an unsigned object the console writes and every box reads; it gains an opaque app_policy_rev token that only the agent's in-memory policy cache consumes (it can only make an existing signature-verified listing happen sooner).

## Output

One line per unit and per envelope: APPROVE or REJECT, with the lines read. Then findings, if any, ranked P1/P2/P3 with evidence. End with exactly one verdict: **APPROVED** or **REJECTED**.

Do not edit files. Do not spawn subagents. Do not run the full test suites.
