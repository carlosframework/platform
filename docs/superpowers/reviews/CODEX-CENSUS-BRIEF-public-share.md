# Census review: public-share, round 1 of 3

Repo carlos/platform, branch `public-share`, commit d3de15ab10be16583b3a5e3ca0a6c37022b8a247. Base origin/main
e210550b1. The card: `docs/superpowers/notes/census-proposal-public-share.md`;
the overlay `internal/provision/testdata/plan14-root-reads-public-share.tsv`.
Procedure: AGENTS.md, "The census: the reviewer decides". You are the
independent reviewer (the author is a Claude model). Your verdict is the
approval; nothing escalates.

The card re-pins two envelopes and changes no unit:

- `.` (the root package, the `carlos` binary): new files `share_cli.go`
  (`carlos share`) and `system_shares.go` (`carlos system shares stop`),
  and one registration line each in `commands.go` and `system.go`.
- `internal/share` (new): the member's half of a share: target parsing,
  an http.Handler that reverse-proxies to one loopback address or socket,
  and `Run`, which drives `tunnelclient.Loop`.

Read every changed function in those packages and what it reaches (the
diff `e210550b1..d3de15ab10be16583b3a5e3ca0a6c37022b8a247` restricted to the root package's non-test files
and `internal/share/share.go`). Reject if the change lets root open, run,
query or follow anything it did not before from a path or input a tenant,
an app or a box agent can create, write or name; if it weakens a check,
refusal, validation, argument or environment root relies on; or if the
diff cannot settle either. Otherwise approve. Note in particular whether
any of the new code is reachable from a root-run verb or unit (the
`system` subtree holds box and root verbs: `system shares stop` is an
operator CLI verb that calls the console API).

Severity and output as in `docs/superpowers/reviews/REVIEW-BRIEF-TEMPLATE.md`:
a verdict per envelope (APPROVE or REJECT, citing the lines read), any
findings ranked P1/P2/P3 with file:line, then exactly one of READY, READY
AFTER FIXES, NOT READY. Do not edit files, spawn reviewers or run the
full suites.
