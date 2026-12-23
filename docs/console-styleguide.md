# Console styleguide

For agents drawing a console mockup or building new console UI. It covers
the customer console: every page rendered through `layout.html`, styled by
`internal/console/templates/console_chrome.html` and the Rastrillo day
theme it includes (`templates/fiesta.html`). The operator pages under
`/fleet` use `opshell.html` and `static/ops.css` instead and are not
covered here.

Draw mockups in the real page: `docs/console-mockup-kit/README.md` says
how. A wireframe in its own CSS looks like a prototype, and reviewers will
send it back.

Every snippet below uses only classes the console CSS defines.
`TestConsoleStyleguideClassesExist` in `internal/console` fails when one of
them stops existing, so if you rename or delete a class, update this file
in the same change.

## House rules

- **Use what exists before writing CSS.** Almost every page is built from
  the components below. A new class needs a reason a reviewer would accept,
  and it goes in `console_chrome.html`, never in a page's own `<style>`.
- **No coloured left-border accents.** A callout or highlighted card is a
  hairline border (`1px solid var(--rule)`) plus a tint
  (`var(--accent-soft)`), like `.banner` and `.confirm-card`. Never a thick
  coloured stripe down one side.
- **No em or en dashes in copy.** Use a full stop, a comma, a colon or
  brackets. This applies to button labels, ledes and help text alike.
- **The brand is the console's name, never a literal.** Templates print
  `{{.Brand}}`; copy that names the console takes it as a parameter (see
  `copyText(..., "console", p.Brand)` in `authcli.go`). A mockup may show
  the name from the kit's header, but the template must not hard-code it.
- **Fields are 16px on touch screens.** `console_chrome.html` already sets
  this for `pointer: coarse`. Do not override `font-size` on an input
  below 16px, or iOS zooms the page in when the field takes focus.
- **Check 390 px wide.** Every mockup and every new page is looked at at
  390 px and at desktop width before review. Tables scroll inside
  `.tablewrap`; nothing else should scroll sideways.
- **JavaScript is optional.** Every page works with scripts off: forms
  post, `<details>` opens. Scripts only add (spinners, filters, Escape to
  close).
- **Neutral examples.** Account `shop`, app `shop`, person
  `you@example.com`, host `shop.example.com`. Never a real tenant's name.
- **Copy goes through review.** User-facing strings in a mockup are a
  draft; they are approved through the copy-review skill before they land
  in a template.

## Page head

Every page opens with one. The eyebrow names the context in mono caps, the
`h1` names the page, the lede says in one sentence what the page is for.

```html
<div class="pagehead">
  <p class="eyebrow">Account · shop</p>
  <h1>Account settings</h1>
  <p class="lede">What the account is called, and how it ends.</p>
</div>
```

Use it on every page, once, at the top of `<main>`. Do not put actions or
chips inside it; put those in a `.sectionhead` below. Leave out the lede
rather than writing one that repeats the `h1`.

## Section head

An `h2` with an action at its right, wrapping under it on a phone.

```html
<div class="sectionhead">
  <h2>Running</h2>
  <form method="post" action="/a/shop/apps/shop/restart" class="inline">
    <input type="hidden" name="csrf" value="mockup">
    <button type="submit" class="btn-sm btn-secondary">Restart</button>
  </form>
</div>
```

Use it when a section has one or two actions that act on the whole
section. A section with no action is a plain `<h2>`.

## Text: small, muted, error

```html
<p class="lede">One sentence under a heading, in the muted tone.</p>
<p class="small">Supporting detail: a hint, a timestamp, a footnote.</p>
<p class="error">That name is taken. Try another.</p>
<label class="visually-hidden" for="app-name">App name</label>
```

`.small` is the console's muted text; use it for anything secondary. Do
not invent a `.muted` class or set `color` inline. `.error` is for a
failure the reader must act on, right beside the thing that failed.
`.visually-hidden` labels a field whose meaning the layout already shows.

## Banner

A one-line notice at the top of `<main>`, in the accent tint.

