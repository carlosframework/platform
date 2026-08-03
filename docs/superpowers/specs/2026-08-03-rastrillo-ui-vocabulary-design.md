# Rastrillo `ui`: the rest of the component vocabulary

🤖 Written by Claude (Fable). Status: draft, 2026-08-03. Extends
`2026-08-02-rastrillo-ui-component-library-design.md` (the List-screen
slice, shipped) with the remaining §9 vocabulary from the framework
design doc, plus the localization threading that slice deferred. Sourced
from a fresh, exhaustive survey of titogo's shipped
`admin_partials.html`, `admin_styleguide.html`, `docs/design-system.md`,
and every relevant stylesheet — the survey's central finding shapes this
whole spec and is stated first.

## 1. The central finding: two kinds of component

Titogo's vocabulary is **not** uniformly `{{define}}` partials. It is
deliberately split:

- **Leaf components** — a closed piece of markup fully determined by a
  small data value — are Go template partials (`field`, `badge`,
  `seg-tabs`, `confirm-form`, `bulk-bar`…).
- **Structural components** — containers with arbitrary body content
  (`box`, the list grid, `toggle-block`, modal shells, `form-foot`) —
  are documented HTML/CSS idioms the screen hand-writes. Go templates
  have no slot/children mechanism, so wrapping these as partials would
  fight the language.

This slice keeps that split exactly. It ships **13 new partials** and
**7 documented class idioms**, all on the existing `rst-` prefix,
`--rst-*` tokens, zero JavaScript, WCAG AA in both themes.

A second survey finding binds everything: **follow the shipped CSS, not
the design-system prose.** Three prose claims are not true in titogo's
code and are resolved here deliberately:

- `help-link` is CSS-only there (no template emits it) → we build it
  fresh to the CSS contract.
- The "centered confirm card" (`confirm-card`) is unused CSS; the real
  shipped confirm is a **full page** (back-nav → page-header question →
  explanation → confirm-form) → we ship the real pattern.
- Kebab-menu one-open-at-a-time/click-outside JS does not exist there →
  we use the native `<details name="…">` exclusivity mechanism where
  grouping matters and add no JS.

## 2. Goals / non-goals

**Goals:** every §9 vocabulary item not shipped by the List slice, as
either partial or documented idiom; the Show and Edit/New canonical
states become buildable from stock parts; localization threading
(`T` in `ui.Funcs()`, framework base catalog wired into `Locales`).

**Non-goals (unchanged from the List slice):** manifest/codegen
(`Resource{List, Form}` → screens is its own future pass); JavaScript of
any kind (titogo's autosize/searchable-select/smart-datetime/modal-live
enhancements are out — every control here is the native element);
illustration assets; stat tiles/dashboard band (not in §9's list);
titogo's cornflower skin (we keep rastrillo's ink-on-paper +
iron-gall violet tokens).

## 3. New partials (13)

Data keys follow the List slice's conventions: strings the app supplies
(translated by the app), `dict`/`list` composition, one partial per
file except trivially colocated pairs.

1. **`badge`** — `<span class="rst-badge{ rst-badge--<tone>}">` —
   uppercase bordered chip. Keys: `Label` (required), `Tone` ∈
   `positive|warning|negative|neutral` (maps to the existing
   `--rst-tone-*` pairs; titogo's live/test/soldout/secret are app
   vocabulary, not library vocabulary).
