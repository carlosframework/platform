# PDFs

Your app can turn an HTML invoice into a PDF with one request. The platform
runs Gotenberg for you. You can also convert Office documents, merge PDFs
and use the other routes listed below.

## Creating a credential

Create a Service credential for your app and save the returned secret:

```sh
carlos services create --role service --app shop pdf
carlos secrets set --app shop CARLOS_SERVICE_TOKEN=<secret>
```

Replace `<secret>` with the secret from the first command. Your app reads it
from `CARLOS_SERVICE_TOKEN`. If your app already has a Service credential
for scanning, you can use that one.

The credential must belong to the account in the URL and cover your app.
An app-bound credential reaches only that app. An account-wide Service
credential can reach the account's apps.

## Rendering an invoice

Have your app render the invoice as HTML and save it as `index.html`.
For a page behind a login, send the HTML rather than its URL.

The endpoint is:

```http
POST /api/cli/apps/{account}/{app}/pdf/forms/chromium/convert/html
Authorization: Bearer <service token>
```

For `shop`, with your console at [https://example.com](https://example.com),
run this where `CARLOS_SERVICE_TOKEN` holds the secret. Replace `{account}`
with your account ID:

```sh
curl --fail-with-body \
  --header "Authorization: Bearer $CARLOS_SERVICE_TOKEN" \
  --form 'files=@index.html' \
  --output invoice.pdf \
  'https://example.com/api/cli/apps/{account}/shop/pdf/forms/chromium/convert/html'
```

`files` is Gotenberg's multipart form field. Keep the HTML filename
`index.html`. You can add images and stylesheets as more `files` fields.
Public URLs can supply fonts, images and stylesheets. The engine cannot
fetch private addresses or cloud instance metadata.

Your app receives the PDF in the response body. Gotenberg's status code, `Content-Type`, `Content-Disposition` and `Gotenberg-Trace` pass through. When the engine answers `400`, `409` or `503`, the body is a JSON `error` message instead of Gotenberg's text; the Limits section says what each means. Check the status before serving the file to a customer.

## Attaching the PDF to an email

Attach `invoice.pdf` with your app's mail library and send it through the
SMTP credentials delivered to your app. See [the email docs](/docs/cli#carlos-email)
for setup. Your app builds the message and its attachments.

## Using a Gotenberg client

Set your client's base URL to
[https://example.com/api/cli/apps/{account}/shop/pdf](https://example.com/api/cli/apps/{account}/shop/pdf),
using your console origin and account ID. Set this header on each request:

```http
Authorization: Bearer <service token>
```

Keep the client's Gotenberg routes and form fields. For example, appending
`/forms/chromium/convert/html` to that base reaches the invoice endpoint.
Your app can use the console origin you configured.

`Gotenberg-Output-Filename` and `Gotenberg-Trace` request headers pass
through. Webhook headers are refused. Other `Gotenberg-*` request headers
are stripped. Rendering is synchronous: your app waits for the response.

## Checking the door

Your app can check that its credential works and that the engine is answering, without rendering anything:

```http
GET /api/cli/apps/{account}/{app}/pdf/health
Authorization: Bearer <service token>
```

`POST` works too. The check takes the same credential as a render, and without one it gets the same `401` or `403`. It costs nothing: it does not count toward your monthly allowance or the rate limit, and it never waits for a free slot.

A working credential gets `200` and a JSON body. `engine` is `ok` when the engine answered, `not_answering` when it did not, and `not_configured` when the deployment has no engine. The last two also carry an `error` message.

```json
{"door": "ok", "engine": "ok"}
```

The answer is `200` even when the engine is down, so a probe that only checks the door is reachable keeps passing. Read `engine` if your app should wait for the engine. The console asks the engine at most once every 10 seconds, so `engine` can be up to 10 seconds old.

## Routes

Each route below accepts `POST` under `/api/cli/apps/{account}/{app}/pdf/`:

```text
forms/chromium/convert/html
forms/chromium/convert/url
forms/chromium/convert/markdown
forms/chromium/screenshot/html
forms/chromium/screenshot/url
forms/chromium/screenshot/markdown
forms/libreoffice/convert
forms/pdfengines/merge
forms/pdfengines/split
forms/pdfengines/flatten
forms/pdfengines/convert
forms/pdfengines/metadata/read
forms/pdfengines/metadata/write
forms/pdfengines/encrypt
forms/pdfengines/embed
```

URL rendering works for public pages. `downloadFrom` form fields are also
allowed. The same private-address restrictions apply to both.

Other routes return `404`. `/health` is the door's own check, described above. Your app cannot use this endpoint to reach the engine's own `/health`, `/version`, `/prometheus/metrics` or `/debug` routes.

## Limits

Fair-use limits apply on every deployment. If your deployment has a plan catalog, your account's monthly PDF allowance also applies.

The fair-use defaults are:

- Up to 4 requests running at once per app.
- Up to 8 requests running at once per account, across all its apps.
- 60 requests a minute per account, with a burst of 20.
- Up to 16 requests running at once across the deployment.

Your operator can change these defaults. When a rate or concurrency limit refuses a request, wait for the number of seconds in `Retry-After` before retrying. The default concurrency wait is 2 seconds.

The request body can be at most 32 MiB. A response over 64 MiB is cut off,
so do not use a partial file. The console waits up to 60 seconds for the
engine's response headers. A stalled transfer can also be cut off.

One completed request with a `2xx` engine response counts toward your
monthly allowance. Engine errors, console refusals and aborted transfers
do not count. At twice your allowance, new requests are refused until the
1st of the UTC month or until you move to a larger plan. See [Plans](/docs/plans).
With no plan catalog, only fair-use limits apply.

These are the PDF refusal messages. `%d` stands for a count filled in by
the console. In the monthly refusal, the counts are your usage and your
monthly limit, in that order.

| Status | Message |
| --- | --- |
| `400` | `webhooks are not available here. send the PDF request without a webhook header` |
| `400` | `the PDF engine could not use this request: %s. check the form fields and files you sent` |
| `402` | `this account has rendered %d PDFs this month, twice its monthly limit of %d. rendering starts again on the 1st of the UTC month, or move to a larger plan` |
| `404` | `that is not a PDF route. the PDFs docs page lists the routes this door carries` |
| `409` | `the page failed while rendering: %s. fix the page or the files it loads and try again` |
| `413` | `the request is over 32 MiB. send a smaller request` |
| `429` | `this app already has %d PDFs rendering. wait for one to finish and try again` |
| `429` | `this account's apps already have %d PDFs rendering between them. wait for one to finish and try again` |
| `429` | `this account has asked for more than %d PDFs in a minute. try again in a moment` |
| `502` | `the PDF engine did not answer. try again shortly` |
| `502` | `could not check this account's plan. Try again` |
| `503` | `no PDF engine is configured for this deployment (CARLOS_PDF_ADDR)` |
| `503` | `the PDF engine is busy. try again in a few seconds` |
| `503` | `the PDF engine could not finish this request: %s. try again in a few seconds` |
| `504` | `the PDF engine took more than 60 seconds and was stopped. try again` |

If no engine is configured, your operator needs to configure one before
your app can render PDFs.

The engine can also refuse a request. A `400` means it could not use what you sent: a form field or file is wrong. A `409` means the page you asked for failed while rendering: it answered with an error status, a file it loads failed, or it threw errors you asked the engine to fail on. Both messages include the engine's reason. Retrying the same request will not help; change it. A `503` that says the engine could not finish is the engine's own trouble: wait for `Retry-After` and try again.

## Setting the limits

This section is for operators running their own deployment.

The console reads `CARLOS_PDF_LIMITS` when it starts. Set it in the console's environment, beside `CARLOS_PDF_ADDR`, and restart the console. The value is five numbers separated by commas, with no spaces:

```text
app_inflight,per_minute,burst,total_inflight,account_inflight
```

- `app_inflight`: requests one app can have running at once.
- `per_minute` and `burst`: each account's request rate.
- `total_inflight`: requests the console sends the engine at once, across the deployment.
- `account_inflight`: requests one account can have running at once across its apps. `0` means no account cap.

Unset, the value is `4,60,20,16,8`. A four-number value from an earlier release keeps its old meaning: the first number caps each app and the account alike. A value the console can't read stops it at startup, so check it before restarting. `carlos system pdf status` shows the limits in use and how many requests are running now. It also breaks the last 24 hours' refusals down by reason and by app, which shows whether a limit is too tight or an app is asking for a route that does not exist.

Size `total_inflight` against the engine first. The `pdf-host` module runs Gotenberg with its defaults: it renders up to 6 pages at once on the HTML, URL and Markdown routes, converts one office document at a time, and queues the rest. A queued request waits inside the engine's 55-second timeout. If a render takes T seconds, the last of N requests in flight finishes after about N ÷ 6 × T seconds. For invoices and receipts that take a second or two, 16 to 24 is comfortable on the default `t4g.medium`. Go lower if your apps convert office documents or render large pages, because a request still queued at the timeout fails.

Then set the rest under it. `app_inflight` is the burst one app needs. `account_inflight` stops an account with many apps from taking the whole engine, so keep it below `total_inflight`.