```html
<p class="banner">Created app shop. Ship a release to see it running.</p>
<p class="banner"><a href="/a/shop/billing">Keep your apps running past the trial</a></p>
```

Use it for the result of what the reader just did, or a plan notice. Not
for errors in a form (use `.error` by the field), and not for permanent
page content. One banner at a time where you can.

## Buttons

```html
<button type="submit">Create app</button>
<button type="submit" class="btn-secondary">Cancel</button>
<button type="submit" class="btn-sm">Rename</button>
<button type="submit" class="btn-sm btn-secondary">Restart</button>
<button type="submit" class="btn-danger">Roll back to v41</button>
<a class="btn" href="/a/shop/apps/new">Create app</a>
<a class="btn btn-secondary" href="/a/shop/">Back to apps</a>
<button type="submit" class="linkish">Sign out</button>
<button type="submit" class="linkish danger">Remove</button>
```

- A bare `<button>` is the primary, filled action. One per view.
- `.btn` makes a link look like a button; use it when the action is a
  navigation (`<a>`), never a `<button>` inside a link.
- `.btn-secondary` is for the other choices beside a primary.
- `.btn-sm` is for actions in a row, a table cell or a section head.
- `.btn-danger` is for the button that actually does something hard to
  undo: the typed-name delete button in settings, or the button on a
  confirm card. Not for a button that only opens a confirm step.
- `.linkish` is a button that reads as a link, for low-weight actions in
  menus and tables; add `.danger` when it removes something.

### Busy buttons

```html
<form method="post" action="/a/shop/apps/new">
  <input type="hidden" name="csrf" value="mockup">
  <button type="submit" data-busy>Create app</button>
</form>
```

`data-busy` on a submit button stops a double press and shows a spinner
for at least 650 ms (the script in `layout.html`). Use it on any submit
that takes more than a moment. With scripts off the form submits as
normal.

## Chips

Short status labels inside a sentence or a table cell.

```html
<div class="chips">
  <span class="chip chip-env">production</span>
  <span class="chip chip-canary">canary</span>
  <span class="chip chip-health-ok">Healthy</span>
  <span class="chip chip-health-attention">Needs attention</span>
  <span class="chip chip-health-unknown">No data</span>
  <span class="chip chip-health-notdeployed">Not deployed</span>
  <span class="chip chip-stale">stale</span>
  <span class="chip chip-expired">expired</span>
  <span class="chip chip-prod">outage</span>
  <span class="chip chip-up">+12%</span>
  <span class="chip chip-down">-4%</span>
</div>
```

- `.chip-env` is neutral and sits on every row; use it for labels that are
  always there.
- `.chip-canary` is the accent outline: something worth noticing, not
  wrong.
- The `.chip-health-*` set draws as a status lamp, with no pill. New pages
  use `.lamp` (Status lamps, below).
- `.chip-stale` and `.chip-expired` are the warning outline: trust this
  less. `.chip-prod` is the only filled red chip; keep it for a real
  outage.
- `.chip-up` and `.chip-down` are deltas beside a number.

Do not use a chip as a button, and do not put more than two or three in
one row.

## Tiles and stat tiles

```html
<section class="tiles stat-tiles" aria-label="Vital statistics">
  <a class="tile" href="/a/shop/apps/shop/instances">
    <h2>Running</h2>
    <p class="tile-value">2 of 2</p>
    <p class="tile-detail">copies reporting</p>
  </a>
  <div class="tile">
    <h2>Requests</h2>
    <p class="tile-value">1,204</p>
    <p class="tile-detail">last 24 hours</p>
  </div>
</section>
```

`.tiles` is a wrapping row of cards; add `.stat-tiles` for an even grid of
numbers (each tile at least 17rem). A tile's `h2` is the mono caps label,
`.tile-value` is the number, `.tile-detail` is one muted line under it. Make
the tile an `<a>` when it leads to the page with the detail. Use tiles for
three to six headline numbers at the top of a page, not for lists of
things (that is a table).

```html
<div class="tile tile-warn">
  <h2>Restore test</h2>
  <p class="tile-value">Failed</p>
  <p class="tile-detail"><time datetime="2026-11-12T03:12:00Z">today at 03:12 UTC</time></p>
</div>
```

