# Docs site mockup review (Plan 1 Task 1)

Paul reviewed the mockup on 2026-11-06 (website branch `docs-site-mockup`,
mockups/docs-site/: home, How it works, Your first app). Plan 2 is written
from this note.

## Keep

- Everything shown, for now. Paul: "It's fine for now."
- The docs home: Start here cards, tutorial cards with time estimates, the
  feature-area grid, the reference entries.
- How it works: the static system map and the step-through (numbered
  figures without JavaScript; Back, Next and arrow keys with it).
- Your first app: the "Before you start" choice (D9), then numbered steps.

## Change

- Paul: "Just make sure the nav doesn't jump too much when I click through?
  Should the navigation be hard-left? more like Stripe's?"
  (docs.stripe.com/get-started/use-cases/startup).
  Done in the mockup (ffe07fc) and adopted for Plan 2:
  - the nav is pinned to the viewport's left edge on wide screens, full
    height, with its own scroll and a hairline right border; the article
    takes the rest of the width;
  - the page's scrollbar gutter is always reserved, so short and long pages
    put the nav and the article in the same place;
  - a small script keeps the nav's own scroll position between pages
    (progressive enhancement; without it the nav starts at the top and
    brings the current page's link into view);
  - the logo lines up with the nav.
  Checked: nav and article at the same position on all three pages, nav
  flush left, nav scroll kept across a click.

- Paul, second pass: "Search looks funny, and it should probably not scroll
  with the nav" (seen in dark mode). Done in the mockup (3ff76c0) and adopted
  for Plan 2:
  - the nav is a fixed head (the docs title and search) over a list that
    scrolls on its own;
  - search is a button-like box, after Stripe's: a search icon, the label,
    and a `/` shortcut hint; `/` focuses it; without JavaScript it goes to
    the page index;
  - section headings line up with the docs title.
  Checked: search outside the scrolling list, unmoved when the list scrolls,
  aligned with the title and the full column width, even border; headings
  aligned; the list keeps its scroll across a click.

- Paul, third pass: "Why does clicking search make the page scroll?" It
  followed its no-JavaScript link to the page index. Done in the mockup and
  adopted for Plan 2: with JavaScript, clicking search or pressing `/`
  opens a search dialog over the page (the page does not move), typing
  filters, Enter opens the first result, one Escape closes it. Without
  JavaScript the link goes to the page index, which lists every page A to Z.
  The real search indexes page text at build time; the mockup searches
  titles only.

## Drop

- Nothing.

## Carried into Plan 2 from the build

- On a 390px phone the diagrams are legible but small: the real components
  need a stacked or zoomable layout below about 30rem.
- Not yet tried: an "On this page" right rail (Stripe has one). Worth
  showing Paul in Plan 2's first page rather than deciding now.
