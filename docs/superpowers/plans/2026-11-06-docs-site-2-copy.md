# Docs site Plan 2: copy deck

Every new user-facing string in docs site Plan 2. Rows are `pending` until
the Luna pass (spec D8) and then `approved` by delegation. Applied verbatim.

Approved 2026-11-06 by delegation: a Luna pass (gpt-5.6-luna) against the
house rules changed C09, C13, C15, C17, C18 and C19 and passed the rest.
Its five flags were fact checks (the API is not out yet; the CLI is the
route until it is, spec D5; the page index lists every page), all
confirmed against the spec and the build, so none went to Paul.

| id | where | text | status |
|---|---|---|---|
| DS2-C01 | docs/site/nav.json (section title) | Tutorials | approved |
| DS2-C02 | docs/site/nav.json (section title) | Guides | approved |
| DS2-C03 | docs/site/nav.json (section title) | CLI reference | approved |
| DS2-C04 | docs/site/nav.json (section title) | API reference | approved |
| DS2-C05 | website docs.njk (nav link to /platform/changelog/) | Changelog | approved |
| DS2-C06 | website docs.njk (search box label; also the dialog field's placeholder and accessible name) | Search the docs | approved |
| DS2-C07 | website docs.njk (title on the / key hint) | Press / to search | approved |
| DS2-C08 | website docs-search.js (close button accessible name) | Close search | approved |
| DS2-C09 | website docs-search.js (shown when nothing matches) | No pages match that. | approved |
| DS2-C10 | website docs-search.js (hint under the results) | Enter opens the first result. Escape closes. | approved |
| DS2-C11 | website docs.njk (heading of the On this page rail) | On this page | approved |
| DS2-C12 | website docs-index.njk (heading of the page index) | Every page | approved |
| DS2-C13 | website docs-index.njk (intro under that heading) | Browse the docs from A to Z. | approved |
| DS2-C14 | docs/site/nav.json (label of the api page) | API reference | approved |
| DS2-C15 | docs/site/nav.json (blurb of the api page) | The public API is not available yet. Use the CLI for now. | approved |
| DS2-C16 | docs/site/api.md (title) | API reference | approved |
| DS2-C17 | docs/site/api.md (paragraph 1) | The public, versioned API for CARLOS is being designed. Endpoint details are not available yet. | approved |
| DS2-C18 | docs/site/api.md (paragraph 2) | Until then, use the CLI. [The CLI reference](/docs/cli) lists its commands. | approved |
| DS2-C19 | docs/site/index.md (replaces the paragraph that says these pages are not a tutorial) | These pages cover the platform. They explain how it works, how to run a deployment, and how to ship apps onto one. Use the tutorials and guides for step-by-step help. Use the reference to find commands. | approved |
