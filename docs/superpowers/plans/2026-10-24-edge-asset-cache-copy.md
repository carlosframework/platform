# Edge asset cache: copy record

Every user-facing string plan 1 of the edge asset cache writes (spec
`2026-10-24-edge-asset-cache-design.md` §3.1, §3.2 and §6): the flag help,
the grammar refusals, the CLI's sentences, the console's refusals and the
docs prose. The gate is `approved_asset_cache_copy_test.go` at the repo root.
It reuses the moves gate's parser, so the format is the moves record's: one
table per heading, columns id, file, text, status.

The rules:

- A row is `pending` until Paul approves it in the copy review (the
  `copy-review` skill). His edits are applied to the text here verbatim and
  the row becomes `approved`.
- No pending string reaches code or docs. The task that writes a row's
  text adds its id to `assetCacheCopyBuilt` in the gate in the same commit,
  and from then on the gate fails unless the row is `approved` and its
  text is in the file it names.
- In a Go file the text is one string literal, or one `fmt.Sprintf`,
  `fmt.Errorf` or `errors.New` format, equal to the row with a format verb
  where the row has a `<placeholder>`. No trailing newline inside the
  literal. A row that spans lines writes `\n` for the line break and `\t`
  for a tab between table columns.
- A row names one file, the one the gate searches. Where the same sentence
  also appears in another file, the file cell says so in a note after the
  path, and the other file carries the same text.
- A table cell holds one line, so a row's text writes a paragraph break as
  `\n\n`. In `docs/site/cli.md` each paragraph of a row is one line.
- No em dashes. A full stop and a new sentence instead, continuing in lower
  case. Docs prose keeps the CLI page's sentence case.
- Ids are not renumbered. EAC-23 and EAC-24 are plan 3's docs rows, added
  by plan 3 Task 10 under `carlos ship --assets` in `docs/site/cli.md`.
  Paul approved both on 2026-10-25
  (`2026-10-24-edge-asset-cache-copy-approved-plan3.json`).
