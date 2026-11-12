# Approved docs prose (Luna pass 3, delegated; Opus restored the remove-refusal sentence Luna dropped)

## docs/site/cli.md, "### carlos accounts subdomain"

Paragraph before the code block:

Assigns a readable name to an account's app addresses, so `shop.bdq.oncarlos.com` also works as `shop.harbour.oncarlos.com`. Only platform operators can use it.

Paragraph after the code block:

The `set` command gives the account the subdomain, then checks for up to two minutes that addresses under it work over HTTPS. The `remove` command takes it away, and refuses while the account still has hosts attached under the name, listing them. The `show` command prints the subdomain and any hosts under it that belong to other accounts. The `inventory` command lists labels under the apps domain that are neither an account sqid nor an assigned subdomain, with the hosts under each.

## parity/parity.tsv, op-accounts-subdomain note

Platform operators only. The account settings page shows the subdomain, read-only.
