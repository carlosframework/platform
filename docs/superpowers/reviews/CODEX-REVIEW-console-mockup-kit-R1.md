Round 1: no P1 findings; three P2 findings.

1. **P2 — Class extraction silently skips valid HTML.**  
   [styleguide_test.go:17](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/console-mockup-kit/internal/console/styleguide_test.go:17) recognizes only `class="..."`. In an in-memory reproduction, replacing the banner attributes with `class='no-such-class'` leaves 58 recognized classes and no reported missing class. The 30-class floor still passes.  
   **Failure scenario:** an edited snippet introduces an undefined class using single quotes, and CI misses it.  
   **Fix:** tokenize the HTML attributes, or explicitly reject unsupported syntax; add this negative case.  
   **Invariant:** every snippet class participates in the drift check.

2. **P2 — CSS extraction counts text outside selectors.**  
   [styleguide_test.go:38](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/console-mockup-kit/internal/console/styleguide_test.go:38) scans entire template files after removing comments. Reproducing its expression with `p::before { content: ".no-such-class"; } {{.Brand}}` reports both `no-such-class` and `Brand` as defined classes. The current header’s template fields are likewise counted.  
   **Failure scenario:** an undefined snippet class passes because its spelling occurs in a string or template expression.  
   **Fix:** restrict extraction to CSS selector tokens, excluding declaration values and template markup; add negative cases for both.  
   **Invariant:** only a CSS selector establishes that a class exists.

3. **P2 — Destructive-action guidance contradicts the existing flow.**  
   [console-styleguide.md:129](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/console-mockup-kit/docs/console-styleguide.md:129) reserves `.btn-danger` for a separate confirmation step. Its settings and confirm-card examples model app deletion that way. The real [app_settings.html:621](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/console-mockup-kit/internal/console/templates/app_settings.html:621) uses a red button beside a required typed-name field, followed by passkey confirmation. [appsettings.go:1344](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/console-mockup-kit/internal/console/appsettings.go:1344) requires `confirm=<app name>`; the guide’s `confirmed=1` does not satisfy it.  
   **Failure scenario:** an agent follows the guide and draws or implements a deletion flow that differs from the console.  
   **Fix:** document the existing typed-name/passkey pattern, preserve its danger styling, and illustrate `.confirm-card` with an action that actually uses that interstitial.  
   **Invariant:** copyable examples and guidance match the real components and flows.

The current guide’s 59 snippet classes exist, it contains no em/en dashes, and the committed shell has one `<main>`, one slot, and no external stylesheet or script references. Targeted Go tests could not start because the sandbox blocked creation of Go’s build directory; regeneration and determinism were not execution-verified. No files were edited.

Fix these P2s without reopening review, as the brief requires.

**READY AFTER FIXES**
[exited with code 0]
