- **R2-1: Resolved** — the tripwire is removed; ordinary value validation remains allowed.
- **R2-2: Resolved** — `guard-exec` stays intact as a raw leaf, preserving its pre-dispatch checks.
- **R2-3: Resolved** — D5 permits different outside statuses for the same leaf.
- **R2-4: Resolved** — C2 supports flag and positional scope bindings.

Reviewed `5c9710481620609dc9e5b59bc6906dc7d01704b0`; the spec matches `7e78de46d129c5d570dee6525e42b210bf2d4269`. No P1 findings.

1. **P2 — A4/B2/B6: `channels digests` needs its leading-only enum parser explicitly preserved.**

   [A4:195](docs/superpowers/specs/2026-11-09-cli-registry-design.md:195) describes `on|off` among words read after parsing flags. In fact, [channels_digests.go:160](channels_digests.go:160) removes only a leading `on` or `off`, then parses flags and rejects remaining positionals.

   **Failure scenario:** Treating this as an ordinary post-flag enum rejects the supported leading form or accepts the currently refused trailing form. Generic `leadingArg` also differs: it removes any leading non-flag word, whereas this parser removes only `on|off`.

   **Fix:** Explicitly retain this leaf’s parser as `raw`, with its enum annotation. Pin cases such as `channels digests on -h`, `channels digests --account-id x on`, and an unknown leading word followed by an invalid flag.

   **Fault family:** Byte-for-byte argument-parsing compatibility.

2. **P2 — A0/C1: `system files` is incorrectly classified as root-run.**

   [A0:133](docs/superpowers/specs/2026-11-09-cli-registry-design.md:133) defines the exception through `Auth: box-root` and includes `system files`. However, [claimfilesseed_command.go:79](internal/host/claimfilesseed_command.go:79) requires the effective UID to equal the non-root `carlos` user. Root is refused. Its root capability check happens separately at [line 100](internal/host/claimfilesseed_command.go:100).

   **Failure scenario:** Following the stated classification produces metadata claiming root is the required caller, although that caller cannot execute the operation.

   **Fix:** Retain the explicitly named raw exception and its signal/cleanup ordering, but describe it as delegated box-service plumbing. Represent its actual service-user prerequisite rather than assigning `box-root`.

   **Fault family:** Accurate caller-authority metadata.

3. **P2 — D3: Mixed flag-and-prose qualifiers need an explicit checking rule.**

   [D3:489](docs/superpowers/specs/2026-11-09-cli-registry-design.md:489) distinguishes flag qualifiers from word qualifiers without specifying mixtures. Existing rows contain `--environment, existing bundle` and `--environment, new bundle` at [parity.tsv:51](parity/parity.tsv:51). These are expressly accepted by [rules_test.go:148](internal/parity/rules_test.go:148).

   **Failure scenario:** Classifying the entire qualifier by its initial `--` and checking every comma-separated component as a flag rejects these valid rows. Treating the entire mixture as prose instead leaves its flag reference unchecked.

   **Fix:** Specify checking individual flag-shaped components against declared flags while preserving descriptive components as free text. Keep both existing environment rows as positive fixtures and add a mixed qualifier containing an undeclared flag as a negative fixture.

   **Fault family:** Capability qualifiers preserved while validating flag references.

No files changed, subagents spawned or tests run. These P2s can be fixed without another review round; implementation census obligations remain.

**READY AFTER FIXES**