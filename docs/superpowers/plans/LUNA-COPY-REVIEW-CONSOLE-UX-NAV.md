| ID | current | new | why |
|---|---|---|---|
| NAV-C16 | The box appears on your fleet page within minutes. It reports in on a heartbeat, so not instantly. From there, place an app on it with `carlos apps place`, or in the app's Settings under Placement. | The box appears on your fleet page within minutes. It reports in on a heartbeat, so the page does not update instantly. From there, place an app on it with `carlos apps place`, or in the app's Settings under Placement. | Removes fragment |
| NAV-C28 | Roll back puts the previous build back straight away and skips the safety delay. You are asked to confirm first, and told which build it lands on. | Roll back puts the previous build back straight away and skips the safety delay. You confirm first and see which build it lands on. | Shorter and clearer |
| NAV-C38 | Safety delay: off. New versions go live as soon as they're promoted. This app looks like it's serving real users. Consider turning it on, on Releases. | Safety delay: off. New versions go live straight away. This app looks like it's serving real users. Consider turning it on from Releases. | Avoids channel vocabulary |
| NAV-C66 | Names are deliberately not unique. Two accounts may both be called “blog”. Identity is the short id in the URL, so there is nothing to squat. You will be its first owner, and you can invite teammates from the account's Team page. | Names are deliberately not unique. Two accounts may both be called “blog”. Identity is the short id in the URL, so nobody can reserve a name. You will be its first owner, and you can invite teammates from the account's Team page. | Removes jargon |

Flagged rows: none.

Q-LOGS-LABELS: beside. It keeps the shared toolbar compact and aligned across Logs, Errors, Availability and Analytics.

Counts: 4 changed, 0 flagged, 40 left alone.

## Fix round 1: NAV-C38 alone (brief: LUNA-COPY-BRIEF-CONSOLE-UX-NAV-C38.md, second Luna pass, medium effort)

| ID | current | new | why |
|---|---|---|---|
| NAV-C38 | Safety delay: off. New versions go live straight away. This app looks like it's serving real users. Consider turning it on from Releases. | Safety delay: off. New versions go live when you make them live, without a delay. This app looks like it's serving real users. Consider turning it on from Releases. | Restores the manual action and the effect of the delay being off. |

Condition: KEEP  
The delay affects what happens after someone makes a version live; it does not make versions live automatically.