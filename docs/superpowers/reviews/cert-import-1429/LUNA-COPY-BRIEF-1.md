# Copy review: certificate import (#1429), Luna pass 1

You are the copy-review gate for this set. Paul delegated copy review to Luna; your verdicts are the review. Do not run any copy-review skill or start a server.

Feature: an operator of a CARLOS deployment imports an existing TLS certificate and private key for a custom domain that is already attached to an app, so every edge serves it before the domain's DNS moves to CARLOS. After DNS moves, CARLOS gets its own certificate. Readers: platform operators (technical, comfortable with PEM files and certificates), using the `carlos` CLI.

House voice: plain, direct, no em dashes, no jargon a reader would not know, sentence case. CLI errors start lowercase (Go convention) and have no trailing period when one sentence.

Strings to review, in this worktree:
1. internal/console/domaincert_copy.go: every constant (API refusals and audit-row formats).
2. domains_cert_copy.go (repo root): usage texts, help paragraph, flag help, errors and output lines.
3. docs/site/cli.md: the sections "carlos domains cert import" and "carlos domains cert remove" only.

Answer with a table: key (constant name, or "cli.md: <heading> para N") | new text (or "approved") | why. Give the full text of any usage or help block or doc paragraph you change. Then a short flags section for anything you think is wrong in substance (not wording), e.g. a claim the text makes that the feature may not keep. Do not edit files.