Add `.tile-warn` to a tile whose value is a problem (a failed restore
test, a failure count above zero): the value takes the warning colour at
its full size. Don't put a chip in the value instead: a chip is smaller
and quieter than a plain value, so a failure would read weaker than the
success beside it.

## Tables

```html
<div class="tablewrap">
<table>
  <tr><th>Name</th><th>Region</th><th>Status</th></tr>
  <tr><td><a href="/a/shop/apps/shop">shop</a></td><td><code>eu-west-1</code></td><td><span class="chip chip-health-ok">Healthy</span></td></tr>
</table>
</div>
```

Every table sits in a `.tablewrap`: it gives the card edge and scrolls the
table sideways on a narrow screen instead of the page. Put identifiers in
`<code>`. Keep row actions to `.btn-sm` or `.linkish` buttons in the last
cell, and give that cell and its heading `class="act"` so the actions sit at
the table's right edge. A list of two or three facts reads better as a paragraph than as a
table.

## Toolbar

Filters above a table or log.

```html
<form class="toolbar" method="get" action="/a/shop/apps/shop/logs">
  <label>Window <select name="since"><option>1 hour</option><option>24 hours</option></select></label>
  <input type="search" name="q" placeholder="Filter">
  <button type="submit" class="btn-sm">Show</button>
</form>
```

Use it for GET filters only. A form that changes something is a
`.settings-row`.

## Forms

### Sign-in style form

A single prominent field with its button, stacking on a phone.

```html
<form class="signin" method="post" action="/accounts/new">
  <input type="hidden" name="csrf" value="mockup">
  <label class="visually-hidden" for="account-name">Account name</label>
  <input id="account-name" type="text" name="name" placeholder="shop" autofocus>
  <p class="small">a-z, 0-9 and hyphens. It appears in your URLs.</p>
  <button type="submit">Create account</button>
</form>
```

Use it when the page exists to collect one thing (an email, a name).

### Settings rows

A label, a control and a button on one line.

```html
<form method="post" action="/a/shop/apps/shop/rename" class="settings-row">
  <input type="hidden" name="csrf" value="mockup">
  <label for="rename-to">New name</label>
  <input type="text" id="rename-to" name="to" placeholder="new-name" required>
  <button type="submit" class="btn-sm">Rename</button>
</form>
```

Use one row per setting, each its own form, so a change saves one thing.
Settings pages use the side-nav layout:

```html
<div class="settings-layout">
  <nav class="settings-nav" aria-label="Settings">
    <a href="/a/shop/apps/shop/settings" aria-current="page">General</a>
    <a href="/a/shop/apps/shop/settings/placement">Placement</a>
  </nav>
  <div class="settings-content">
    <h2>General</h2>
    <p class="small">Settings for this app.</p>
    <h2 class="danger-head">Delete this app</h2>
    <p class="small">Deleting puts shop in the account's trash, where it can be restored for 30 days.</p>
    <form method="post" action="/a/shop/apps/shop/delete" class="settings-row">
      <input type="hidden" name="csrf" value="mockup">
      <label class="visually-hidden" for="delete-confirm">Type the app's name to confirm</label>
      <input type="text" id="delete-confirm" name="confirm" placeholder="type shop to confirm" autocomplete="off" required>
      <button type="submit" class="btn-sm btn-danger">Delete shop</button>
    </form>
    <p class="small">Confirms with your passkey.</p>
  </div>
</div>
```

The destructive section goes last, under an `h2.danger-head`. Deletion
is confirmed in place: the reader types the name, presses the red
button, then confirms with their passkey (the server checks
`confirm=<name>`). It does not go through a confirm card.

### A document to read, and a form that accepts it

A long text the reader must read before they accept it (the data
processing agreement in account settings), in a bordered box that scrolls,
then a form of several fields stacked one per line: each label above its
field, fields full width up to 32rem.

