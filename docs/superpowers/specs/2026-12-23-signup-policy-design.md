# Who can open an account: design

Approved by Paul, 2026-12-23 ("yes, go"). Discussion 2111. Small change.

## Why

Any person who can sign in to a console gets an account on it, minted on
their first landing. That is right for Carloku and wrong for a company
hosting its own apps: anybody with an email address can run code there.
Self-hosters have no setting for it, and the guide has to warn them.

## What

One console setting, `CONSOLE_SIGNUPS`:

- `open`, the default: as today.
- `closed`: only an operator can open an account, whether by signing in, in
  the browser, with the CLI or by claiming a demo. Anybody else needs an
  invitation to an account that exists.

Any other value stops the console at boot. An unset value is `open`, so
Carloku and every running deployment stay as they are. The self-host template
sets `closed` for new installs in the release after this one.

An operator, here, is any of: an address on `CARLOS_SYSTEM_OPERATORS`, an owner
of the ops account, or a holder of the `console grant --operator` bit. The
bit counts by itself because it only becomes ops ownership at the console's
next start, so a grant to a running console works at once.

## Behaviour when closed

- The check is in `mintAccount`, the one function every door opens an account
  through, so a door added later cannot miss it. The doors only decide how to
  say no.
- Signing in still works. A person with no account lands on a page that says
  the console is invitation only, names the address they signed in as (people
  sign in with the wrong one) and answers 403.
- `/?next=` still goes to `next` for a person with no account. An invitation
  link signs people in that way, so refusing there would lock out exactly the
  people who were invited.
- "New account" is not offered to a person who cannot use it: not in the
  switcher, the phone's list of accounts or the upgrade page.
- The CLI's create door answers 403 with `code: "signups_closed"`.
- Accounts people already have are untouched, and so are the customer accounts
  a platform makes through its grant (`/api/cli/platform/...`): an operator
  gave that grant. `carlos accounts create` with bucket credentials is
  untouched too: it does not go through the console.
- Taking the right away takes both removals: `console revoke -operator`
  clears the bit but leaves the ops ownership it led to, and leaving ops
  does not clear the bit.
- An account whose creation failed half way while the console was open can
  still appear, with its owner, at the restart that closes it.
- `closed` does not switch off anonymous demos, which have their own setting.
- A console that is closed and has no operator logs that at boot. It does not
  refuse to start: accounts that exist still work.

## Approaches

1. **One gate in `mintAccount` (picked).** One place, and every door is
   covered.
2. A check at each of the four doors. Four chances to forget one, and the
   next door makes five.
3. Refuse the sign-in. It stops invited people as well, and sign-in cannot
   tell them apart without reading invitations at a point that must not
   reveal who has one.
4. A third value that lets invited people open accounts of their own. Dropped:
   nobody has asked for it.

## Not doing

An allowed-domains list, an approval queue, or a switch in the console's own
settings page. The setting can grow values later.
