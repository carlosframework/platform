# Copy pass: public shares (`carlos share`), slice 1, round 1

You are the copy-review gate itself for this set. Paul delegated copy review
of platform CLI, UI and docs copy to you on 2026-10-25, so your verdicts are
the review. Do NOT run the copy-review skill and do NOT start any server.
Change nothing on disk; write your report as your final answer.

CARLOS is a hosting platform (the flagship deployment is Carloku). This
change adds `carlos share 3000`: a member signed in with the CLI gets a
public HTTPS link to a server running on their own computer. The CLI dials
out to the platform and passes each request to the one local address named
(a port, localhost:<port>, or a Unix socket path). Ctrl-C ends the share;
otherwise it ends by itself after 8 hours. A share is an app of the account
while it runs, shows on the account's Fleet tab under "Linked deployments"
with an Unlink button for owners, counts against the plan's running-things
limit, an account can run 3 at once, and starting one spends the person's
daily app-create allowance (10 a day). An operator can stop any share with
`carlos system shares stop <host or URL>`. If the CLI is killed without
stopping, the link shows an offline page until the 8 hours are up. TLS ends
at the platform, so it can read the traffic.

Readers: developers using the CLI, and account owners reading console
refusals. Technical, not platform operators (except SH-C25 and SH-C38).

The terminal layout the CLI rows ship in (UX pass done): the link alone on
stdout's first line, then on stderr:

    https://share-k3x9q2.acme.carloku.app

    Sharing 127.0.0.1:3000. Anyone with the link can open it.
    Press Ctrl-C to stop. It stops by itself in 8 hours.

## What to review

`docs/superpowers/plans/2026-11-28-public-share-copy.md`: every row, SH-C1 to
SH-C38. The `file` column says where it appears. SH-C26 and SH-C27 are
Activity log lines (sentence fragments, no full stop, like existing
Activity rows); SH-C27's `{reason}` is one of SH-C28 to SH-C33. SH-C21 and
SH-C22 replace, for a share only, the linked-deployment strings "X is
managed by its home deployment ..." and the card chip "Runs at home". The
spec is `docs/superpowers/specs/2026-11-28-public-share-design.md` (§4, §6,
§7) if you need a fact.

## House rules (Paul's)

- Plain, direct voice. Say what happened, then what to do. No marketing
  tone, no exclamation marks, no "simply", no throat-clearing.
- No em or en dashes used as dashes. Use a full stop and a new sentence.
- Human text only. Leave flag names, placeholders and JSON keys alone.
- No tenant or customer names; neutral names in examples.
- Keep every placeholder (`{target}` and so on) and its meaning.
- Every displayed number pluralises correctly.
- Never tell the user to run a command on a box. Point to a `carlos`
  command or the console.
- Undefined jargon is not fine. "App", "account", "plan", "link", "share",
  "console" and "operator" are the product's words.
- Do not name the product (Carloku) in CLI or console strings; "the
  platform" or "the console" where needed.

## What to return

1. A table `key | new | why`, with only the rows you change. Rows you leave
   alone are approved as they are.
2. A `## Flags` section with only what needs a person: a fact that
   conflicts with the spec, a placeholder you can't make work, or a product
   decision. Keep it short. Write "none" if there are none.