```html
<h3>Data processing agreement, version 1</h3>
<div class="agreement"><p>The agreement's text, as published.</p>
</div>
<form class="dpa-form" method="post" action="/a/shop/dpa/accept">
  <input type="hidden" name="csrf" value="mockup">
  <h3>Who is accepting it</h3>
  <p class="small">These details go into the agreement as the customer.</p>
  <label for="dpa-legal-name">Company's legal name</label>
  <input type="text" id="dpa-legal-name" name="legal_name" placeholder="Shop Limited" required>
  <p class="error" id="dpa-legal-name-err">Fill this in.</p>
  <label for="dpa-address">Registered address</label>
  <textarea id="dpa-address" name="address" rows="3" required></textarea>
  <button type="submit">Accept the agreement</button>
  <p class="small">You accept it for the company named above.</p>
</form>
```

A field's error is a `p.error` straight after the field. Use `.dpa-form`
only where one form collects several related details at once; a single
setting is a settings row.

### Keeping chrome off the paper

A page meant to be printed (the data processing agreement record) hides
what is not the document. Its content sits in a `.dpa-record` wrapper, and
while that wrapper is on the page, print drops the console header; the
shared header markup does not change. Any row of buttons or links on the
page carries `no-print`. Neither changes anything on screen.

```html
<div class="dpa-record">
  <p class="no-print"><button type="button" onclick="window.print()">Print this record</button></p>
</div>
```

### Variable rows and the save bar

A list of named values edited in place: one compact row per variable, an
Edit that opens the change controls under it, an add row, and a save bar
that appears only while something is staged. The app settings page's
Environments section is built from it.

```html
<form method="post" action="/a/shop/apps/shop/settings/environments">
  <input type="hidden" name="csrf" value="mockup">
  <h3 class="envhead">All environments</h3>
  <p class="small">Used by shop.example.com</p>
  <div class="tablewrap">
  <ul class="envvars">
    <li><details class="envvar"><summary><code class="envvar-name">LOG_LEVEL</code><span class="envvar-value">info</span><span class="envvar-edit"><span class="envvar-when-closed">Edit</span><span class="envvar-when-open">Close</span></span></summary>
      <div class="envvar-panel settings-row">
        <label class="visually-hidden" for="val.default.LOG_LEVEL">New value for LOG_LEVEL</label>
        <input type="text" id="val.default.LOG_LEVEL" name="val.default.LOG_LEVEL" value="info" autocomplete="off">
        <button type="submit" class="linkish danger" name="op" value="remove:default.LOG_LEVEL">Remove</button>
      </div>
    </details></li>
    <li><div class="envvar-row"><code class="envvar-name">WEBHOOK_SECRET</code><span class="envvar-value"><span class="chip chip-canary">New secret</span></span><button type="submit" class="linkish" name="op" value="undo:default.WEBHOOK_SECRET">Undo</button></div></li>
  </ul>
  </div>
  <div class="settings-row addvar">
    <label class="visually-hidden" for="add.default.name">Name</label>
    <input type="text" id="add.default.name" name="add.default.name" placeholder="NAME" autocomplete="off">
    <label class="visually-hidden" for="add.default.value">Value</label>
    <input type="text" id="add.default.value" name="add.default.value" placeholder="Value" autocomplete="off">
    <label class="small"><input type="checkbox" name="add.default.secret" value="1"> Secret</label>
    <button type="submit" class="btn-sm btn-secondary" name="op" value="add:default">Add</button>
  </div>
  <p class="small">Secrets are sealed in your browser. Nobody can read them back, only replace them.</p>
  <div class="savebar">
    <p class="small">1 change: new secret WEBHOOK_SECRET in All environments.</p>
    <div class="actions">
      <button type="submit" class="linkish" name="op" value="discard">Discard</button>
      <button type="submit" class="btn-sm" name="op" value="save">Save</button>
    </div>
  </div>
</form>
<div class="tablewrap">
<ul class="envvars outcomes">
  <li><div class="envvar-row"><span class="envvar-name">shop.example.com</span><span class="envvar-value"><span class="chip chip-health-ok">Updates itself</span></span></div></li>
</ul>
</div>
```

- `.envhead` is a group's plain heading; the `.small` line after it is its
  muted subtitle. No table header.
