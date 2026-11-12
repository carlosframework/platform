# Census review: member-backups-2a-landing, round 1 of 3

Repo carlos/platform, branch member-backups-2a-landing, commit 445ed3be813a146dad69bc5ea86fda98a9ce6875; diff 178dcfe5..445ed3be813a146dad69bc5ea86fda98a9ce6875.
Card docs/superpowers/notes/census-proposal-member-backups-2a-landing.md (unit internal/ops hibernateRun.run; envelopes internal/ops, internal/lease, internal/dbdoor; seal b130b2d6 -> 45c6afd0).
Reject per AGENTS.md "The census: the reviewer decides" if root can now open, run, query or follow anything new from tenant/app/agent-writable input, or a check is weakened; ls284 precedent (root refuses monitor files) must still hold. Look at: the drill's new listing of moves/<host>/ in the box's own data bucket, the read-only restore client, the empty-region gate. Verdict per unit/envelope citing lines; then READY, READY AFTER FIXES, or NOT READY. Do not edit files, spawn other models, or run full suites; leave GOCACHE unset.
