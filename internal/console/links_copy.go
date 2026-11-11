package console

import "strings"

// Linked deployments' approved copy (docs/drafts/linked-deployments-copy/
// deck.md, APPROVED 2026-11-10), one constant per deck ID, verbatim.
// Placeholders stay in braces and are filled by linkCopy.
const (
	// LD-C01: the link approval page's title and heading.
	copyLD01 = "Approve a link"
	// LD-C02: the approval page's lede.
	copyLD02 = "A deployment calling itself {home} is asking to link to an account on Carloku."
	// LD-C03: the note under the deployment's name.
	copyLD03 = "This name was supplied by the deployment asking. Trust it only if it matches the deployment you are linking."
	// LD-C04: the account picker's label.
	copyLD04 = "Link it to"
	// LD-C05: what approval grants.
	copyLD05 = "Approving lets {home} publish its apps under this account, at addresses on Carloku. It can do nothing else here: it can't see or change your other apps, secrets, data or billing. You can unlink it at any time from the account's Fleet tab."
	// LD-C06: the approver holds no account they may link.
	copyLD06 = "You can't link a deployment to any of your accounts. Linking needs a role that can create apps in the account."
	// LD-C07: approval refused (a forged POST, or the role lost).
	copyLD07 = "You can't link a deployment to this account. Linking needs a role that can create apps in it."
	// LD-C08: the not-me line; the buttons stay Approve and That wasn't me.
	copyLD08 = "If you didn't just ask a deployment to link, press That wasn't me."
	// LD-C09: the approved page.
	copyLD09 = "Linked. {home} can now publish apps under {account}. Go back to it: it carries on by itself."
	// LD-C10: POST /api/link/publications 409, the name is taken.
	copyLD10 = "An app called {app} already exists in {account}. Publish under another name with --name."
	// LD-C11: linkedAppRefusal's 409 on every refused app door, browser
	// and CLI (spec §6.0).
	copyLD11 = "{app} is managed by its home deployment, {home}. Make this change there. To take it off Carloku, run carlos link unpublish {app} on {home}."
	// LD-C12: the refused domains doors for a linked app (slice 1).
	copyLD12 = "Custom domains can't be attached to an app served from a home deployment yet. Its Carloku address keeps working."
	// LD-C13: a link door's 503 when the link sync fails.
	copyLD13 = "Carloku couldn't update this link just now. Try again in a minute."
	// LD-C14: the Fleet tab's Linked deployments section heading.
	copyLD14 = "Linked deployments"
	// LD-C15: the section's intro.
	copyLD15 = "Deployments you run yourself that publish apps through this account."
	// LD-C16: the section's empty state; {console} is this console's address.
	copyLD16 = "No linked deployments. To link one, run carlos link create --to {console} on it."
	// LD-C17: a card's linked when and by whom.
	copyLD17 = "Linked {date} by {person}"
	// LD-C18: a card's reachable state.
	copyLD18 = "Reachable"
	// LD-C19: a card's not-reachable state.
	copyLD19 = "Not reachable"
	// LD-C20: a card's last seen.
	copyLD20 = "Last seen {ago} ago"
	// LD-C21: a card for a link that never connected.
	copyLD21 = "Not seen yet"
	// LD-C22: a card whose unlink is in progress ("removing").
	copyLD22 = "Removing. Its apps are already offline on Carloku."
	// LD-C23: a card's published apps heading.
	copyLD23 = "Published apps"
	// LD-C24: a card with no published apps.
	copyLD24 = "No apps published yet."
	// LD-C25: a published app's kind (slice 1 has only this kind).
	copyLD25 = "Runs at home"
	// LD-C26: a card's Unlink button.
	copyLD26 = "Unlink"
	// LD-C27: the Unlink confirm text.
	copyLD27 = "Unlink {home}? Its published apps stop working at their Carloku addresses, and it can't publish here again unless someone links it again. The apps keep running at home."
	// LD-C28: the Unlink confirm button.
	copyLD28 = "Unlink {home}"
	// LD-C29: the flash after an unlink.
	copyLD29 = "Unlinked {home}."
	// LD-C30: the flash when an unlink fails.
	copyLD30 = "Could not unlink {home}. Try again."
	// LD-C31: the account apps list's label on a linked app.
	copyLD31 = "Served from {home}"

	// The home side (Task 7): refusals the home console answers and the CLI
	// prints after its "error: " prefix, so each is the deck text after
	// "error: ". {console} is the serving console's address.

	// LD-C37: link start, the serving console ignores purpose (too old).
	copyLD37 = "{console} can't take links yet. it needs a newer CARLOS release"
	// LD-C38: the poll's approved answer lacks the link or its address.
	copyLD38 = "{console} approved the link but its answer was incomplete. nothing was saved here. update that console, then run carlos link create again"
	// LD-C39: the poll, denied.
	copyLD39 = "the link was not approved. nothing changed"
	// LD-C40: the poll, the code expired.
	copyLD40 = "the approval code expired. run carlos link create again"
	// LD-C41: already linked (one link per deployment in slice 1).
	copyLD41 = "this deployment is already linked to {account} on {console}. run carlos link remove first to link it somewhere else"
	// LD-C42: any link command when not linked.
	copyLD42 = "this deployment is not linked. link it with carlos link create --to <console URL>"
	// LD-C43: publish, the home app is not found.
	copyLD43 = "no app called {app} in {account}"
	// LD-C44: publish, a static site (slice 2).
	copyLD44 = "{app} is a static site. only apps with instances can be published for now"
	// LD-C45: publish, the app has a password gate.
	copyLD45 = "{app} has a password. a link can't carry passwords yet, so it isn't published"
	// LD-C46: publish, the app has an admission (import) hold.
	copyLD46 = "{app} is held while its import is checked. publish it once the import is done"
	// LD-C47: publish, no ready route to serve.
	copyLD47 = "{app} isn't running yet. deploy it, then publish it"
	// LD-C48: unpublish, the name is not published.
	copyLD48 = "no published app called {app}"
	// LD-C49: the serving console answers 401 (the credential refused).
	copyLD49 = "{console} no longer accepts this deployment's link. forget it here with carlos link remove --local, then unlink it on the account's Fleet tab"
)

