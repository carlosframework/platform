# Review brief: branch app-tls-cert, round 3 of 3 (security and census)

Repo carlos/platform, branch `app-tls-cert`, commit named in your prompt; the
diff is against its merge base with `origin/main`. Authorities: AGENTS.md (read
"The census" whole), the spec
`docs/superpowers/specs/2026-12-22-app-tls-cert-design.md`, the census card
`docs/superpowers/notes/census-proposal-app-tls-cert.md`.

The author is a Claude model (Opus). Paul chose a fresh Fable reviewer for this
round on 2026-12-22, because Astra declined the security half twice. Say so in
your verdict.

You are an independent reviewer. Read the code before the spec's claims about
it, and check every claim against the code.

## Fixed: do not re-argue

- Paul's ruling (2026-12-22, #2082): the app gets its own hostname's
  certificate and private key, in a folder only it can read, on an operator's
  grant as well as its own declaration.
- README and CLI wording is with Paul separately.

## What to check

1. Everything root does: tmpfiles, `makeTLSDir`, `Converge`, the drop-in's
   bind. Who can write each input (the registry is written by uid carlos), and
   can any of it make root create, chown, chmod or bind anything but
   `/etc/carlos/tls/<own host>`? Symlinks, races, host names, `%i`.
2. Everyone who can read a published key. Compare `/etc/carlos/tls` (0750
   root:carlos), the host folders and `tls.pem` (0444) with the `User=`,
   `Group=`, `SupplementaryGroups=` and hiding lines of every unit in
   `internal/host/units` and every template rendered elsewhere
   (`internal/host/claimunit_template.go`, `internal/instancectl`,
   `internal/execsandbox`), and exec children of the agent.
3. `domains.ExactHostCert` and what the ACME cache directory can hold: can a
   wildcard's key, an imported certificate, or a key shared with another name
   be published?
4. Whether a tenant can get a certificate it should not: whose word is the
   declaration, the grant, the host.
5. Revocation, route removal, rollback, `Restore`, an in-place update with an
   old agent or old unit still running, `/etc/carlos/tls` missing.
6. `carlos-edge.service` still starts on every box, and an unchanged route
   renders the same bytes.

## Round 3

Earlier findings: `CODEX-FINDINGS-APP-TLS-CERT-R1.md` and
`CODEX-FINDINGS-APP-TLS-CERT-R2.md`, in this folder. First give one line for
each P1 and P2 in them: resolved, partly, or not. Then new findings.

## The census

APPROVE or REJECT for every unit and every re-pinned envelope on the card, and
the record-write layer `internal/provision/app_tls_cert_census_test.go`, citing
the lines you read. The criteria are in AGENTS.md. End the census with one
line: CENSUS APPROVED or CENSUS REJECTED.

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
family). End with exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another
  round.
- **NOT READY**: one or more P1s, listed.

In round 3, a NOT READY also says whether the P1s share one cause, and
whether refusing the case up front or cutting the feature would remove
them.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites.
