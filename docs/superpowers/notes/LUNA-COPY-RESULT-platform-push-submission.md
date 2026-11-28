| key | new | why |
|---|---|---|
| PPS-C1 | `...which holds the Apple signing key...` | Clarifies the credential for readers who are not Apple push experts. |
| PPS-C5 | `%s  not set up: push notifications from instances on this box fail until a platform operator sets it up` | “On this box” is clearer than “here,” and identifies who must act. |
| PPS-C10 | `can't read this app's push status; try again` | “Push status” is clearer than “push state.” |
| PPS-C11 | `## carlos push\n\nApps send Apple push notifications through the platform. The platform holds the Apple signing key, and an app's instances never do. An instance posts each notification to its own box, and the box sends it to Apple and reports the result.\n\n\`\`\`\ncarlos push status --app shop\ncarlos push pause --app shop\ncarlos push resume --app shop\n\`\`\`\n\n\`status\` shows whether the app's push notifications are on or paused, and which boxes hosting the app are set up to send them. A box that is not set up refuses every notification until an operator sets it up.\n\n\`pause\` stops every notification from the app at once, and \`resume\` starts them again. Both are for platform operators. While an app is paused, its instances are told to try again later.\n\nThe platform operator who holds the key decides which Apple app identifiers an app may use. See the push setup guide.` | Replaces the undefined “Apple key” and “pusher” terms, explains the app identifier without introducing “topic,” and avoids claiming that every Apple response is passed through unchanged. |

## Flags

none
## Round 2

| key | new | why |
|---|---|---|
| PPS-C1 | `and which boxes hosting it are set up to send push notifications` | Describes box readiness without implying that this app is authorized to send. |
| PPS-C11 | `` `pause` tells the app's instances to stop sending within seconds, and `resume` tells them to start again. `` | Matches the propagation delay and avoids claiming every notification stops despite agent read limits. |

## Flags

none
## Round 3

| key | new | why |
|---|---|---|
| PPS-C11 | `pause` tells the app's instances to stop sending after they read the pause record, and `resume` tells them to start again. A box that cannot read the pause keeps sending until it can. An operator can also stop push directly on one box by disarming push on that box. Both are for platform operators. While an app is paused, its instances are told to try again later. | Removes the unsupported “within seconds” promise and accurately describes the box-local brake. |

## Flags

none