// linkCopy fills a deck string's {placeholders} from kv pairs (key, value,
// key, value...). A key it is not given stays as written.
func linkCopy(s string, kv ...string) string {
	pairs := make([]string, 0, len(kv))
	for i := 0; i+1 < len(kv); i += 2 {
		pairs = append(pairs, "{"+kv[i]+"}", kv[i+1])
	}
	return strings.NewReplacer(pairs...).Replace(s)
}

// Linked deployments' approved addendum 1: strings that were drafts outside
// the deck, APPROVED by Paul unchanged in copy review
// jt4s7mxwamzso7k34cuvloqfr4 (2026-11-10). Use them verbatim.
const (
	// The 400 from POST /auth/cli/start for a purpose other than "link"
	// (null included); read by the home CLI.
	copyLinkStartBadPurpose = `purpose must be "link" or absent`
	// The 400 from POST /auth/cli/start for a link request with no usable
	// name; read by the home CLI.
	copyLinkStartNoName = "a link request needs the deployment's name"
	// The 400 from POST /auth/cli/start for a link request on a console
	// with no tunnel host (CARLOS_TUNNEL_HOST); read by the home CLI.
	copyLinkStartNoTunnel = "this console does not take links: it has no tunnel host"
	// The LinkSync worker's label on the operator jobs pages.
	copyLinkJobLabel = "Linked deployment sync"
	// One account in the link approval page's picker: the account's name
	// and its sqid, so two accounts of the same name are told apart.
	copyLinkPickerOption = "{name} ({sqid})"
	// The check question above the code on the link approval page, in
	// place of the person login's "Does your agent or terminal show this
	// code?".
	copyLinkCheck = "Does the terminal where you ran carlos link create show this code?"
	// The error on the link approval page when approving fails because the
	// code expired or was already used, in place of the person login's
	// "Run carlos auth login again".
	copyLinkApproveExpired = "That code has expired or was already used. Run carlos link create again for a fresh one."
)

