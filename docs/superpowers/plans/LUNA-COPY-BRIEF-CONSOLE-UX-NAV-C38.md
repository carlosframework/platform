# Copy review brief: one row, NAV-C38 (delegated by Paul, 2026-10-25)

Second pass on one row. Read `docs/superpowers/plans/LUNA-COPY-BRIEF-CONSOLE-UX-NAV.md`
and follow its house rules and context. The deck is
`docs/superpowers/plans/2026-10-25-console-ux-nav-copy.md`; this pass is about
NAV-C38 only.

## The row

NAV-C38, the Overview tab's safety delay line when the delay is off and the
app looks like it is serving real users. Every app sees it, including apps
with one channel, so it must not use the words "promote", "promoted",
"channel" or "ladder".

- Old text: Safety delay: off — new versions go live as soon as they're promoted. This app looks like it's serving real users — consider turning it on, on Release history.
- Your first-pass text: Safety delay: off. New versions go live straight away. This app looks like it's serving real users. Consider turning it on from Releases.

## The problem to fix

Your first-pass text drops the trigger. In the old text a version goes live
"as soon as it's promoted", meaning when a person acts on it. "Go live
straight away" reads as if new versions go live automatically, which is
wrong. The condition must stay: a version goes live when someone makes it
live, and with the delay off nothing holds it back.

The console's own button for this action reads "Make v3 live" (the version
number varies), and the owner-only note reads "Only an account owner can make
it live." Use that wording for the action.

## What to do

Give a corrected text for the first two sentences that keeps the condition,
uses no em dash, no "promote", no "channel", no "ladder", keeps "Safety delay:
off." as the start, and keeps the last two sentences as they are. Then say
plainly whether you keep the condition ("KEEP") or think it should go
("DROP"), with one line of why.

## Output

Markdown:
1. A one-row table: `ID | current | new | why`, where current is your
   first-pass text.
2. A line `Condition: KEEP` or `Condition: DROP`, and a one-line reason.
