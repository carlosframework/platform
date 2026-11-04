| where (file:line) | current | new | why |
|---|---|---|---|
| README.md:622 | Create the holding account and its demo fleet, then revoke all of the account's CLI and service tokens through its service pages, including expired tokens. Only a member can revoke them, so do this before removing the last owner. Then run `console member -remove <address> "$CARLOS_DEMO_ACCOUNT"` on the console box for each member, leaving the owner until last. Use the console's environment with valid demo settings; you can leave `CARLOS_DEMO_APPS` unset while preparing the account. Only the configured holding account can lose its last owner, and it must own `CARLOS_DEMO_FLEET`. The command refuses to remove the last owner while any tokens remain unrevoked and lists them. It reports when no members remain. | Create the holding account and its demo fleet. Revoke all of the account's CLI and service tokens through its service pages, including expired tokens. Only a member can revoke them, so do this before removing the last owner. Then run `console member -remove <address> "$CARLOS_DEMO_ACCOUNT"` on the console box for each member, leaving the owner until last. Use the console's environment with valid demo settings. You can leave `CARLOS_DEMO_APPS` unset while preparing the account. Only the configured holding account can lose its last owner. It must own `CARLOS_DEMO_FLEET`. The command refuses to remove the last owner while any tokens remain unrevoked and lists them. It reports when no members remain. | Splits the long paragraph into short sentences while preserving the command, flags and environment variable names. |
| cmd/console/member.go:232 | `CARLOS_PLAN_CATALOG: %v` | `could not load plan catalog from CARLOS_PLAN_CATALOG: %v` | Starts with a lower-case word as required for an operator log line and keeps the environment variable name. |
| cmd/console/member.go:237 | `removed %s from %s (%s)` | unchanged | unchanged |
| cmd/console/member.go:240 | `membership removed; cannot check remaining members: %v` | unchanged | unchanged |
| cmd/console/member.go:245 | `%s (%s) has no members` | unchanged | unchanged |
| internal/console/demo_members.go:27 | `console: the ops account cannot be a demo holding account` | unchanged | unchanged |
| internal/console/demo_members.go:41 | `console: cannot check demo fleet ownership: %w` | unchanged | unchanged |
| internal/console/demo_members.go:46 | `console: removal committed but registry detach failed: %w` | unchanged | unchanged |
| internal/console/demo_members.go:66 | `console: account %q is not the configured demo holding account` | unchanged | unchanged |
| internal/console/demo_members.go:71 | `console: cannot check demo fleet ownership: %w` | unchanged | unchanged |
| internal/console/demo_members.go:74 | `console: account %q does not own demo fleet %q` | unchanged | unchanged |
| internal/console/demo_members.go:79 | `console: %s is not a member of %s` | unchanged | unchanged |
| internal/console/demo_members.go:102 | `console: cannot remove the last owner while CLI or service tokens remain unrevoked; revoke them first through the account's service pages (including expired tokens):` | `console: cannot remove the last owner while CLI or service tokens remain unrevoked. revoke them first through the account's service pages (including expired tokens):` | Uses separate short sentences and lower-case Go error style after the full stop. |
| internal/console/demo_members.go:104 | `\n%s\taddress=%q\tname=%q\tlabel=%q\tkind=%q\tapp=%q` | unchanged | unchanged |

**Flags**

- None.
