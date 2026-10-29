# Census review brief: named-unit-delivery-114

Repo carlos/platform, branch `named-unit-delivery-114`, code tip 6748f4b816d890504de98697665c62602fedeac8 (main 9bcbab0f).

You are the independent census reviewer (AGENTS.md, "The census: an approval, not a decision"; Paul's rule 2026-10-26: the reviewer decides every class, nothing goes to Paul except an escalation). The card is `docs/superpowers/notes/census-proposal-named-unit-delivery-114.md` and the claims are `docs/superpowers/notes/census-named-unit-delivery-114-claims.md`. Do exactly what the card's "Review" paragraph says: read `git diff origin/main...6748f4b8` for every unit and every re-pinned envelope (`.`, `internal/appconfig`, `internal/host`), and give approve or escalate for each, with a one-line reason.

Pay particular attention to the review question for: `unitOpsBind` and `planStamped` (root deciding which systemd unit it writes into, from what evidence); `envFileNames` (root reading a base file: whose path, who can write it, symlinks); the `dropin.go` readers (Lstat/ReadDir/ReadFile under `/etc/systemd/system/<unit>.d/`: can a box agent or tenant name or create that path); and the `unitops.go` Command sites (what arguments reach systemctl, and from where).

Output: a table, one row per unit and per envelope: unit, verdict (approve / escalate), reason. Then any escalation in full: the unit, the path or input a tenant, app or box agent controls, the evidence (file:line), and what root now does with it. End with one line: APPROVED (all approve) or ESCALATED (n).

Do not edit files. Do not spawn Anthropic-model reviewers or subagents. Do not run the full test suites. Leave GOCACHE unset.
