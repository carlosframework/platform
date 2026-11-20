```text
  check <name> [--country <cc>] [flags]
                  check availability and the price for one year
  buy <name> --app <a> [--contact <id> | --contact-file contact.json] [--yes] [--no-wait] [flags]
  buy <name> --not-yet [--contact <id> | --contact-file contact.json] [--yes] [--no-wait] [flags]
                  buy a domain and wait for it to serve the app. with
                  --not-yet, buy a domain without pointing it at an app yet.
                  buy needs one of --app or --not-yet. --contact <id>
                  registers it to that saved contact; with neither contact
                  flag, buy uses the one used last

```

Change: preserve the approved standalone no-app wording instead of the implementer’s unreviewed “buy it” paraphrase.