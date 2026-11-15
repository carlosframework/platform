# `carlos move offline run` and `status`: UX pass (Task 1)

Plan: `docs/superpowers/plans/2026-11-15-offline-move-run.md`. The deck is
`copy-review/strings.json` beside this file (ids OR01 onwards). Strings
already approved and reused verbatim are listed at the end; they are not in
the deck.

## `run`: one line per step, state first

The person watching wants to know three things: is it moving, is it
offline yet, and is it done. So every line leads with the time and the
step, then one short fact. Nothing tells the operator to run a verb,
because `run` runs it.

```
$ carlos move offline run --host shop.example.com --to uk
Moving shop.example.com from eu to uk. Move m-4f2a.
06:12:03Z  stage    sent, accepted
06:12:31Z  stage    1204 of 1204 objects (48.2 of 48.2 MB)
06:12:31Z  stage    sent, accepted
06:12:38Z  stage    1204 of 1204 objects (48.3 of 48.3 MB)
06:12:38Z  start    sent, accepted. Offline from now.
06:12:58Z  seal     sent, accepted
06:13:30Z  waiting  no change for 30 s, woke the boxes
06:13:40Z  flip     sent, accepted
06:13:52Z  open     sent, accepted
06:13:55Z  check    https://shop.example.com/ answered 200
06:13:56Z  finish   sent, accepted
Moved. shop.example.com is served from uk. It was offline for 78 seconds.
```

Between the step lines, the console's own "waiting for" sentence prints
when it changes (server text, as `status` does today), indented two
spaces.

### When it goes back

```
06:24:58Z  limit    offline for 15 min, over the limit. Moving it back to eu.
06:24:58Z  abort    sent, accepted
06:25:20Z  finish   sent, accepted
shop.example.com is back in eu and serving. Nothing was lost.
```

A box failure prints the existing failure sentence (MV-O6/O9), then
"Moving it back to eu." on the `abort` line.

### When it stops for a person (exit 4)

```
06:13:55Z  check    https://shop.example.com/ did not answer within 2 min
shop.example.com is open in uk but not finished. Check the site, then run:
  carlos move offline finish --host shop.example.com
```

### Ctrl-C

```
^C
Moving shop.example.com back to eu. Press Ctrl-C again to stop watching.
^C
Stopped watching. The move is still running. To see where it is, run:
  carlos move offline status --host shop.example.com
```

After open, the first Ctrl-C does not abort:

```
^C
shop.example.com is already served from uk, so the move is not undone. Stopped watching.
```

### Before it starts

```
shop.example.com already has a move in flight (m-4f2a). See where it is, then carry it on:
  carlos move offline status --host shop.example.com
  carlos move offline run --host shop.example.com --resume m-4f2a
```

## `status`: a small dashboard

Before: a headline sentence, then one sentence per item and report. The
state was in the middle of a sentence and the times were not shown.

After: the state as the first word, then label and value pairs, then the
two commands. Item and report lines stay as they are, below, for the
operator who needs them.

```
$ carlos move offline status --host shop.example.com
Copying
  move        m-4f2a, eu to uk
  offline     3 min 12 s, since 06:12:44Z
  this step   41 s
  waiting     every box in uk to report the copy
  forward     carlos move offline flip --host shop.example.com, when ready
  back        carlos move offline abort --host shop.example.com
Item db is checked.
...
```

- `offline` shows only once the move has started (not while staging, not
  for an abandoned stage).
- `waiting` is the console's sentence (server text, not in this deck).
- `forward` is the console's `next`; with no `next` the row is left out.
  `back` shows only when `can_abort` is true.
- Staging keeps its progress line under the block.

State names (first line), one per record state: OR30–OR38.

## Reused, already approved

MoveStartingLine (M-C1, first line of `run`), MovedLine (M-C7),
MovedBackLine (M-C9), sayFailure's MV-O6/O9, sayServed (MV-O7, for
`--no-finish`), sayStaged (MV-O183/185/186), "No move is in flight for
%s.", moveNotRecorded, moveLimited.

## Copy review

All 42 strings approved by Luna under Paul's 2026-10-25 delegation
(2026-11-15). Six were changed: OR02, OR05, OR06, OR21, OR25, OR29. The
approved text is in `copy-review/strings.json` and must be applied
verbatim.
