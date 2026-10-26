# Luna copy result: billing problems and billing configuration (plans 6a)

Approved by delegation (Luna). Model gpt-5.6-luna via codex, reasoning medium, run 2026-10-25 against docs/superpowers/specs/LUNA-COPY-BRIEF-PLANS-6A.md. Applied verbatim. Luna flagged nothing for Paul.

| key | new | why |
|---|---|---|
| `door.off` | billing is off on this deployment. set CARLOS_BILLING on the console to turn it on | No change needed |
| `door.still_live` | the subscription is still live at the provider. cancel it there, then close the problem | No change needed |
| `door.note_required` | say what you did in stripe with -note | No change needed |
| `door.closed` | this problem is already closed | No change needed |
| `door.provider_down` | the billing provider did not answer. try again in a minute | No change needed |
| `door.failed` | could not read or save billing problems. try again | No change needed |
| `cli.usage` | usage: carlos billing problems [-all] \| close -id N -note "..." | No change needed |
| `cli.flag_all` | include closed problems | No change needed |
| `cli.flag_id` | problem number from carlos billing problems | Shorter and clearer |
| `cli.flag_note` | what you did in stripe. this note is kept with the problem | Makes the record’s purpose explicit |
| `cli.note_required` | say what you did in stripe with -note | No change needed |
| `cli.id_required` | say which problem to close with -id | No change needed |
| `cli.no_problems` | no open billing problems | No change needed |
| `cli.closed` | problem %d closed | No change needed |
| `cli.needs_console` | billing works through a console, but this shell is in direct bucket mode<br>(CARLOS_DEPLOYMENT_BUCKET/CARLOS_DEPLOYMENT_DIR is set). billing is kept by the console.<br>unset the store env and run: carlos auth login --console \<url\> | Removes the unnecessary product name and makes the contrast clearer |
| `start.config_invalid` | console: invalid billing configuration: %s | More natural word order |
| `start.book_edited` | console: price book %s changed without a new version | No change needed |
| `usage.billing` | billing problems the console left open: problems \| close | Keeps the meaning while staying under 60 characters |

## Flags

None.