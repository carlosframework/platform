No P1 findings.

**P2 — Task 4: the CLI witness bypasses command execution.**  
[system_hostsused_test.go:12](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/nearest-region-a-review/system_hostsused_test.go:12) tests `systemVerb`, then calls the request and printing helpers directly with a fake getter. It never exercises `runSystem` or `runSystemHostsUsedVerb`.

Removing the dispatch at [system.go:97](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/nearest-region-a-review/system.go:97), or breaking session wiring, would leave this witness passing while the command fails.

**Fix:** invoke the real command against a local HTTP fixture using isolated operator credentials. Assert the GET path, bearer token, output and failure exit. For a subprocess, use `carlosTestEnv` and a scratch working directory.

**Fault family:** entry-point witness coverage; brief check 4 requires the CLI witness to exercise the real entry point.

**Census approvals**

For commit `7eb8354c2d23523c545cb10f34255f57b7c2472a`:

- **APPROVE — `system.go:runSystem`.** The [new dispatch](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/nearest-region-a-review/system.go:97) retains explicit operator invocation and leaves existing branches unchanged. No direct root read added.
- **APPROVE — `system.go:systemVerb`.** The [verb addition](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/nearest-region-a-review/system.go:54) only selects dispatch; its recorded authority basis remains intact.
- **APPROVE — envelope `.`.** The [new command](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/nearest-region-a-review/system_hostsused.go:79) uses existing session resolution and performs a GET to a fixed endpoint. Response decoding and formatting introduce no additional root authority.
- **APPROVE — envelope `internal/console`.** The [marking helpers](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/nearest-region-a-review/internal/console/hostsused.go:93) preserve existing create checks and record destinations. The [status handler](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/nearest-region-a-review/internal/console/hostsused.go:204) uses `apiSystemRoller`, lists a fixed prefix and reads existing SQLite tables. Its [route registration](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/nearest-region-a-review/internal/console/authcli.go:1072) excludes every service role. No root trust boundary is widened.
- **APPROVE — envelope `internal/provision`.** [History keys](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/nearest-region-a-review/internal/provision/hostsused.go:61) validate hostnames or use fixed metadata names. The [kind guard](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/nearest-region-a-review/internal/provision/record_sequence.go:163) checks supplied bytes without adding reads or weakening existing checks.

`gofmt -l .` is clean. Targeted tests could not start because the read-only sandbox denied Go’s temporary build directory; builds, vet and executable census checks remain unverified. `git diff --check` reports whitespace in review Markdown. No files changed; `GOCACHE` remained unset.

Fix the P2 without reopening this review, under the brief’s stopping rule.

**READY AFTER FIXES**