- Plan 3 Task 12 (discussion #396) added EAC-26, the status table's word
  for published columns the console could not read, and revised EAC-16 to
  say status lists the folders the home server is publishing. Paul
  approved both on 2026-10-25
  (`2026-10-24-edge-asset-cache-copy-approved-plan3.json`).

Placeholders: `<path>` an asset path as the person typed it; `<version>` a
release version; `<host>` an instance's hostname; `<hosts>` a comma-separated
list of hostnames; `<app>` an app name; `<n>`, `<done>` and `<total>` counts.

The grammar the refusals enforce (spec §3.1): each path starts and ends with
`/`, is at most 128 bytes, is clean apart from the trailing slash, and has
none of `%`, `?`, `#`, `*` or `..`. `/` alone is refused. At most 8 paths,
none a prefix of another.

## Flags (plan 1, tasks 2 and 3)

| id | file | text | status |
|---|---|---|---|
| EAC-1 | cli.go (also deploy.go, from the same constant) | a folder your build writes files to, for example /assets/. repeat the flag for up to 8 folders. servers near your visitors may keep copies of the files in them | approved |
| EAC-2 | deploy.go | ship with no asset folders, ignoring any saved in .carlos/config | approved |
| EAC-20 | deploy.go | --assets and --no-assets cannot be used together. pick one. | approved |

## Grammar and refusals (plan 1, tasks 1 to 3)

| id | file | text | status |
|---|---|---|---|
| EAC-3 | internal/release/assets.go | asset path <path> must start and end with /. name the folder your build writes to, for example /assets/. | approved |
| EAC-4 | internal/release/assets.go | asset path / would cache every page on the site. name the folder your build writes to, for example /assets/. | approved |
| EAC-5 | internal/release/assets.go | asset path <path> cannot contain %, ?, #, * or "..". write a plain folder path such as /assets/. | approved |
| EAC-6 | internal/release/assets.go | asset path <path> must be at most 128 bytes, with no doubled slashes and no . parts. write it the way a clean folder path reads, for example /_app/immutable/. | approved |
| EAC-7 | internal/release/assets.go | declare at most 8 asset paths, and none inside another, such as /a/ and /a/b/. drop the extras and try again. | approved |
| EAC-8 | cli.go (also deploy.go and internal/console/apiship_assets.go) | a static site is already served from every region, so it has no asset folders to declare. leave --assets off. | approved |
| EAC-9 | deploy.go | ignoring the asset folders saved in .carlos/config, because a static site is already served from every region. | approved |
| EAC-21 | internal/console/apiship_assets.go | version <version> was already shipped with different asset folders. ship a new version to change them. | approved |
| EAC-22 | apimode.go | this console is older than --assets and stored the release without your asset folders, so nothing would be kept near your visitors. nothing was promoted. update the console, then ship again under a new version. | approved |

## CLI sentences (plan 1, task 10)

| id | file | text | status |
|---|---|---|---|
| EAC-10 | instances_assets.go | <host> will keep copies of the asset folders its release declares. servers pick this up within a minute. | approved |
| EAC-11 | instances_assets.go | <host> will keep no copies of its asset files, so every request for them reaches the app. servers pick this up within a minute. | approved |
| EAC-12 | assets_cli.go | purged the saved asset files of <app> on <n> instances. servers drop the old copies within a minute. | approved |
| EAC-13 | assets_cli.go | the purge of <app> changed <done> of <total> instances and left these unchanged: <hosts>. run carlos assets purge --app <app> again to finish it. | approved |
| EAC-14 | assets_cli.go | HOST\tFOLDERS\tASSETS\tGENERATION\tPUBLISHED GENERATION\tPUBLISHED AT\n\na purge is done once the published generation matches the generation. servers that can reach the platform pick up a new generation within a minute. a server that cannot stops serving the app's saved asset files within an hour. | approved |
| EAC-25 | assets_cli.go | the list stops at <n> instances, so it may not show every instance of <app>. a purge is only known to be done once every instance is listed. | approved |
| EAC-26 | assets_cli.go | unknown | approved |

## Console (plan 1, task 5)

| id | file | text | status |
|---|---|---|---|
| EAC-15 | internal/console/apiassets.go | assets must be on or off. | approved |

## Docs (plan 1, task 10)

| id | file | text | status |
|---|---|---|---|
| EAC-16 | docs/site/cli.md | Throws away or inspects the copies that servers keep of an app's asset files. `carlos assets purge --app shop` makes every instance of the app forget what it has saved, so the next request for each file goes to the app. If it stops part way it names the instances that did not change, and running it again finishes the job. `carlos assets status --app shop` lists each instance with the folders its home server is publishing, whether asset copying is on, and the generation the purge has reached. Copies are only kept for folders the release declares with `--assets`.\n\nA purge reaches every server that can read the platform's storage within a minute. A server that cannot stops serving the app's saved asset files within an hour. | approved |
| EAC-17 | docs/site/cli.md | Turns asset copying on or off for one instance. `off` means requests for its asset files always reach the app, which helps while you are debugging. `on` goes back to following the folders its release declares. An instance follows its release until you set it. | approved |
| EAC-18 | docs/site/cli.md | `--assets` names a folder your build writes its files to, for example `/assets/`. Repeat it for up to 8 folders. Each must start and end with `/`, be at most 128 bytes, and contain none of `%`, `?`, `#`, `*` or `..`. `/` alone is refused, because it would keep copies of every page. No folder may sit inside another. A static site cannot use it, because a static site is already served from every region. The folders belong to the release, so a rollback to an older build uses the folders that build declared. | approved |
| EAC-19 | docs/site/cli.md | `carlos deploy` takes the same repeatable `--assets` flag and passes it to the ship. Save the list as `"assets": ["/assets/"]` in `.carlos/config` and a bare `carlos deploy` declares it on every release. A flag on the command line replaces the saved list for that run, and `--no-assets` ships with none. A release that declares no folders gets no copies, so deploying a build without them turns copying off for that build. `--assets` and `--no-assets` cannot be given together. | approved |

## Docs (plan 3, task 10)

| id | file | text | status |
|---|---|---|---|
| EAC-23 | docs/site/cli.md | Files under an asset folder are fetched without the visitor's cookies or login, so put only public files there. Anything that needs to know who is asking belongs outside those folders. | approved |
| EAC-24 | docs/site/cli.md | Servers keep a copy only when your app answers with status 200, a `Cache-Control` that allows it (for example `public, max-age=31536000, immutable`), a `Content-Type` that is not HTML, and no `Set-Cookie`. Each response says what happened in a `Carlos-Cache` header: `hit` came from a saved copy, `miss` had no saved copy yet, so the server fetched it and tried to keep one, and `bypass` was fetched without keeping a copy. | approved |
