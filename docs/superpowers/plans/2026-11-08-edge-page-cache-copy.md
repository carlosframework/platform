# Edge page cache slice 1: copy record

Every user-facing string plan 1 of the edge page cache writes (spec `2026-11-08-edge-page-cache-design.md` §4 and §10). Paul approved all 17 rows unchanged on 2026-11-09 in copy review `mcg5iaya3zxusb36xzhbwg3sw4` (`2026-11-08-edge-page-cache-copy-approved.json`). Paul approved corrections to EPC-4, EPC-13 and EPC-16 on 2026-11-09 (copy review gocfeujcz3hxn67s6dlk372b5i), after the final review found the earlier text described behaviour the code does not have. The gate is `approved_page_cache_copy_test.go` at the repo root, in the asset copy record's format: one table per heading, columns id, file, text, status.

The rules are the asset copy record's (`2026-10-24-edge-asset-cache-copy.md`): a row's Go text is one literal or one `fmt.Sprintf`/`fmt.Errorf`/`errors.New` format, with a verb where the row has `<host>`; docs rows are one line per paragraph in `docs/site/cli.md`; the task that writes a row adds its id to `pageCacheCopyBuilt` in the same commit. EPC-7 keeps the em dash that is already in today's help text (Paul left it).

## Console

| id | file | text | status |
|---|---|---|---|
| EPC-1 | internal/console/apipages.go | pages must be on or off. | approved |

## CLI: carlos instances set-pages

| id | file | text | status |
|---|---|---|---|
| EPC-2 | instances_pages.go | usage: carlos instances set-pages --app <a> [--account <a>] [--account-id <id>] [--console <origin>] <host> on\|off | approved |
| EPC-3 | instances_pages.go | <host> will keep copies of the pages its app marks for caching. servers pick this up within a minute. | approved |
| EPC-4 | instances_pages.go | <host> will keep no copies of its pages. servers pick this up within a minute. | approved |
| EPC-5 | apimode.go | this console predates `carlos instances set-pages` (deploy a console built from current main) | approved |

## CLI help

| id | file | text | status |
|---|---|---|---|
| EPC-6 | instances_cli.go | carlos instances set-pages       --app <a> <host> on\|off | approved |
| EPC-7 | main.go | set-upstreams \| set-channel \| set-assets \| set-pages — set-channel is | approved |

## Docs: Caching pages at the edge

| id | file | text | status |
|---|---|---|---|
| EPC-8 | docs/site/cli.md | Caching pages at the edge | approved |
| EPC-9 | docs/site/cli.md | Your app can ask the edge to keep a copy of a page and serve it without waking the app. Send `Carlos-Page-Cache: on` with the page, and a `Cache-Control` that says how long the copy may last, for example `public, s-maxage=31536000, max-age=0`. The edge keeps the copy until it expires, until your app clears it, or until the instance gets a new release or new config. | approved |
| EPC-10 | docs/site/cli.md | Use a long `s-maxage` and `max-age=0`. The edge can clear its own copy but not the one in a visitor's browser, so `max-age=0` makes the browser check with the edge each time, and the edge answers from its copy. If a page changes at a set time, such as a post scheduled for 9:00, make `s-maxage` end then, because nothing else will tell the edge. | approved |
| EPC-11 | docs/site/cli.md | Copies are kept only for visitors who send no cookies and no `Authorization` header, and served only to visitors in the same position, so a signed-in page is never shared. If a cookie doesn't change the page, such as a consent cookie, name it: `Carlos-Page-Cache: on; ignore-cookies="consent"`. A visitor carrying only that cookie still gets the copy. | approved |
| EPC-12 | docs/site/cli.md | A page is kept only when your app answers with status 200, no `Set-Cookie`, no `Vary` other than `Accept-Encoding`, an uncompressed body of at most 8 MiB, and a path outside your release's asset folders. Instances that run as `carlos-app@` systemd units are not cached yet. | approved |
| EPC-13 | docs/site/cli.md | Clear copies with the `Carlos-Purge` header or `CARLOS_CONTROL_SOCKET`, as you would for the response cache. In the header, `*` clears one host, a path clears that path with any query, `/path?query` clears one address, and `all` clears every host of the instance, including its aliases and custom domains. On the socket, `{"path": "*"}` and `{"path": "all"}` work the same way, and any other `path` with its `query` clears exactly that one address. Each response says what happened in a `Carlos-Cache` header, in the same words as for asset files. | approved |
| EPC-14 | docs/site/cli.md | Once a page has been marked, the instance's other responses are no longer kept in the five-minute response cache, so mark every page you want cached. | approved |

## Docs: CLI reference

| id | file | text | status |
|---|---|---|---|
| EPC-15 | docs/site/cli.md | carlos instances set-pages | approved |
| EPC-16 | docs/site/cli.md | Turns page caching on or off for one instance. `off` throws away the pages it keeps and stops keeping new ones, which helps while you are debugging or if a page was cached that shouldn't have been. The instance then uses the ordinary five-minute response cache again. `on` goes back to keeping the pages the app marks. Instances start with it on. | approved |

## Docs: environment table

| id | file | text | status |
|---|---|---|---|
| EPC-17 | docs/site/cli.md | `header` when the edge honours a `Carlos-Purge` response header, including `all` for every host of the instance | approved |
