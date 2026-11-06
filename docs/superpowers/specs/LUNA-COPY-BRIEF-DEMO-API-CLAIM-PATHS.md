# Copy pass brief: claim paths on the site host (branch demo-api-claim-paths)

You are the copy-review gate itself for this set. Paul delegated copy review to you on 2026-10-25; your verdicts ARE the review. Do NOT run the copy-review skill or start any server. Do not edit any file. Answer in your final message only.

These are small changes to an operator README section you already passed (`LUNA-COPY-RESULT-DEMO-API-SITE-ROUTE.md`). The audience is an operator running their own deployment.

## House rules

Plain words, short sentences, no marketing tone. No em dashes or en dashes used as dashes. Leave setting names, paths and backticked text exactly as they are. Do not add steps or conditions.

## Facts that must stay true

- The site host now also serves the claim API, as well as create, update and status.
- Only the claim API is forwarded. The browser claim page stays on the console.
- The host-env writer now refuses a pair where only one name is set, the two are equal, or either is not a valid origin. An edge started with such values by another route still refuses to start.

## Output

One markdown table, `| key | new | why |`, every row in order, `unchanged` in why when you keep a string. Then a short **Flags** list for anything wrong or unclear in fact.

## Deck

| key | Surface | Draft text |
|---|---|---|
| readmeIntroSentence | First sentence of the section's intro | The site can serve anonymous demo requests for create, update, status and claim operations on its own hostname. |
| readmeSettingsLast | Replaces the last sentence of the settings paragraph | Setting only one, using an invalid value, or setting equal values prevents edge startup. The host-env writer refuses the same values. |
| readmeConsoleLast | Replaces "Claim API paths are not available through this alias yet." at the end of the console paragraph | Agents use the claim API on the site host. The browser claim page stays on the console. |
