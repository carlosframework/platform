# Copy pass brief: Markdown twins for static sites (branch static-markdown-twins)

You are reviewing a new docs section for a hosting platform's static-site documentation (`docs/site/cli.md`, the page that already documents `_redirects` and `_headers`). Paul, the owner, delegated this review to you. Apply his house rules and return improved strings.

The feature: a static site can ship a Markdown file beside an HTML page (`shop/index.md` beside `shop/index.html`, `page.md` beside `page.html`). The edge serves the Markdown at the same URL when the request's `Accept` header prefers it, and HTML otherwise. The audience is a developer deploying a static site, often so that AI agents fetching the page get Markdown. The deck is `.superpowers/sdd/2026-11-04-static-markdown-twins/task-2-copy-deck.md` (the draft as written into the page).

## House rules

- Plain words, short sentences, no marketing tone, no exclamation marks. Ordinary sentence case, full stops.
- No em dashes or en dashes used as dashes. Where you would use one, end the sentence and start a new one.
- Match the neighbouring sections' voice: "Put a file named `_headers` at the top of the site directory...". Second person, direct.
- The heading should match its siblings (`#### Redirects for a static site`, `#### Response headers for a static site`). Drop the "(draft)" marker. Return `remove` for the DRAFT HTML comment row.
- Leave header names, media types, paths, `q`, code and the curl command exactly as they are. Neutral examples only (`shop`, `example.com`).
- Do not name the product.

## Facts that must stay true

- Markdown is served only when a Markdown file sits beside an HTML file the site already serves at that URL. A Markdown file alone creates no page and no directory index.
- Markdown wins only when its quality is positive and strictly higher than HTML's. Ties, no `Accept` header, or neither acceptable: HTML. The more specific media range decides each type's quality; `q` defaults to 1.
- Served Markdown has content type `text/markdown; charset=utf-8`.
- Both versions of a page that has a twin carry `Vary: Accept` (also HEAD, 304 and range responses); other `Vary` values are kept.
- Slash redirects and `_redirects` rules apply first; `/shop` still redirects to `/shop/`. `.md` files can still be fetched directly at their own path.
- No server and no setting to turn on.

## Output

Do not edit any file. Answer with one markdown table, `| line | new | why |`, one row per deck block in deck order, every row included, `unchanged` in why when you keep a block, `remove` in new for a block to delete. Keep the block's Markdown (backticks, code fences) intact; write line breaks inside a cell as `<br>`. Then a short **Flags** list for anything you could not fix within these rules. Nothing else.
