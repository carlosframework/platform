# Luna copy pass, #1348 (delegated review, Paul 2026-10-25)

| key | verdict (keep/change) | new text (full, if changed) | why |
|---|---|---|---|
| S1 | change | Requests reach the web process with the visitor's address as the last entry of X-Forwarded-For. The platform writes that header itself and removes anything the visitor sent, so the last entry is always the address the platform saw. This also holds on a fleet box, where the request came in through the hub. | “Web” is unclear. “Removes” is plainer than “drops,” and the final sentence reads more directly. |
| S2 | change | Most frameworks read it with no setup. Rails request.remote_ip and Rack::Request#ip, which Rack::Attack uses, both return it. | Uses the exact Rack identifier and avoids the ambiguous “Rack's request.ip.” |
| S3 | change | Rails request.remote_ip and Rack::Attack see the visitor's address without configuring which proxies to trust. [The visitor's address](/docs/rootfs#the-visitor-s-address) explains where it comes from. | Names Rails explicitly and explains “trusted-proxy setup” in plain language. |

Flags

- S2: “Most frameworks” is broader than the specific framework behavior established in the brief.
- none
Applied verbatim except S2: per Luna's flag, "Most frameworks read it with no setup." was dropped and "with no setup" moved onto the Rails/Rack sentence, which the source check supports.
