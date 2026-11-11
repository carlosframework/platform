# Linked deployments slice 1: copy deck (APPROVED)

Every user-facing string slice 1 adds. APPROVED by Paul unchanged in copy
review pusrzfmwethrkkgq4azasbpo7q on 2026-11-10. Implementers use the
text verbatim, one constant per ID.

Placeholders are in braces: `{home}` is the home deployment's name,
`{account}` the Carloku account, `{app}` the public (linked) app name,
`{url}` a public app URL, `{console}` the serving console's address.
CLI lines starting `error:` are refusals printed through the CLI's
existing error prefix; the draft is the text after `error: `.

| ID | Where | Draft |
|----|-------|-------|
| LD-C01 | Task 4, approval page (`cli_approve.html`, link request): title and heading | Approve a link |
| LD-C02 | Task 4, approval page: lede | A deployment calling itself {home} is asking to link to an account on Carloku. |
| LD-C03 | Task 4, approval page: note under the name | This name was supplied by the deployment asking. Trust it only if it matches the deployment you are linking. |
| LD-C04 | Task 4, approval page: account picker label | Link it to |
| LD-C05 | Task 4, approval page: what approval grants | Approving lets {home} publish its apps under this account, at addresses on Carloku. It can do nothing else here: it can't see or change your other apps, secrets, data or billing. You can unlink it at any time from the account's Fleet tab. |
| LD-C06 | Task 4, approval page: no account the approver may link | You can't link a deployment to any of your accounts. Linking needs a role that can create apps in the account. |
| LD-C07 | Task 4, approval refused (forged POST or role lost) | You can't link a deployment to this account. Linking needs a role that can create apps in it. |
| LD-C08 | Task 4, approval page: not-me line (buttons stay the existing Approve and That wasn't me) | If you didn't just ask a deployment to link, press That wasn't me. |
| LD-C09 | Task 4, approved page | Linked. {home} can now publish apps under {account}. Go back to it: it carries on by itself. |
| LD-C10 | Task 5, `POST /api/link/publications` 409, name taken | An app called {app} already exists in {account}. Publish under another name with --name. |
| LD-C11 | Task 5, `linkedAppRefusal` 409 on every refused app door, browser and CLI (spec §6.0) | {app} is managed by its home deployment, {home}. Make this change there. To take it off Carloku, run carlos link unpublish {app} on {home}. |
| LD-C12 | Task 5, refused `domains` doors for a linked app (slice 1) | Custom domains can't be attached to an app served from a home deployment yet. Its Carloku address keeps working. |
| LD-C13 | Task 5, link door 503 when the link sync fails | Carloku couldn't update this link just now. Try again in a minute. |
| LD-C14 | Task 6, Fleet tab: section heading | Linked deployments |
| LD-C15 | Task 6, Fleet tab: section intro | Deployments you run yourself that publish apps through this account. |
| LD-C16 | Task 6, Fleet tab: empty state | No linked deployments. To link one, run carlos link create --to {console} on it. |
| LD-C17 | Task 6, card: linked when and by whom | Linked {date} by {person} |
| LD-C18 | Task 6, card: reachable | Reachable |
| LD-C19 | Task 6, card: not reachable | Not reachable |
| LD-C20 | Task 6, card: last seen | Last seen {ago} ago |
| LD-C21 | Task 6, card: never connected | Not seen yet |
| LD-C22 | Task 6, card: unlink in progress ("removing") | Removing. Its apps are already offline on Carloku. |
| LD-C23 | Task 6, card: published apps heading | Published apps |
| LD-C24 | Task 6, card: no published apps | No apps published yet. |
| LD-C25 | Task 6, card: app kind (slice 1 has only this kind) | Runs at home |
| LD-C26 | Task 6, card: Unlink button | Unlink |
| LD-C27 | Task 6, Unlink confirm text | Unlink {home}? Its published apps stop working at their Carloku addresses, and it can't publish here again unless someone links it again. The apps keep running at home. |
| LD-C28 | Task 6, Unlink confirm button | Unlink {home} |
| LD-C29 | Task 6, flash after unlink | Unlinked {home}. |
| LD-C30 | Task 6, flash when unlink fails | Could not unlink {home}. Try again. |
| LD-C31 | Task 6, account apps list: label on a linked app | Served from {home} |
| LD-C32 | Task 6, `carlos links ls`: table header | DEPLOYMENT  REACHABLE  LAST SEEN  APP  URL |
| LD-C33 | Task 6/9, `carlos links ls`: empty | no linked deployments |
| LD-C34 | Task 3, offline page: `<title>` | Offline right now |
| LD-C35 | Task 3, offline page: heading | This app is offline right now |
| LD-C36 | Task 3, offline page: body | It runs at its owner's home, and home is offline at the moment. Try again in a few minutes. |
| LD-C37 | Task 7, `link start`: serving console ignores `purpose` (too old) | error: {console} can't take links yet. it needs a newer CARLOS release |
| LD-C38 | Task 7, poll: approved answer lacks the link or address | error: {console} approved the link but its answer was incomplete. nothing was saved here. update that console, then run carlos link create again |
| LD-C39 | Task 7, poll: denied | error: the link was not approved. nothing changed |
| LD-C40 | Task 7, poll: code expired | error: the approval code expired. run carlos link create again |
| LD-C41 | Task 7, already linked (one link per deployment in slice 1) | error: this deployment is already linked to {account} on {console}. run carlos link remove first to link it somewhere else |
| LD-C42 | Task 7, any link command when not linked | error: this deployment is not linked. link it with carlos link create --to <console URL> |
| LD-C43 | Task 7, publish: home app not found | error: no app called {app} in {account} |
| LD-C44 | Task 7, publish: static site refused (slice 2) | error: {app} is a static site. only apps with instances can be published for now |
| LD-C45 | Task 7, publish: app has a password gate | error: {app} has a password. a link can't carry passwords yet, so it isn't published |
| LD-C46 | Task 7, publish: app has an admission (import) hold | error: {app} is held while its import is checked. publish it once the import is done |
| LD-C47 | Task 7, publish: no ready route to serve | error: {app} isn't running yet. deploy it, then publish it |
| LD-C48 | Task 7, unpublish: name not published | error: no published app called {app} |
| LD-C49 | Task 7, serving console answers 401 (credential refused) | error: {console} no longer accepts this deployment's link. forget it here with carlos link remove --local, then unlink it on the account's Fleet tab |
| LD-C50 | Task 8, home link handler 404 (missing header or not published) | This app is not published from here. |
| LD-C51 | Task 8, home edge 502 (pinned app not on this box) | This app isn't running on this box right now. |
| LD-C52 | Task 9, `carlos link create`: approval prompt | open this link to approve: {verification_uri} |
| LD-C53 | Task 9, `carlos link create`: code line | code: {user_code} |
| LD-C54 | Task 9, `carlos link create`: waiting | waiting for approval. press Ctrl-C to stop |
| LD-C55 | Task 9, `carlos link create`: done | linked to {account} on {console}. publish an app with carlos link publish <app> |
| LD-C56 | Task 9, `carlos link status`: link line | linked to {account} on {console} as {home} |
| LD-C57 | Task 9, `carlos link status`: connection line | connection: {connected \| reconnecting \| not connected} (box {label}) |
| LD-C58 | Task 9, `carlos link status`: no box has picked the link up yet | connection: no box has picked up the link yet |
| LD-C59 | Task 9, `carlos link status`: apps table header | APP  FROM  URL |
| LD-C60 | Task 9, `carlos link status`: no apps | no apps published |
| LD-C61 | Task 9, `carlos link status`: not linked | not linked |
| LD-C62 | Task 9, `carlos link publish` | published {app} at {url} |
| LD-C63 | Task 9, `carlos link unpublish` | unpublished {app}. {url} no longer serves it |
| LD-C64 | Task 9, `carlos link rotate` | replaced the link's key. the old key no longer works |
| LD-C65 | Task 9, `carlos link remove` | unlinked from {account} on {console}. the published apps are offline there now and still run here |
| LD-C66 | Task 9, `carlos link remove --local` | forgot the link here. Carloku still lists it: unlink it on the account's Fleet tab |
| LD-C67 | Task 9, `carlos link` usage | usage: carlos link create --to <console URL> [--name <name>] \| status \| publish <app> [--account <account>] [--name <name>] \| unpublish <name> \| rotate \| remove [--local] |
| LD-C68 | Task 9, `carlos links` usage | usage: carlos links ls --account <account> |
