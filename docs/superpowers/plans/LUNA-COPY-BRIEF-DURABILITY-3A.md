# Copy review brief: durability plan 3a (delegated by Paul, 2026-10-25 standing rule)

Paul delegated copy review for plan copy to you. You are the copy editor, and
your edits will be applied as approved copy. There are two rows.

## What the change is

Each instance (one running copy of an app, at its own hostname) has secrets on
its box: a `<host>.env` file holding `CARLOS_ADMIN_TOKEN` and
`CARLOS_INSTANCE_KEY`, and sometimes `instance.key` and `report.token` files
that the app keeps at the top of its own directory. Until now, if the box
lost those files, the instance got fresh secrets, which broke anything that
held the old ones.

This change makes the box keep an encrypted ("sealed") copy of those files in
the region's storage bucket. It is sealed to the box's secrets key and bound
to the app, so only a box that can already read the app's secrets can open
it. When the env file is missing, the box puts the sealed copy back before
starting the instance. Rules:

- A file that is there is never replaced from the copy.
- Ordinary values in `<host>.env` can be edited. The box seals the new
  contents within a minute.
- `CARLOS_ADMIN_TOKEN`, `CARLOS_INSTANCE_KEY`, `instance.key` and
  `report.token` cannot be changed once sealed. If the box finds a different
  value, it refuses to start the instance and raises an alert.
- Deleting the file does not reset it: the sealed copy comes back.
- A box without the secrets key the copy was sealed to will not start an
  instance that has a sealed copy. That includes a box whose secrets key was
  changed: the copy stays sealed to the old key, so the old key has to go
  back.

A fleet is a group of boxes an account runs, with its own secrets key. The
console now refuses to replace a fleet's key while the fleet has instances,
because their sealed copies open only with the current key.

## House rules (Paul's, all binding)

- No em dashes or en dashes, ever. Use a full stop and a new sentence.
- Plain words, short sentences. Say what to do next.
- Neutral names only (shop, example.com).
- Keep every placeholder (`%s`, `<host>`, `<app>`), every backticked name and
  every command exactly.
- Do not change meaning or the facts a string states. If a fact looks wrong,
  flag it.
- DUR3A-C01 is an API error shown by the CLI after `error:`. Like its
  neighbours it is lower case, with sentences joined by ". " and no full stop
  at the end. Keep that form.

## The rows

DUR3A-C01, the console's refusal when an owner tries to replace a fleet's
secrets key and apps on the fleet still have instances (including apps in the
trash). First `%s` is the fleet's name, second is a comma-separated app list.
Its neighbours, for tone:

- `%s already has a different secrets key, and these apps hold sealed values: %s. replacing the key would leave them unreadable. unset each app's secrets with carlos secrets unset --app <app> <var>, then run this again`
- `another fleet already uses this secrets key, and every fleet needs its own. mint a new pair with carlos secrets genkey and register its public half`

Current: `%s already has a different secrets key, and these apps have instances on it: %s. their sealed copies open only with the current key, so it cannot be replaced while they exist. keep the current key, or delete those instances first`

DUR3A-C02, a paragraph in `docs/site/cli.md`, right after the table of
variables an instance is started with (that table lists `CARLOS_ADMIN_TOKEN`).
Readers are developers running apps on the platform, and people running their
own boxes.

Current:

> The box keeps a sealed copy of each instance's `<host>.env`, and of the `instance.key` and `report.token` an app keeps at the top of its own directory, in the region's data bucket. It is sealed to the box's secrets key and bound to your app, so only a box that can already read your app's secrets can open it. When a box starts an instance whose `<host>.env` is missing, it puts the sealed copy back first, so the instance keeps its `CARLOS_ADMIN_TOKEN` and `CARLOS_INSTANCE_KEY` instead of getting new ones. A file that is there is never replaced. You can edit other values in `<host>.env`, and the box seals the new contents within a minute. `CARLOS_ADMIN_TOKEN`, `CARLOS_INSTANCE_KEY`, `instance.key` and `report.token` cannot change once sealed: a box that finds a different value refuses to start the instance and raises an alert. Deleting the file does not reset it. A box without the secrets key a copy was sealed to will not start that instance, and that includes a box whose key was changed, so put the old key back.

## Output

Markdown:
1. A table `ID | current | new | why` with both rows.
2. A `Flags` list: any fact that looks wrong or unclear, or "none".
