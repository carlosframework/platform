# Luna copy review: platform push submission follow-ups

Paul delegated this follow-up copy review to Luna on 2026-12-04.

| key | new | why |
| --- | --- | --- |
| PPS-C13 | `paused must be true or false` | Names the JSON field and says exactly what value it needs. |
| PPS-C14 | `can't change whether this app's push notifications are paused; nothing changed, try again` | Says what could not be changed, confirms that nothing changed, and tells the operator what to do. |
| `docs/site/cli.md: carlos pusher` | `The box-local service that sends push notifications. An app instance sends an Apple push notification to its own box with \`POST /v1/push\`. The agent adds the box's route and hands the request to this service. The service checks the app's permission and the instance's rate limit, signs the notification with the Apple signing key, and sends it to Apple. No instance holds an Apple credential.\n\n\`carlos pusher serve\` is what \`carlos-pusher.service\` runs, as its own user, \`carlos-pusher\`. Not for operators: there is nothing to type. \`carlos-pusher.socket\` listens only once an operator has written the key and then the permission file, \`/etc/carlos-pusher/apns.conf\`, and the service admits only the agent's own main process.` | Defines the box-local service and replaces undefined jargon with plain words while preserving the command and file names. |

## Flags

none