- A row is a `details.envvar` while it can be edited and a plain
  `.envvar-row` once it is staged (a chip says how, and Undo takes it
  back). `.envvar-value` is right-aligned and truncates; a secret shows a
  quiet `small` "Sealed", never a value.
- `.addvar` is one line on a desktop and wraps to two at 390 px with the
  checkbox beside the value. Its inputs are matched by `name` ending in
  `.name` and `.value`.
- The summary's `.envvar-edit` holds two spans, `.envvar-when-closed`
  (Edit) and `.envvar-when-open` (Close); CSS on `.envvar[open]` shows one.
- `.savebar` sticks to the bottom of the screen. It is in the form always,
  `hidden` until something is staged or a panel is edited (a small script
  un-hides it); with scripts off a `<noscript>` rule shows it. Discard is a
  `linkish` beside the Save button.
- `.outcomes` turns the same rows into a host list with a chip each, for
  what happened after a save.

## Doorway card

A page a person passes through on their own, outside an account: sign-in,
a code, an approval, a result. It is one centred card under the console's
name, with one `h1` and one primary button. Open it with
`{{template "door_top" .}}` and close it with `{{template "door_bottom" .}}`
(`templates/door.html`) in place of `top` and `bottom`.

```html
<h1>Approve a sign-in</h1>
<p class="error">That code has expired.</p>
<div class="door-match"><code>WXYZ-4823</code><p>Same code on your terminal?</p></div>
<dl class="door-facts">
  <div><dt>App</dt><dd><code>shop</code></dd></div>
  <div><dt>Asked by</dt><dd>you@example.com</dd></div>
</dl>
<form method="post" action="/sessions/approve">
  <button type="submit">Approve</button>
  <button type="submit" class="btn-secondary">That wasn't me</button>
</form>
<div class="door-more"><p class="small">A second way on, ruled off below.</p></div>
```

A typed code's field takes `class="door-code"`. Errors go above the form.
The card is neutral unless the deployment sets `CARLOS_CONSOLE_THEME`,
which changes colours, face and mark and never the structure. To look at
every doorway page, run `TestDoorPreview` with `CONSOLE_DOOR_PREVIEW_DIR`
set to a scratch directory.

## Confirm card

The interstitial before a consequential change to what is serving
(promote, roll back, skip the safety delay, retire a canary, restart):
what is about to happen, one button that does it, one link that does not.
It is `templates/confirm_action.html`, filled from a `ConfirmView`
(`confirm.go`).

```html
<div class="pagehead">
  <p class="eyebrow">Confirm · shop</p>
  <h1>Roll back production to v41?</h1>
</div>
<div class="confirm-card">
  <p>production serves v42 now.</p>
  <p>Rolling back re-points it to v41, the version before this one.</p>
  <form method="post" action="/a/shop/apps/shop/rollback">
    <input type="hidden" name="csrf" value="mockup">
    <input type="hidden" name="channel" value="production">
    <input type="hidden" name="target" value="v41">
    <input type="hidden" name="confirmed" value="1">
    <div class="actions">
      <button type="submit" class="btn-danger">Roll back to v41</button>
      <a href="/a/shop/apps/shop/releases">Cancel</a>
    </div>
  </form>
  <p class="small confirm-note">Rollbacks skip the safety delay. It rolls out within a couple of minutes.</p>
</div>
```

Put a `<p class="error">` line in the card when the change carries a
real risk the reader must weigh. Use the card for changes like these, not
as a general-purpose card for page content (that is a `.tile` or plain
sections), and not for deletion (see settings above).

## Waiting for approval card

A promote or rollback that needs more confirmations, at the top of the
app's Releases and Overview tabs (`templates/pending.html`): what is live
now, what would replace it, who proposed it, how many have confirmed and
when it lapses, with Confirm and Reject. Other kinds of pending change
keep the one-line Pending changes list.

