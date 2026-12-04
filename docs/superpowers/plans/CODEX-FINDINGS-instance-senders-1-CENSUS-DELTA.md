# Census delta review (Astra, gpt-6-astra, a62d5cc37..6105c30d1)

**APPROVE — root envelope `.`**, for `a62d5cc37..6105c30d11550cf82200c61fea954cb43be6a855` only.

The `checkAccountIDE` wrapper already existed at the approved base. The production delta changes only `log.Fatal(err)` to `log.Fatalf("%v", err)`. Both print the error and exit with status 1. The format string is constant; input cannot control formatting. Trimming, sqid validation, and refusals remain unchanged. Read: [accounts.go lines 872–895](accounts.go:872).

The test delta updates the expected usage string and retains the nonzero-exit assertion. Read: [mail_cli_test.go lines 1133–1140](mail_cli_test.go:1133).

This delta introduces no new root open, execution, query, or traversal from tenant-, app-, or agent-writable input, and weakens no check, refusal, or validation.

**All three record-write entries are correctly classified:**

- **`routeDecls`: `key-site`, `lit:instances,lit:sidecars`.** These are HTTP route patterns and handler declarations, not record writes. Read: [routedecls.go lines 1432–1441](internal/console/routedecls.go:1432).
- **`linkedPolicies`: `key-site`, `lit:instances,lit:sidecars`.** The added map entries associate route patterns with `linkedRefuse`; they perform no record writes. Read: [linkedpolicy.go lines 313–320](internal/console/linkedpolicy.go:313).
- **`instanceSenderPath`: `key-site`, `lit:instances`.** It constructs an API request path using an escaped host; `apiPath` adds the API prefix and account selection. Neither writes records. Read: [mail_instance_cli.go lines 138–140](mail_instance_cli.go:138) and [apimode.go lines 427–436](apimode.go:427).

No files edited, reviewers spawned, or suites run.