# Edge image resizing: copy record

Every user-facing string plan 1 of edge image resizing writes (spec `2026-11-10-edge-image-resize-design.md` §3 to §5, §11 and §12): the flag help, the grammar refusals, the console's refusals, the `carlos images` sentences, the status columns and the docs prose. Plan 2 adds IMG-29 to IMG-40. IMG-41 is plan 1's, added later. The gate is `approved_image_resize_copy_test.go` at the repo root, in the asset copy record's format: one table per heading, columns id, file, text, status.

The rules are the asset copy record's (`2026-10-24-edge-asset-cache-copy.md`):

- A row is `pending` until Paul approves it in the copy review (the `copy-review` skill). His edits are applied to the text here verbatim and the row becomes `approved`.
- No pending string reaches code or docs. The task that writes a row's text adds its id to `imageResizeCopyBuilt` in the same commit, and from then on the gate fails unless the row is `approved` and its text is in the file it names.
- In a Go file the text is one string literal, or one `fmt.Sprintf`, `fmt.Errorf` or `errors.New` format, equal to the row with a format verb where the row has a `<placeholder>`. No trailing newline inside the literal. A row that spans lines writes `\n` for the line break and `\t` for a tab between table columns.
- A table cell holds one line, so a row's text writes a paragraph break as `\n\n`. In `docs/site/cli.md` each paragraph of a row is one line.
- Two rows are checked part by part, each part (cut at `\n\n`) on its own: IMG-25, whose column heads and `no key` cell are separate literals in `assets_cli.go`, and IMG-27, whose first paragraph sits under `carlos ship` and second under `carlos deploy`.
- No em dashes. A full stop and a new sentence instead, continuing in lower case. Docs prose keeps the CLI page's sentence case.
- No tenant names. Examples use `shop`, `/media/` and the sizes 48, 80, 112 and 160.

Placeholders: `<app>` an app name; `<size>` an image size as the person typed it; `<version>` a release version; `<kid>` and `<previous kid>` image key ids; `<parts>` what a key change did not reach, `config` and the hostnames left unchanged, comma-separated; `<command>` the command that finishes a key change, `carlos images key --app <app>` after a mint or rotation and the same with `--delete` after a delete; `<hosts>` a comma-separated list of hostnames; `<flag>` a flag name such as `--w`; `<max>` that flag's upper bound (4096 for `--w` and `--h`, 100 for `--q`); `<path>` a source path as the person typed it.

## Flags (task 4)

| id | file | text | status |
|---|---|---|---|
| IMG-1 | cli.go (also deploy.go, from the same constant) | pixel sizes a page may resize images in your asset folders to without a signed URL, for example 48,80,112,160. up to 8 sizes, each 16 to 4096 | approved |
| IMG-2 | deploy.go | ship with no image sizes, ignoring any saved in .carlos/config | approved |
| IMG-8 | deploy.go | --image-sizes and --no-image-sizes cannot be used together. pick one. | approved |

## Grammar and refusals (task 4)

| id | file | text | status |
|---|---|---|---|
| IMG-3 | internal/release/assets.go | declare 1 to 8 image sizes, for example 48,80,112,160. | approved |
| IMG-4 | internal/release/assets.go | image size <size> must be from 16 to 4096 pixels. | approved |
| IMG-5 | internal/release/assets.go | image size <size> is listed twice. list each size once. | approved |
| IMG-6 | cli.go | image size <size> is not a whole number. write sizes in pixels with commas between, for example 48,80,112,160. | approved |
| IMG-7 | internal/release/assets.go | image sizes need an asset folder to resize from. declare the folder your images are in with --assets, for example /media/. | approved |
| IMG-9 | deploy.go | ignoring the image sizes saved in .carlos/config, because a static site has no asset folders to resize from. | approved |
| IMG-10 | internal/console/apiship_assets.go | version <version> was already shipped with different image sizes. ship a new version to change them. | approved |
| IMG-11 | apimode.go | this console is older than --image-sizes and stored the release without your image sizes, so pages could not ask for resized images without a signed URL. nothing was promoted. update the console, then ship again under a new version. | approved |

