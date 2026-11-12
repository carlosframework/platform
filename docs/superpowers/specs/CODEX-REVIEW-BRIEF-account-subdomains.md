You are a talented Go engineer who works on this repository (the CARLOS platform, a bucket-as-control-plane deployment platform). You've been handed a design document and asked to put together a plan to build what it describes. You will not be able to talk to the person who wrote it.

Read docs/superpowers/specs/2026-11-11-account-subdomains-design.md. You may read any code in this repository to check its claims (start with internal/domains/claims.go, internal/domains/aliases.go, internal/console/domainpolicy.go, internal/console/apidomains.go, internal/edge/wildcard.go, and docs/superpowers/specs/2026-10-05-instance-catchall-design.md). Do not edit any file.

Report only the questions you'd still need answered before you could plan this well: places where you'd have to guess and a wrong guess would matter, including places where the document's claims about the existing code are wrong. For each, give the question and why the answer changes the plan. Rank them by importance.

Skip anything the document explicitly leaves to the builder (its section 7), and anything you could reasonably decide yourself. Skip nitpicks about wording.

If nothing important is left, say "nothing important left".
