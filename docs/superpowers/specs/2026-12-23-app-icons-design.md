# App icons

Discussion 506. Approved by Paul, 2026-12-23. The look: the app's own icon, with the small eyes
mark inset at its bottom-right corner. An app without an icon keeps the
full-size mark.

## What it is for

People recognise their apps by picture in the apps list and at the top of an
app's pages. Most apps already declare an icon for browsers and phones, so
most owners should have to do nothing.

**Goals:** the right picture without setup; a way to set one by hand; no
slower pages; no app woken, slowed or failed because of an icon.
**Not goals:** icons on public pages, per-environment icons, animation.

## Approaches

1. **Console fetches in the background, stores a small PNG in its own
   database (chosen).** One place decides, pages read the icon with the row
   they already read, and there are no new storage requests.
2. The box that starts the release fetches it. It knows the exact moment, but
   every box would need a parser for untrusted files and a new report.
3. The browser loads the app's favicon directly. No work, but it wakes
   sleeping apps, leaks who looks at what, and breaks on private apps.

## Which icon

1. Set by hand (Settings or CLI).
2. Found on the app's front page: `apple-touch-icon`, then the largest square
   web manifest icon, then `<link rel="icon">`, then `/favicon.ico`.
3. The eyes mark.

## Finding it

- A console worker looks at each app once per live version. The look is asked
  for by a page that has just read the app's copies (the apps list, the
  Overview, Check again) and found one awake on that version
  (`copyTally.serves`), or a static site's release at least two minutes old.
  No page waits, and finding icons reads nothing from storage of its own: a
  pass over every app would have. The cost is that an icon appears on the page
  after the first one that shows the app.
- **Not waking apps.** An app that sleeps when idle is asked only within two
  minutes of the reading that said it was awake; a look still under way then
  stops. Boxes send readings every
  five minutes, so some page views ask for nothing and a later one does.
  Nothing can ask an address without waking what is behind it, so an app that
  fell asleep in those two minutes is woken by its look: at most once for each
  try, and an app whose icon is found is not asked again on that version.
- Skipped: workers, apps behind a password or sign-in gate, unclaimed demos,
  and apps with an icon set by hand.
  Settings does not offer Check again where every address is skipped.
- A version rolled back to is not asked again when the icon is from it.
- One app at a time. A failure is owed another try after 10 minutes and after
  an hour, then left until the next version. The last found icon stays.
- The request goes to the app's public address like any visitor's, with no
  cookies or credentials and a user agent the visit counts treat as a bot.
- Limits: public addresses only, checked at connect time (the guarded client
  the alert webhooks use); HTTPS only; three redirects, each checked again;
  5 seconds; 256 KB of page, 64 KB of manifest, 512 KB of image; at most three
  candidates.

## Making it safe

- Accepted: PNG, JPEG, GIF (first frame), WebP, ICO. The size is read before
  decoding, and more than 2048 px a side is refused.
- **SVG** (Paul, 2026-12-23: use the converter we have) is drawn by the PDF
  engine, whose `forms/chromium/screenshot/html` returns a PNG. The SVG goes in
  as an `<img>`, where it can run no script and load nothing, on a box already
  fenced for untrusted pages. The PNG that comes back is treated like any other
  icon. The image resizer cannot do this: it passes SVG through. With no engine
  (`CARLOS_PDF_ADDR` unset) or a busy one, the next candidate is used, and a
  hand-set SVG is refused with a reason.
- Every icon is decoded, scaled to 96 px and written out again as PNG. The
  original bytes are never stored or served.
- Served from the console at a members-only address with the content hash in
  it, `image/png`, `nosniff`, cached privately by the browser.

## Setting it by hand

- Settings has an Icon row: the current picture, where it came from, Upload,
  Remove, and Check again.
- `carlos apps icon set <app> <file>` and `remove <app>`, over an API of their
  own. Check again is in Settings only.
- The same roles that may change the app's other settings. Each change is in
  Activity.
- New wording goes through copy review before it ships.

## Storage

One row per app and source in the console database: the PNG (24 KB at most),
its hash, the source address, the version it was found on, the last try and
its result. It moves with a rename, stays in the Trash and goes with a purge.

## Order of work

1. Storage, image handling, setting by hand, and the pages showing it.
2. Finding it automatically.

Each is reviewed and merged on its own. Tests cover hostile images, redirects
to private addresses, a sleeping app never being requested, and that the
pages make no request to an app.