2. **`meter`** — `<span class="rst-meter">` track + fill + `.rst-meter__num`
   text. Keys: `Percent` (int 0–100, the fill width), `Text` (required —
   the fraction as text; **a bar never carries the number alone**).
   Fill width via a `style="--rst-meter-fill: N%"` custom property on
   the fill element (a property, not arbitrary style — the one derived
   value, clamped by the partial's own template logic to 0–100).
3. **`person`** — avatar initial + name + email link. Keys: `Href`,
   `Name` (required); `Email`, `Initial`, `Large` (the Show-header
   size). Avatar is `aria-hidden`; a missing Initial renders the dashed
   empty avatar — no first-rune derivation, so a caller states the
   initial or gets the honest empty state.
4. **`callout`** — `<div class="rst-callout" data-tone="…">` with a
   vendored inline icon per tone, optional `<strong>` title, body text.
   Keys: `Body` (required), `Title`, `Tone` ∈
   `info|positive|warning|negative` (default info), `Alert` (adds
   `role="alert"` — for live problems only). Icon aligns to the first
   text line, not block center. Richer bodies (lists, links) use the
   documented raw idiom instead of the partial.
5. **`detail-list`** — `<dl class="rst-detail-list">` of label/value
   pairs. Keys: `Items` (list of `{Label, Value}` strings). Values
   needing markup (links, pills) use the raw `<dl>` idiom with the same
   class. Carries titogo's rule in its doc comment: never restate a
   number a stat tile already shows.
6. **`field`** — label + input + optional help. Keys: `ID`, `Name`,
   `Label` (required); `Type` (default text), `Value`, `Placeholder`,
   `Required`, `Autocomplete`, `Maxlength`, `Min`, `Max`, `Pattern`,
   `Hint` (parenthetical after label), `Help` (under the control, wired
   `aria-describedby="<ID>-help"`), `Short` (compact width),
   `Autofocus`, `Error` (adds `aria-invalid` + a `form-error` line).
7. **`field-select`** — same envelope, `<select>`; `Options` is a list
   of `{Value, Label, Selected}`.
8. **`field-textarea`** — same envelope, `<textarea>`; `Rows` (default
   3). Plain scrolling textarea — no autosize.
9. **`field-check`** — the one toggle mechanism: a real checkbox
   visually skinned as a switch (`rst-switch` track/thumb, CSS `:has()`
   state, focus ring reproduced on the visible track). Keys: `Name`,
   `Label` (required); `Value`, `Checked`, `Disabled`.
10. **`choice-field`** — option cards (the preferred radio/checkbox
    group): whole-card hit target, native input visible, `:has()`
    selected ring. Keys: `Legend`, `Name` (required); `Type`
    (radio|checkbox), `LegendHidden`, `Options` list of
    `{Value, Title, Desc, Checked}`.
11. **`seg-tabs`** — server-rendered segmented control of links. Keys:
    `Label` (nav accessible name, required), `Items` list of
    `{Label, Href, Current}`. Active = `aria-current="page"`.
12. **`bulk-bar`** — select-mode's header strip: close link, count
    line, escalate/clear link, and an actions `<details>` menu whose
    items are real `name="action"` submit buttons on the surrounding
    form. Entering/leaving select mode is a server-rendered link
    (`?select=1` / DoneHref) — zero JS; the per-row checkbox is the
    `rst-selbox` idiom (each with a per-row `aria-label`).
13. **`confirm-form`** + colocated **`back-nav`**, **`notice`**,
    **`form-error`** — the destructive-action POST form (`Action`,
    `Label` required; `Danger`, `Hidden` as `[][2]string` in caller
    order — the library's one hidden-input shape; a map was considered
    and rejected because handing the majority shape to a map-ranging
    partial destroys the CSRF value silently, `CancelHref`,
    `CancelLabel`), the ← return
    link (`Href`, `Label`), and the two one-line status/error paragraphs
    (`role="status"` / `role="alert"`). Cancel renders before the
    submit button in the DOM, so visual order, DOM order, and tab order
    all agree — an earlier `order: -1` visual-only flip was rejected in
    review as a WCAG 2.4.3 focus-order hazard.

Also new in the root package: vendored Lucide icon constants the
partials and idioms need — `kebab` (ellipsis-vertical), `x`, `info`,
`check-circle`, `alert-triangle`, `x-circle`, `help-circle`. Same
in-code SVG constant convention as the existing set; emoji is content,
icons are chrome.

## 4. Documented class idioms (7)

Each ships as tokens.css rules plus a markup sample in the package doc
and the styleguide smoke test (which renders the documented markup and
asserts its classes are styled — the F10 lesson generalized):

1. **`rst-box` / `rst-box-head` / `rst-box-foot`** — the section card.
   The head is a *sibling before* the box, never inside it; a box-head
   action is a compact real button, never a pill.
2. **The list grid** — `rst-card` (container, `--rst-cols` inline
   custom property; trailing 32px kebab column), `rst-lrow`,
   `rst-lrow--head`, `rst-m-hide` (≤800px collapse), `rst-nm` (identity
   link; hover fill only on rows that contain one), `rst-cell-mut`,
   `rst-no-match` (in-card empty-result line — distinct from the blank
   state), `rst-count-line`. This is the real data-table vocabulary the
   List slice's `list-row-action` flex row does not cover.
3. **`rst-row-menu`** — the per-row kebab: native
   `<details class="rst-row-menu"><summary aria-label="…">` + panel of
   links/buttons, destructive item last with `rst-danger`, label ending
   "…". Panel CSS shared with `rst-dropdown`.
4. **`rst-dropdown`** — the `<details>` dropdown vocabulary (header
   overflow menu, and the list-bar Filter/Sort control with nested
   `rst-menu-group` two-level lists). Exclusivity via native
   `<details name="…">`. Includes `rst-ftok` applied-filter chips whose
   × is a plain link to the unfiltered URL.
5. **`rst-tblock`** — toggle-block: bordered card, label head wrapping a
   visually-hidden real checkbox + `rst-switch` graphic + title/desc,
   `:has(:checked)` reveals the `rst-tblock__body`. Doc carries the
   authoritative-switch rule: the server treats a ticked-off switch as
   canceling whatever the still-POSTed inner fields say.
6. **`rst-form`** — the form-layout rules as classes: `rst-form-flow`
   (interview rhythm, bare fields in one column — never inside a
   wrapping card; cards reserved for collections, toggle blocks, choice
   cards), `rst-field-row` (dense multi-control line), `rst-form-foot`
   (sticky save bar: muted note left, cancel then primary right),
   `rst-form-actions` (cancel-before-save ordering).
7. **`rst-modal` + `rst-help`** — the modal-route shells
   (`rst-backdrop` [used with the `inert` attribute], `rst-modal-overlay`,
   `rst-modal-panel` with optional nav rail that collapses to a chip row
   ≤800px, `rst-modal-close`) and the help link (28×28 bordered icon
   link, CSS-only `data-tip` tooltip via `rst-tip`, `target="_blank"`,
   requires a full `aria-label` — the tooltip alone is not an accessible
   name). A modal route is its own URL whose response renders the
   underlying page inside the inert backdrop; closing is a plain link.

## 5. Localization threading (the deferred half of §10)

- `ui.Funcs()` gains a fourth entry, `"T"`, defaulting to the package's
  English strings: `func(key string, args ...any) string` that resolves
  the framework's base catalog and falls back to the key. Partials use
  it only for their *default* copy (`pagination`'s "Pagination",
  `list-search-submit`'s label, `confirm-form`'s default "Cancel") —
  every existing caller-supplied override key keeps working unchanged.
- `ui.FuncsWith(t func(string, ...any) string)` returns the same map
  with `"T"` replaced — the seam for an app that wants ui defaults in
  its request locale (clone the parsed tree, re-bind funcs).
- The root package gains the **framework base catalog** — the §10
  design's third fallback layer, "framework base [currently nil]" —
  holding those same keys (`rastrillo.ui.*`). `buildHandler` passes it
  to `NewLocales` instead of nil, so an app's own `T(r, key)` resolves
  framework keys through the normal locale → default → base → key
  chain, and an app catalog can override any framework string per
  locale. Import direction: the catalog lives in the root package
  (`rastrillo.BaseCatalog()`); `ui` imports root (it already does for
  `Icon`), never the reverse.

## 6. Testing

Extends the List slice's suite, same conventions: parse/execute every
partial with a fixture; accessible-name checks for every interactive
element (each `summary`, checkbox, and icon-only link carries
`aria-label` or visible text); self-containment (no external URLs);
the styleguide smoke renders every partial *and every documented idiom's
sample markup* together; the F10 generalization — every `rst-` class
any partial or documented sample emits must appear in tokens.css, and
tokens.css must carry no `rst-` selector nothing emits (allowlist for
state variants); reduced-motion: every `transition`/`animation` in new
CSS sits under or beside a `prefers-reduced-motion: reduce` disable;
contrast: any NEW color pair (not already among the verified 50) is
computed to ≥ 4.5:1 (text) / 3:1 (UI) in both themes by a checked-in
test, not by eyeball.

## 7. Acceptance criteria

- All 13 partials render, tested, from `ui.Templates()` with
  `ui.Funcs()`; all 7 idioms styled and their samples smoke-rendered.
- A Show screen and an Edit screen for the blog example can be
  hand-assembled from stock parts only (proof left to the blog's own
  future slice; this spec's gate is that every named part exists).
- Zero JavaScript anywhere; every interactive behavior is native HTML
  (`details`, `:has()`, form POSTs).
- `ui.Funcs()["T"]` exists, `ui.FuncsWith` exists,
  `rastrillo.BaseCatalog()` wired as `NewLocales`'s base layer; a
  locale catalog entry for a `rastrillo.ui.*` key overrides the
  English default end to end.
- Both examples and the root module: full sweeps green; tap-ready.
