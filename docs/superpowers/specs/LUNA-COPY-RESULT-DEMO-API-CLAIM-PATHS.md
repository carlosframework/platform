# Luna copy result: claim paths on the site host

Brief: LUNA-COPY-BRIEF-DEMO-API-CLAIM-PATHS.md. Rows 1 and 2 applied verbatim. Row 3 not applied: Plan 3's merge had already replaced that sentence with accurate text, and Luna's version ("Only the claim API is forwarded to the site host") is false, since create, update and status are forwarded too.

| key | new | why |
|---|---|---|
| readmeIntroSentence | The site host can serve demo requests for create, update, status and claim operations. | Removes the unsupported “anonymous” claim. |
| readmeSettingsLast | Setting only one, using a value that is not a valid origin, or setting equal values makes the host-env writer refuse the pair. An edge started with such values by another route also refuses to start. | Names every rejection case and startup behavior. |
| readmeConsoleLast | Only the claim API is forwarded to the site host. Agents use it there. The browser claim page stays on the console. | Clarifies the forwarding boundary and both claim surfaces. |

**Flags**

- The intro draft incorrectly says all demo requests are anonymous.