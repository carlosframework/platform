# Console mockup kit

`shell.html` is a real console page with nothing in it: the header,
account switcher and profile menu of a signed-in account, every stylesheet
inlined, and an empty `<main>`. Draw a console mockup inside it and it
looks like the console, because it is the console's own CSS. A wireframe
in its own styles looks like a prototype and will be sent back.

The fixture is neutral: account `shop`, signed in as `you@example.com`.

## Make a mockup

1. Copy the shell to your scratch directory, never into the repo:

   ```sh
   d=$(mktemp -d); cp docs/console-mockup-kit/shell.html "$d/first-run.html"
   ```

2. Replace the line `<!-- MOCKUP CONTENT -->` inside `<main>` with your
   page. Build it from the components in `docs/console-styleguide.md`:
   start with a `.pagehead`, use the existing classes, and add no CSS
   unless the guide has nothing that fits. If you must add some, put it in
   one `<style>` block just inside `<main>` so a reviewer can see exactly
   what is new.

3. Look at it at 390 px and at desktop width, light and dark:

   ```sh
   for w in 390 1280; do
     chromium --headless=new --disable-gpu --hide-scrollbars \
       --virtual-time-budget=2000 --user-data-dir="$d/profile" --window-size=$w,2000 \
       --screenshot="$d/first-run-$w.png" "file://$d/first-run.html"
   done
   ```

   For the dark screenshot, add `data-theme="dark"` to the `<html>`
   element of a copy and shoot that. Read the PNGs and fix anything that
   wraps badly, overflows sideways or crowds at 390 px before anyone else
   sees it.

4. Show it through the brainstorming visual companion as a **full
   document**: the file starts with `<!doctype html>`, so the companion
   serves it as it is instead of wrapping it in its own frame and CSS.
   Bind the companion to `127.0.0.1` or this machine's Tailscale address,
   never `0.0.0.0`.

5. Delete the scratch directory when the review is done.

## Keep the shell current

The shell is generated from the templates, so it goes stale when the
console's CSS or header changes. Regenerate it with:

```sh
make console-mockup-kit
```

That runs `TestConsoleMockupKit` in `internal/console`, which signs in to
a fixture console, renders the account's home page and writes the shell
here. The output is deterministic, so a diff means the console really
changed. Commit the regenerated file with the change that caused it.
