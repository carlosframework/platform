# Instance usage: approved copy

Luna (gpt-6-luna) reviewed the draft on 2026-11-30 and changed one string
(F7). These are the strings Tasks 5, 6 and 7 use verbatim, and
`approved_usage_copy_test.go` pins. Placeholders are in angle brackets.
Bytes are formatted by the root package's `humanBytes`. In
`docs/site/cli.md` the two indented examples become ```sh fences (the
docsite check runs fenced examples).

UX pass (Task 0 step 1): the first line answers "how much this month?"
(app, month, total sent, total requests); one line of caveat; then the
table; the footer counts instances. Every line fits in 80 columns with a
25-character hostname column; longer hosts widen the column.

## A. Human output, current month

```text
patrix-sites, January 2027 so far: 14.5GB sent, 1,244,531 requests
Counted up to 14 Jan 13:05 UTC. Traffic not yet counted is not shown.

  Instance                 Sent     Requests
  alpha.patrix.site        14.2GB   1,204,331
  beta.patrix.site         312.0MB     40,112
  Not tied to an instance  1.1MB            88

  2 instances
```

## B. Human output, a past month

```text
patrix-sites, December 2026: 9.8GB sent, 802,114 requests
Counted up to 31 Dec 23:59 UTC. Traffic not yet counted is not shown.
```

(same table and footer as A)

## C. No traffic counted

```text
patrix-sites, January 2027 so far: nothing counted yet
```

## D. A month before counting started

```text
Counting by instance starts on 1 January 2027.
```

## E. CLI usage text

```text
usage: carlos usage --app <a> [flags]

Bytes sent and requests served by each instance of an app in one UTC
month, counted at the edge. Figures are what has been counted so far, so
they can be lower than what was served but never higher.

--month is YYYY-MM and defaults to this month. --json prints the answer
as the API returns it.
```

Flag help lines:

- `--month`: `month to show, YYYY-MM (default: this month)`
- `--json`: `print the API's answer as JSON`

## F. Errors the console returns

1. Malformed month (400): `month: want YYYY-MM, such as 2027-01`
2. Future month (400): `month: <YYYY-MM> has not started yet`
3. Before counting started (409): `Counting by instance starts on <1 January 2027>. Ask for <2027-01> or later.`
4. Hostname history not active (409): `Usage by instance is not available on this console: its hostname history is not active, so bytes cannot be tied to one instance.`
5. History still being checked at start-up (503): `The console is still checking its hostname history. Try again in a minute.`
6. A count object could not be read (503): `Could not read this app's usage. Try again in a minute.`
7. Over the cap (409): `This app has more than 10,000 instances with traffic this month, so the results cannot fit in one answer. Ask for paging.`

## G. Mint refusals

1. No app: `A usage credential must name one app. Nothing was minted.`
2. Feature switched off: `Usage credentials are not available on this console. Nothing was minted.`

## H. Docs section

```text
### carlos usage

Bytes sent and requests served by each instance of an app, for one UTC
month, counted at the edge as it serves the app.

    carlos usage --app shop
    carlos usage --app shop --month 2027-01 --json

The figures are what has been counted so far: they can be lower than what
was served, never higher. A response that crosses midnight counts in the
hour it finished. Bytes the edge cannot tie to one instance, such as some
cached files served under a custom domain, are shown on their own line
and never charged to an instance.

To give a server read-only access to these figures and nothing else, mint
a usage credential bound to the app:

    carlos services create --role usage --app shop shop-usage

Counting by instance starts at the beginning of the month after the
console turns it on; earlier months are refused.
```


## I. Operator jobs page (added after plan round 3; Luna approved unchanged, 2026-11-30)

Job label for `InstanceUsageRead`: `Instance usage reads`