```html
<section class="banner pending-promote" id="pending-1">
  <h2>Waiting for approval</h2>
  <div class="handover">
    <div><p class="small">Live now</p><p><code>82baf000-jit</code></p></div>
    <svg class="icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M5 12h14"/><path d="m12 5 7 7-7 7"/></svg>
    <div><p class="small">Proposed</p><p><code>3e1a9c02-jit</code></p></div>
  </div>
  <p class="small">Proposed by you@example.com <time datetime="2026-12-07T14:02:41Z" title="2026-12-07 14:02 UTC">20 minutes ago</time>. 1 of 2 confirmed. Expires in 7 days.</p>
  <div class="actions">
    <form method="post" action="/a/shop/apps/shop/pending/1/confirm" class="inline">
      <input type="hidden" name="csrf" value="mockup">
      <button type="submit" class="btn-sm" aria-label="Confirm making 3e1a9c02-jit live">Confirm</button>
    </form>
    <form method="post" action="/a/shop/apps/shop/pending/1/reject" class="inline">
      <input type="hidden" name="csrf" value="mockup">
      <button type="submit" class="btn-sm btn-secondary" aria-label="Reject making 3e1a9c02-jit live">Reject</button>
    </form>
  </div>
</section>
```

The buttons post to the pending doors, which decide who may confirm or
reject; the card only draws them.

## Heading that says what is true

An app's Overview and Releases, and the apps list, open with a sentence
about the state of things, then what to do about it. `appHead` in
`appstatewords.go` picks the words. It says only what the copies report:
with no readings it says so, and never that all is well.

```html
<div class="pagehead say">
  <div class="say-text"><h1>shop is running v7</h1><p>All 3 live copies report v7. Checked just now.</p></div>
  <div class="acts"><a class="btn btn-secondary" href="https://shop.example.com">Open shop</a></div>
</div>
```

One filled button a page at most, and only when something needs doing.
Every other button is `.btn-secondary`.

## Panels

`.unit` is the flat panel everything on a page sits in. No shadow, no
raised edge. `.slots` lays panels out four, two or one to a row: `.q` takes
a quarter, `.h` a half, and a panel with neither takes the row. On a phone
a quarter becomes a half and a half becomes the row.

```html
<div class="slots">
  <section class="unit h"><div class="unit-head"><h2>Releases</h2><a href="/a/shop/apps/shop/releases">All releases</a></div>
    <ol class="path"><li><b>Edge</b><span class="ver">v8</span><span class="lamp lamp-off">No copies</span><small>Sent today</small></li><li><b>Live</b><span class="ver">v7</span><span class="lamp">3 of 3 copies</span></li></ol></section>
  <section class="unit h"><div class="unit-head"><h2>Running live</h2></div>
    <ul class="rows" role="list"><li><a href="https://shop.example.com">shop.example.com</a><span class="end"><span class="ver">v7</span><span class="lamp">Running</span></span></li></ul></section>
  <a class="unit fact q" href="/a/shop/apps/shop/instances"><h2>Copies running</h2><p>3 <small>of 3</small></p></a>
</div>
```

`.rows` is a list with the state at the right edge (`.end`). `.fact` is one
number a panel. A number nobody could read is a dash with "no data right
now", never a zero.

## Status lamps

One square and one word. The word carries the status; the colour repeats
it.

```html
<span class="lamp">Running</span>
<span class="lamp lamp-wait">Waiting for approval</span>
<span class="lamp lamp-bad">Not responding</span>
<span class="lamp lamp-off">No copies</span>
<span class="lamp lamp-unknown">Not reporting</span>
```

Red is something that should answer and doesn't. A hollow lamp is nothing
there (`.lamp-off`) or nobody can say (`.lamp-unknown`).

## What needs somebody

Shown only when something does. One row a problem: what, where, and the
page that fixes it.

```html
<section class="unit needs" aria-labelledby="needs-title">
  <div class="unit-head"><h2 id="needs-title">One thing needs you</h2></div>
  <ul class="rows" role="list">
    <li><span class="lamp lamp-bad">Not responding</span><span class="why">eu.shop.example.com, in Ireland</span><a class="btn btn-sm btn-secondary" href="/a/shop/apps/shop/instances">Open Running</a></li>
  </ul>
</section>
```

## Version rows

