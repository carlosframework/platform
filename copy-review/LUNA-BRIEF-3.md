# Copy pass 3: account subdomains docs and two CLI refusals

Same house rules as copy-review/LUNA-BRIEF.md: no em dashes, CLI continuations after a full stop stay lower case, plain words, keep %s and backticked commands exact, neutral names only.

1. `cli.subdomain.needs_console` (new CLI refusal). Shown when `carlos accounts subdomain` runs in direct bucket mode (CARLOS_DEPLOYMENT_BUCKET or CARLOS_DEPLOYMENT_DIR set). Model on this approved sibling for plans: "carlos accounts plan works through a console, and this shell is in direct bucket mode\n(CARLOS_DEPLOYMENT_BUCKET/CARLOS_DEPLOYMENT_DIR is set). plans are kept by the console.\nunset the store env and run: carlos auth login --console <url>". Keep its \n line breaks and the env names. Draft: "carlos accounts subdomain works through a console, and this shell is in direct bucket mode\n(CARLOS_DEPLOYMENT_BUCKET/CARLOS_DEPLOYMENT_DIR is set). subdomains are kept by the console.\nunset the store env and run: carlos auth login --console <url>"

2. `cli.subdomain.not_found` (new CLI refusal). Shown when the console says the account does not exist. %s is the sqid the operator typed. Draft: "no account %s. check the sqid with carlos accounts list" (only if `carlos accounts list` exists in this repo's CLI; check accounts.go, else drop that sentence).

3. The docs section in docs/site/cli.md under "### carlos accounts subdomain" (the paragraph before the code block and the paragraph after it). Review it as published docs prose.

4. The parity note in parity/parity.tsv row op-accounts-subdomain, last column: "Platform operators only. The account settings page shows the subdomain, read-only."

Answer as a table `id | final text | why`, using ids 1-4 above (for 3 give the two paragraphs in full). Then FLAGS. Do not edit files.
