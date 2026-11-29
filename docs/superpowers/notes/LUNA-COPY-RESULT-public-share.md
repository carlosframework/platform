| key | new | why |
|---|---|---|
| SH-C1 | `usage: carlos share <port \| host:port \| socket> [--account <account>] [--name <name>]` | Matches the documented command syntax. |
| SH-C7 | `This share was stopped elsewhere. The link no longer works.` | “Elsewhere” is more direct than “from somewhere else.” |
| SH-C8 | `The share stopped here, but the console did not confirm it. The link shows an offline page until its 8-hour lifetime ends.` | Makes the subject clear and states the actual duration. |
| SH-C9 | `Share a port on this computer, such as 3000 or localhost:3000, or a Unix socket path.` | Uses the spec’s term and removes the awkward “the path of.” |
| SH-C16 | `You can't share from {account}. Your role must allow you to create apps in this account.` | Makes “it” explicit and states the required permission plainly. |
| SH-C17 | `You have used today's app-create allowance. Try again tomorrow.` | Shares use the same allowance as app creation. The original incorrectly describes a share-only limit. |
| SH-C18 | `{account} has reached its live-share limit ({limit}). Stop one, then try again.` | Avoids potentially incorrect pluralisation and keeps the limit name compact. |
| SH-C20 | `You can't replace a share's access key. Stop the share and start a new one.` | Addresses the user directly and defines “key” more clearly. |
| SH-C21 | `{app} runs from {person}'s computer, so you can't change it here. It stops when they stop it, or when an owner unlinks it on the account's Fleet tab.` | “Runs from” is clearer than “is shared from,” and the refusal applies to the share. |
| SH-C22 | `Runs on a person's computer` | Distinguishes a public share from a normal deployment. |
| SH-C27 | `Share at {host} ended: {reason}` | Approved as written. |
| SH-C29 | `its 8-hour lifetime ended` | States the actual ending condition instead of using the vague phrase “its time ran out.” |
| SH-C34 | `Make a server running on your own computer available at a public HTTPS link through the platform. Nothing on your computer accepts public connections. The command dials out and passes each request to the one address you name.` | Removes the awkward “put ... at a link” phrasing and clarifies the network behavior. |
| SH-C35 | `The link is the first line the command prints, so you can pass it on as is. Anyone with it can open your server until you press Ctrl-C, or for 8 hours at most. Name a port, \`localhost:<port>\` or the path of a socket. Other computers on your network can't be shared. \`--name\` picks the first part of the link; by default it is \`share-\` and six random characters.` | Uses “as is,” avoids repeating “the link,” and keeps the documented behavior concise. |
| SH-C37 | `The platform ends TLS for the link, so it can read the traffic, as it can for any app. Your server sees each visitor's address in the forwarded headers. The first share link for a new account can take a minute to answer while its certificate is issued. If the command is killed without stopping, the link shows an offline page until the 8 hours are up.` | Improves the awkward “first link of a brand new account” wording and keeps the technical facts intact. |
| SH-C38 | `For platform operators. Stop a share when it breaks the rules.` | Makes the audience and purpose clear. |

## Flags

none