# Copy pass brief: serve the demo API on the site host (branch demo-api-site-route)

You are the copy-review gate itself for this set. Paul delegated copy review to you on 2026-10-25; your verdicts ARE the review. Do NOT run the copy-review skill or start any server. Do not edit any file. Answer in your final message only.

The feature: a platform operator can have one site host serve the anonymous demo API, so a cloud coding agent that blocks hosts by default needs one allowed host for the whole journey. These strings are a section of the operator README and three startup errors. The audience is an operator running their own deployment who already knows the words box, edge, ingress, console, region, roll and host.env.

## House rules

- Plain words, short sentences, no marketing tone, no exclamation marks.
- No em dashes or en dashes used as dashes. Where you would use one, end the sentence with a full stop and start a new sentence.
- Sentence case, full stops on sentences. Headings have no full stop.
- Leave setting names, paths, commands, HTTP codes and backticked text exactly as they are.
- Do not name the product beyond what the draft does. Neutral examples only (`shop`, `example.com`).
- Keep the order of steps. Do not drop a step or a condition: an operator follows this literally.

## Facts that must stay true

- The alias is off by default. Both edge settings set means on. One set, equal values or a bad value stops the edge from starting.
- Edges go before the console. The console setting is the last step, because it changes the links agents receive.
- Edge settings go in place immediately before the roll, so the roll's own restart picks them up. A bare edge restart causes tenant downtime, so a rollback restart is announced.
- Only the anonymous create, update and status paths are forwarded today. Claim paths arrive later.
- `statusUrl` follows the site origin. `claimUrl` stays on the console origin and is for a person's own browser; an agent hands it over without fetching it. Live app URLs keep their own origin.
- An unknown path under `/api/demo` on the site gets an empty, uncached 404. A well-formed unknown job ID gets the console's JSON 404, uncached. A missing signing key, an unusable console target or a stale home gets an empty 503 with `Retry-After: 2`.
- Once the console setting is on, only operators can change that host's claim.

## Output

Answer with one markdown table, `| key | new | why |`, one row per deck row in deck order, every row included, `unchanged` in why when you keep a string. Then a short **Flags** list for anything you think is wrong or unclear in fact. Do not put pipes in the table cells other than the column separators.

## Deck

| key | Surface | Draft text |
|---|---|---|
| readmeHeading | README heading | Serve the demo API on the site origin |
| readmeIntro | README | The site can serve anonymous demo create, update and status requests on its own hostname. The alias is off by default. Confirm that the site host is already claimed by the intended account before enabling it. Once the console setting is enabled, only operators can change that host's claim. |
| readmeSettings | README | Set `CARLOS_DEMO_API_ORIGIN` to the site's HTTPS origin and `CARLOS_DEMO_API_CONSOLE_ORIGIN` to the canonical `CONSOLE_ORIGIN`. Set both on every public ingress that can receive the site, including regions without a local console, and on the console's home edge. Both must be canonical HTTPS DNS origins without ports, paths, credentials, queries or fragments. They must differ. Setting only one prevents edge startup. |
| readmeDelivery | README | Deliver both settings through root-owned `/etc/carlos/host.env`. For group boxes, update the operator parameters in every participating region and use the existing `system host-env write --group` workflow without `--install`. Confirm replacement bootstrap releases recognize both names first. Fixed boxes keep their existing host.env workflow. Do not rewrite a fixed box with the group writer. |
| readmeRoll | README | Roll the edges before the console. Place settings immediately before each roll's restart. Stop at the first box until its startup, ordinary app traffic and alias checks pass. Every ingress needs current signing keys and a usable console route or exact console home. A remote ingress forwards over the existing authenticated backhaul. Missing keys, an unusable console target or a stale home refuse with an empty 503 and `Retry-After: 2`. |
| readmeConsole | README | After all participating edges pass, set `CONSOLE_DEMO_API_ORIGIN` to the same site origin in root-owned `/etc/systemd/system/console.service.d/40-demo-api.conf`, using a `[Service]` section and `Environment=`. Reload systemd and restart the console as part of its roll. New `statusUrl` values use the site origin. Browser `claimUrl` values keep the console origin and private fragment; give that link to the human without fetching it. Live app URLs keep their own origin. Claim API paths are not available through this alias yet. |
| readmeVerify | README | On every public ingress, verify the static `/start` page, an empty uncached 404 for `/api/demo/not-a-route`, and a JSON uncached 404 for a well-formed unknown job ID. Then use an authorized dev demo to check actual create, status and update, source-limit and rate-limit refusals, client-IP attribution, and absence of cookies or cacheable responses. Keep agent API requests restricted to the site host. Local integration tests do not prove a deployed worker journey. |
| readmeRollback | README | To roll back, finish or stop active journeys and restore any website consumer that requires the alias. Clear `CONSOLE_DEMO_API_ORIGIN` and restart the console so new links use its original origin. Remove both edge parameters and host.env values, including replacement-box delivery, then restart participating edges with announced downtime. Check one before continuing. Existing returned URLs are not rewritten. The site regains its ordinary `/api/demo/*` behavior. Keep ordinary console and demo services running; no registry migration or worker cleanup is needed for this alias rollback. |
| errConsoleOrigin | Console startup error | CONSOLE_DEMO_API_ORIGIN must be a canonical HTTPS DNS origin without a port, credentials, path, query or fragment |
| errEdgeOrigins | Edge startup error | CARLOS_DEMO_API_ORIGIN and CARLOS_DEMO_API_CONSOLE_ORIGIN must both be canonical HTTPS DNS origins without ports, credentials, paths, queries or fragments |
| errEdgeDiffer | Edge startup error | CARLOS_DEMO_API_ORIGIN and CARLOS_DEMO_API_CONSOLE_ORIGIN must differ |