// Linked deployments' strings NOT in the approved deck: drafts awaiting the
// copy-review addendum, one place so the review can read them together and
// the approved text lands in one edit.
const (
	// The 503 an app door answers when the linked-app guard could not read
	// whether the app is linked (linkedAppRefusal fails closed).
	copyLinkedCheckFailed = "Could not check this app just now. Try again in a minute."
	// The 429 from POST /api/link/publications when the link has spent its
	// daily create budget; read by the home CLI.
	copyLinkPublishRateLimited = "this link has published as many apps as it may today. Try again tomorrow"
	// POST /api/link/publications' refusals where app create's words would
	// misdirect under carlos link publish (they say "create the app", or
	// point at carlos deploy --temporary, with em dashes); read by the home
	// CLI after its "error: " prefix. "that name is reserved" is app
	// create's, reused unchanged.
	copyLinkPublishInvalidName       = "invalid app name. use lowercase letters, digits and dashes, starting with a letter"
	copyLinkPublishTemporaryReserved = "names starting with tmp- are kept for temporary sites. publish under another name with --name"
	copyLinkPublishFailed            = "could not publish the app. try again"
	copyLinkPublishStoreFailed       = "could not check the release store. try again"
	// The 503 from POST /api/link/publications on a console with no apps
	// domain (CARLOS_APPS_DOMAIN), so no public address to give; read by
	// the home CLI.
	copyLinkNoAppsDomain = "this console has no apps domain, so it cannot publish apps"
	// The 409 from the publish and unpublish doors on a console with host
	// claims on, where no claim operation gates a linked app's row; read by
	// the home CLI.
	copyLinkedHostClaim = "this console cannot publish linked apps while host claims are on"
	// The Fleet tab's flash after an Unlink whose revocation the hub
	// registry has not applied yet (unlink's errUnlinkPending): unlinked on
	// the console, the connection not cut yet, retried by itself.
	copyLinkUnlinkPending = "Unlinked {home} here. Carloku has not cut its connection yet and keeps trying by itself. Until it does, its apps may still answer."
	// The person CLI's 202 from DELETE /api/cli/links/{account}/{id} in the
	// same case, beside {"revocation":"pending"}; read by the CLI.
	copyLinkUnlinkPendingCLI = "unlinked {home} here. Carloku has not cut its connection yet and keeps trying by itself. until it does, its apps may still answer"
	// A card in the removing state while the hub registry still holds the
	// link's connection or an app's address (the revocation pending), in
	// place of LD-C22, whose "already offline" is not yet true then.
	copyLinkRemovingPending = "Removing. Carloku has not cut its connection yet, so its apps may still answer."
	// A card in the removing state when the hub registry could not be read
	// to say whether the connection is cut (neither LD-C22 nor the pending
	// line is known to be true then).
	copyLinkRemovingUnknown = "Removing. Carloku could not check just now whether its connection is cut."
	// The Fleet tab's flash, and the person CLI list's 503, when the
	// account's links or their state could not be read.
	copyLinksReadFailed = "Your linked deployments could not be read just now."
	// Completes the owner gate's 403 ("only an account owner can ...") at
	// DELETE /api/cli/links/{account}/{id}; read by the CLI.
	copyLinkUnlinkOwnerPurpose = "unlink a deployment"
	// The 404 from DELETE /api/cli/links/{account}/{id} for an ID the
	// account has no link under; read by the CLI.
	copyLinkNoSuchLink = "no linked deployment {id} in {account}"

	// A linked app's overview on Carloku (Fable final review, Important
	// 3): under LD-C31's "Served from {home}", what lives where.
	copyLinkedOverviewManaged = "{app} runs on {home}, a deployment linked to this account. Its deploys, settings, instances and logs are managed there. Here you can see its traffic and protection."
	// The label before the linked app's public address.
	copyLinkedOverviewAddress = "Public address"
	// The link to the account's billing page, where the app's usage is,
	// when billing is on.
	copyLinkedOverviewUsage = "Usage is on the account's billing page."

	// The home console (Task 7), read by the home CLI after its "error: "
	// prefix.
	//
	// The 400 from POST /api/cli/link/start when --to is not a console
	// address the home can send its key to.
	copyHomeLinkBadURL = "{console} is not a console address. give it as https://<host>"
	// The 503 from every home link door on a console with no registry
	// (CARLOS_REGISTRY), where a link could not be kept.
	copyHomeLinkNoRegistry = "this console has no registry, so it can't hold a link"
	// The 409 from POST /api/cli/link/start when the registry file, or a
	// journal SQLite keeps beside it (-wal, -shm, -journal), can be read by
	// other users on the machine, so the link's key must not be written
	// there.
	copyHomeLinkRegistryReadable = "other users on this machine can read the registry file or its journal files (registry.db-wal, -shm, -journal), so the link's key can't be kept there. make them all readable only by the agent (mode 0640) and try again"
	// The 502 when the serving console could not be reached.
	copyHomeLinkUnreachable = "could not reach {console}. try again"
	// The 502 when the serving console answered with a status and no
	// message of its own.
	copyHomeLinkServingStatus = "{console} answered {status}. try again"
	// The 503 when the home link or the routes could not be read.
	copyHomeLinkReadFailed = "the link could not be read just now. try again"
	// The poll's failure when the approved link could not be saved here.
	copyHomeLinkSaveFailed = "the link was approved but could not be saved here. unlink it on the account's Fleet tab, then run carlos link create again"
	// The 500 from publish when the serving console published the app but
	// the home could not record it, so home does not serve it yet.
	copyHomeLinkPublishSaveFailed = "{app} was published on {console} but could not be recorded here, so it isn't served yet. run carlos link publish again"
	// The 500 from rotate when the serving console replaced the key but
	// the home could not save the new one (nor its pending flag: they are
	// one write), so the home holds only the old key, which the serving
	// console no longer accepts. The recovery is LD-C49's.
	copyHomeLinkRotateNotSaved = "{console} replaced the link's key, but the new key could not be saved here, so this deployment's link stops working. forget it here with carlos link remove --local, then unlink it on the account's Fleet tab"
	// The 409 from publish with no --account when more than one account
	// has an app of that name.
	copyHomeLinkAmbiguousApp = "more than one account here has an app called {app}. name its account with --account"
	// The 404 from publish with no --account when no account has the app.
	copyHomeLinkNoSuchApp = "no app called {app} on this deployment"
	// The 202 from DELETE /api/cli/link while the serving console has
	// unlinked this deployment but not yet cut its connection (its 202
	// {"revocation":"pending"}); the home keeps the link until it has.
	copyHomeLinkUnlinkPending = "{console} has unlinked this deployment but has not cut its connection yet, and keeps trying by itself. run carlos link remove again to finish here"
)