The Releases tab's Versions panel says what each build is to the app: its
version, when it was built, where it is, and one action. The live version
has a lamp in place of the action.

```html
<section class="unit"><div class="unit-head"><h2>Versions</h2><span class="soft">Newest first</span></div>
<ol class="rows versions" role="list">
  <li id="version-v8"><span class="ver">v8</span>
    <div class="about"><p>Faster checkout</p><p class="marks"><span class="chip chip-env">Beta</span></p></div>
    <span class="when soft"><time datetime="2026-12-07T11:26:16Z" title="2026-12-07 11:26 UTC">3 hours ago</time></span>
    <div class="do"><button type="submit" class="btn-sm btn-secondary">Make live</button></div></li>
</ol></section>
```

Use `.chip-env` for the steps a version is on. Show a Kind only when the
page holds more than one kind.

## Settings

What the setting is on the left, its control on the right, one Save under
them. On a phone the control goes underneath.

```html
<form class="unit" method="post">
  <div class="unit-head"><h2>New versions</h2></div>
  <fieldset class="field"><div><h3>Changing over</h3><p>What happens to the old version while the new one starts.</p></div>
    <div class="radios"><label><input type="radio" name="swap" checked><b>Overlap</b><span>The old version keeps running until the new one is ready.</span></label></div></fieldset>
  <div class="save"><button type="submit">Save</button></div>
</form>
```

## Done page

A whole page saying something finished, with where to go next. It
replaces the page that started the action.

```html
<section class="done" aria-labelledby="done-title">
  <span class="done-mark"><svg class="icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M20 6 9 17l-5-5"/></svg></span>
  <h1 id="done-title">You're on Personal</h1>
  <p class="done-lede">Your apps keep running past the trial.</p>
  <p class="done-room">You have room for 3 more apps.</p>
  <p class="done-actions">
    <a class="btn btn-secondary" href="/a/shop/billing">See packs</a>
    <a class="btn" href="/a/shop/">Go to your apps</a>
  </p>
</section>
```

Use it for the end of a flow the reader will remember (a purchase, a
claim). For an ordinary save, redirect back with a `.banner` instead.

## Tabs

The app's section bar. `aria-current` marks where you are.

```html
<nav class="tabs" aria-label="App sections">
  <a href="/a/shop/apps/shop" aria-current="page">Overview</a>
  <a href="/a/shop/apps/shop/releases">Releases</a>
  <a href="/a/shop/apps/shop/logs">Logs</a>
  <a href="/a/shop/apps/shop/settings">Settings</a>
</nav>
```

Tabs are navigation between pages, each its own URL. They are not a
client-side switcher for content on one page. On a phone the app's tabs
are hidden and the page has a back link; draw the 390 px view that way.

## Code, commands and logs

```html
<p>Run <code>carlos ship --app shop --version v1</code> from your project.</p>
<pre><code>carlos ship --app shop --kind static --version v1</code></pre>
<div class="term" role="log" aria-label="Log output" tabindex="0">
<div class="tl"><span class="tl-t">12:04:31</span> <span class="tl-s">stdout</span>  <span class="tl-m">listening on :8080</span></div>
<div class="tl tl-warn"><span class="tl-t">12:04:33</span> <span class="tl-s">stderr</span>  <span class="tl-m">slow request</span><span class="tl-f"> path=/cart</span></div>
</div>
```

Inline `<code>` for names, hosts and short commands in a sentence. A
`<pre><code>` block for a command the reader copies. `.term` only for
streaming output that mirrors the CLI (logs); each line is a `.tl` with
`.tl-t` time, `.tl-s` stream, `.tl-m` message and optional `.tl-f` fields,
and `.tl-warn` or `.tl-error` on the line for its level.

## Disclosure

Deeper detail behind an opt-in, so the page leads with the summary.

```html
<details class="reveal">
  <summary><h2>Older releases</h2></summary>
  <div class="tablewrap"><table><tr><th>Version</th></tr><tr><td><code>v1</code></td></tr></table></div>
</details>
```

Use it for the long tail of a page (history, raw detail), not to hide
something the reader needs to finish a task.