## Console: image keys (task 6)

| id | file | text | status |
|---|---|---|---|
| IMG-16 | internal/console/apiimages.go | <app> has no image key to rotate. run carlos images key --app <app> to create one. | approved |
| IMG-17 | internal/console/apiimages.go | <app> runs on a fleet with its own secrets key, so it cannot have an image key yet. nothing was changed. unsigned URLs at the sizes it declares still work. | approved |
| IMG-28 | internal/console/apiimages.go | these instances of <app> use an environment a team scope owns, which the image key cannot reach yet: <hosts>. nothing was changed. unsigned URLs at the sizes it declares still work. | approved |
| IMG-41 | internal/console/apiimages.go | image keys are not available on this console yet. | approved |

## CLI: carlos images key and rotate-key (task 14)

Paul approved these four as labelled lines on 2026-12-14, after the UX pass; they replace the sentences approved on 2026-11-10. `\t` is a column, aligned as printed.

| id | file | text | status |
|---|---|---|---|
| IMG-12 | images_cli.go | key\t<kid>\tnew\nnext\trestart <app> to load CARLOS_IMAGE_KEY | approved |
| IMG-13 | images_cli.go | key\t<kid>\tnew\nprevious\t<previous kid>\taccepted until the next rotation\nnext\trestart <app> to load CARLOS_IMAGE_KEY | approved |
| IMG-14 | images_cli.go | image keys\tdeleted\nsigned URLs\tstop within about a minute (an hour on a server that can't reach the platform)\nunsigned URLs\tkeep working at declared sizes | approved |
| IMG-15 | images_cli.go | key\t<kid>\tincomplete\nnot updated\t<parts>\nfinish with\t<command> | approved |
| IMG-24 | apimode_images.go | this console predates `carlos images` (deploy a console built from current main) | approved |

## CLI: carlos images url (task 14)

| id | file | text | status |
|---|---|---|---|
| IMG-18 | images_cli.go | this URL is not signed, and <app> only allows unsigned URLs at the sizes it declares, with no quality or format, so servers will refuse it. set CARLOS_IMAGE_KEY to sign it, or add the size to --image-sizes and ship again. | approved |
| IMG-19 | images_cli.go | CARLOS_IMAGE_KEY is not an image key. it should hold the value your app receives: a key id, a dot, then the key. unset it to print an unsigned URL. | approved |
| IMG-20 | images_cli.go | say how big to make the image with --w, --h or both. | approved |
| IMG-21 | images_cli.go | --fit cover needs both --w and --h, because it fills that exact box and crops the rest. | approved |
| IMG-22 | images_cli.go | <flag> must be <allowed>. | approved |
| IMG-23 | images_cli.go | the source path <path> must start with / and be clean, with no doubled slashes and no . or .. parts, for example /media/avatar.jpg. | approved |

## CLI: carlos images, the rest (task 14)

Approved unedited on 2026-12-14.

| id | file | text | status |
|---|---|---|---|
| IMG-42 | images_cli.go | key\t<kid>\tunchanged\nnext\trestart <app> if it has not loaded CARLOS_IMAGE_KEY | approved |
| IMG-43 | images_cli.go | image keys\tpartly deleted\nnot updated\t<parts>\nfinish with\t<command> | approved |
| IMG-44 | images_cli.go | instances the console could not list | approved |
| IMG-45 | images_cli.go | usage: carlos images <key\|rotate-key\|url> [flags]\n\n  key        --app <a> [--delete] [flags]\n                  create the key the app signs image URLs with, or finish a\n                  key change that stopped part way. --delete removes the keys\n  rotate-key --app <a> [flags]\n                  make a new key. URLs signed with the previous key keep\n                  working until the next rotation\n  url        --app <a> --w <px> [--h <px>] [--fit cover] [--q <n>] [--f <format>] <path>\n                  print the URL of a resized image, signed when\n                  CARLOS_IMAGE_KEY is set\n\n  --account    <a>       account (sqid or name; default: your only account)\n  --account-id <id>      account sqid, matched as a sqid ONLY\n  --console    <origin>  console to act through (default: the only logged-in one)\n\nkey and rotate-key need you to be signed in (carlos auth login).\n | approved |
| IMG-46 | images_cli.go | remove the app's image keys, so its signed URLs stop working | approved |
| IMG-47 | images_cli.go | width in pixels, 1 to 4096 | approved |
| IMG-48 | images_cli.go | height in pixels, 1 to 4096 | approved |
| IMG-49 | images_cli.go | cover fills the box and crops the rest. inside, the default, fits the whole image in the box | approved |
| IMG-50 | images_cli.go | quality, 1 to 100. needs a signed URL | approved |
| IMG-51 | images_cli.go | avif, webp, jpeg or png, instead of the best format the visitor's browser accepts. needs a signed URL | approved |
| IMG-52 | images_cli.go | app that signs its image URLs with the key | approved |
| IMG-53 | images_cli.go | app that serves the image | approved |
| IMG-54 | images_cli.go | carlos images works through a console, and this shell is in direct bucket mode (CARLOS_DEPLOYMENT_BUCKET or CARLOS_DEPLOYMENT_DIR is set). unset it and run carlos auth login -console <url>. | approved |

## CLI: carlos assets status (task 14)

| id | file | text | status |
|---|---|---|---|
| IMG-25 | assets_cli.go | SIZES\tKEYS\n\nno key | approved |

## Docs (task 14)

| id | file | text | status |
|---|---|---|---|
| IMG-26 | docs/site/cli.md | Manages the key an app signs image URLs with. Servers resize any image under an app's asset folders when a page asks for `/.carlos/img/` followed by the options and the image's path, for example `/.carlos/img/w=80,h=80,fit=cover/media/avatar.jpg`. The sizes the release declares with `--image-sizes` work unsigned. Any other size, a quality or a format needs a URL signed with the app's key.\n\n`carlos images key --app shop` creates the key. The app reads it from `CARLOS_IMAGE_KEY` after its next restart and signs URLs in its own code. Running the command again never changes the key. It finishes anything a run that stopped part way left undone. `carlos images rotate-key --app shop` makes a new key, and URLs signed with the previous one keep working until the next rotation. `carlos images key --app shop --delete` removes both. Servers that can reach the platform stop accepting the app's signed URLs within about a minute, and a server that cannot within an hour. An app on a fleet with its own secrets key, or with an instance on an environment a team scope owns, cannot have a key yet.\n\n`carlos images url --app shop --w 80 --h 80 --fit cover /media/avatar.jpg` prints the URL, signed when `CARLOS_IMAGE_KEY` is set and unsigned otherwise. It starts with `/.carlos/img/`, so it works on every hostname of the app. `--w` and `--h` take 1 to 4096 pixels. `--fit cover` fills the box and crops the rest, where the default fits the whole image inside it. `--q` sets a quality from 1 to 100, and `--f` asks for `avif`, `webp`, `jpeg` or `png` instead of the best format the visitor's browser accepts. `carlos assets status --app shop` shows the image sizes each instance serves and the key ids it holds. | approved |
| IMG-27 | docs/site/cli.md | `--image-sizes 48,80,112,160` lets a page ask for images in your asset folders at those sizes without a signed URL, for example `/.carlos/img/w=80/media/avatar.jpg`. Give 1 to 8 sizes in pixels, each 16 to 4096, with none twice. Unsigned, a page may ask for a width from the list, a square of one of those sizes, or a height from the list on its own, fitted inside or cropped to cover. Any other size, a quality or a format needs a signed URL (see [carlos images](/docs/cli#carlos-images)). The sizes need `--assets`, and they belong to the release as the folders do.\n\n`carlos deploy` takes the same `--image-sizes` flag and passes it to the ship. Save the list as `"imageSizes": [48, 80, 112, 160]` in `.carlos/config` and a bare `carlos deploy` declares it on every release. A flag on the command line replaces the saved list for that run, and `--no-image-sizes` ships with none. A static site ignores saved sizes. `--image-sizes` and `--no-image-sizes` cannot be given together. | approved |
