# Copy review: backhaul shed alert and settings (#1535), Luna pass 1

You are the copy-review gate; Paul delegated copy review to Luna. Do not run any copy-review skill or start a server.

Feature: when a CARLOS box forwards ("backhauls") requests to the box that runs an app and too many are already in flight, it refuses with 503 or 429. WebSockets now have their own limit (CARLOS_BACKHAUL_MAX_STREAMS) separate from ordinary requests (CARLOS_BACKHAUL_MAX_INFLIGHT), and a new box alert rule `backhaul_shed` fires when a box refuses more than 10 forwarded requests in a minute. Readers: deployment operators.

Review:
1. internal/alerting/ruletext.go: the BackhaulShed* constants.
2. The console's copy for the rule (grep backhaul_shed in internal/console: alertCopy, alertPageCopy, alertValueText).
3. README.md: the section "Forwarding between boxes" and the backhaul_shed row in the Fleet alerts rule table.
4. Edge journal lines in internal/edge/edge.go containing "backhaul to" and the env fallback line for these two settings (operator-facing logs; keep the facts, may keep technical terms).

Facts to keep: the box itself does not page for this rule (warning through the console's alert engine); the threshold is fixed (more than 10 in a minute), clears after a minute with none; raising a limit is done in host.env, or as a /carlos/<deployment>/<region>/ or /shared/ parameter on a box its region's group launched.

House voice: plain, direct, no em dashes, sentence case. Answer with a table key | new text (or approved) | why; full text for changed paragraphs; then flags for substance. Do not edit files.
