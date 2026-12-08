| key | new | why |
|---|---|---|
| `nav.label` | Inference | No change needed. |
| `nav.blurb` | Your app can call language models through the deployment's inference gateway without its own model provider key. | No change needed. |
| `docs.stream_lifetime` | A request lasts no longer than the token that started it. Its stream is cut when the token expires or is retired. Minting a third token retires the oldest live token, even if it has time left. Renewing does not extend a request that is already running. With the 15-minute default, renewing every 7.5 minutes and starting each request on the newest token gives it at least 7.5 minutes of token life. Renewing more often does not give streams more time. Since only two tokens can be live, it retires tokens sooner and cuts their streams. For longer completions, ask for fewer tokens with `max_completion_tokens`, or coordinate renewal with active streams: do not mint a third token while the oldest live token still has a stream running. | Clarifies which token retirement cuts streams, makes 7.5 minutes a minimum, and removes any suggestion to renew faster. |
| `docs.pi_models_bullet` | Replace the model ids with your deployment's models. | No change needed. |
| `docs.pi_key` | Put the app key in `apiKey` only if Pi runs code you trust; the app key does not expire. A task token expires within 15 minutes, so one pasted into `apiKey` soon stops working. To give Pi a task token, run a small local relay between Pi and the gateway. Point `baseUrl` at the relay. Your trusted code outside Pi's sandbox renews the token, and the relay attaches the current token to each request. `apiKey` is a placeholder that the relay replaces. The gateway does not provide the relay. | Explains the relay pattern and makes clear that readers build it themselves. |

## Flags

None.