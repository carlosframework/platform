# Console mockup kit and styleguide

Status: approved by Paul 2026-11-08 ("Yes"), small tooling branch.

## Why

Paul, 2026-11-08, on mockups for the first-run page: hand-built wireframes
"look a bit prototype-y"; agents should draw on the console's real styles
and patterns. The styleguide is "mainly for agents to make sure they come
out without obvious prototype feel and layout/convention issues".
Mockups rendered inside the real console page (test-dumped HTML with the
console CSS inlined) were accepted the same day.

## What

1. **Mockup kit:** `make console-mockup-kit` (a skipped-by-default Go test
   in internal/console driven by an env var, like the dump used on
   2026-11-08) renders a signed-in account page through the real templates,
   inlines every stylesheet, and writes a self-contained HTML shell to
   `docs/console-mockup-kit/shell.html` with a clearly marked
   `<!-- MOCKUP CONTENT -->` slot inside `<main>`. Neutral fixture data
   only (account "shop", person you@example.com); no tenant names.
   Also write `docs/console-mockup-kit/README.md`: how to make a mockup
   (copy the shell, fill the slot, render at 390 px and desktop with
   chromium headless, serve via the brainstorming visual companion as a
   full document).
2. **Component guide:** `docs/console-styleguide.md`, for agents. For each
   console component in use (page head with eyebrow/h1/lede, confirm-card,
   tiles and stat tiles, banner, chips and their variants, buttons
   btn/btn-secondary/btn-sm/linkish/danger, tables in tablewrap, sectionhead,
   forms form.signin and settings rows, code/pre/term, done page, tabs,
   small/muted text, data-busy buttons): a copyable markup snippet, when to
   use it, when not to. Plus house rules: no coloured left-border accents
   (hairline border + tint instead), no em or en dashes in copy, brand via
   the console name never a literal, 16px fields on touch, check 390 px,
   JavaScript optional, existing components before new CSS.
3. **Drift check:** a Go test in internal/console that extracts every
   class used in the guide's snippets and fails if the console CSS
   (console_chrome.html and the rastrillo files it uses) no longer defines
   it, so the guide cannot go stale silently.
4. **Rule:** a short section in AGENTS.md: console mockups and new console
   UI use the kit and the guide; hand-rolled wireframes are not acceptable
   for review.

## Non-goals

A live /styleguide route, a new design system, changing any console CSS.

## Review

One whole-branch Astra review (tooling, low risk), max 3 rounds, stop at
the first round with no P1. Census: likely untouched (test + docs); check
`make census-card`. No release.
