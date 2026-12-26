package console

// The structural role gate (spec §3b). Every /api/cli/ door names the roles
// that may reach it AT REGISTRATION, and a service principal that lacks the
// role is refused before the handler runs.
//
// The order is: bearer -> principal (401) -> role (403) -> scope (404) ->
// budget (429) -> handler. Role BEFORE scope is deliberate. A role refusal
// reads neither the account segment nor the database, so it is a constant
// function of the door and the caller's own role — identical whether the
// named account exists, belongs to someone else, or belongs to the caller.
// There is nothing in it to leak. Checking scope first would instead make the
// pair of answers a membership oracle: 404 for an account you do not hold,
// 403 for one you do.

import (
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/svcrole"
)

// mintDoors, fleetDoors and policyDoors are the three families no role may
// ever reach. Listed as substrings of the registered pattern, because that is
// the shape the table is keyed on. /api/cli/services/ was a standing guard
// before those doors existed; it is a live assertion now that they do, and it
// covers all four of them (create, list, rotate, revoke) with one entry.
//
// These lists are the INTENT-level pin, and they exist because closedDoors
// below is only bookkeeping. closedDoors says "these twelve are registered
// with the zero Set"; a commit that reopened a door and edited that list in
// the same breath would stay green. These say WHICH DOORS MAY NEVER OPEN,
// whatever the registration currently says, so reopening one takes an edit
// that has to argue with the words next to it.
//
// policyDoors is instances-manifest: enabling writes the manifest that bounds
// which domain, pool, regions and channel an app may ever be brought up on.
// A credential the app itself holds must not rewrite the bounds it runs
// inside, which is a fact about the door's subject and not about any role.
// /{app}/updates is the same manifest's update policy (settings spec §3.2),
// including which settings an instance may change itself: the bound on the
// instance credential, which that credential must never widen.
// /{app}/policy is the operator's app policy (instance sizes and egress spec
// §6): the private addresses an app's instances may reach and the sizes they
// run at. The same fact about its subject: an app's credential must never
// widen what its own instances may reach.
// /{app}/interactive is the interactive sessions setting (rootfs apps spec
// §5.10): whether members may open a live shell on the app's instances. An
// app's credential must never open that door onto itself.
//
// The email family adds one entry to each list, and both are facts about the
// door's subject rather than about any role:
//
// /email/credentials (create and revoke, one substring) is a MINT door. It
// is the only door in the whole API that hands a plaintext sending secret
// back to its caller — store's equivalent seals its secret into config and
// the console keeps no key to open it. That reply is a standing authority to
// send as the account's verified domain, it outlives the request, and no
// on-platform app needs it (enable delivers credentials as env instead). So
// it belongs beside instance-token and the services family: the caller it
// exists for is a person.
//
// /email/pause is a POLICY door. It is the abuse brake, and the same request
// raises the tenant's daily cap — the bound the tenant sends inside. A
// credential must no more raise its own sending cap than rewrite the
// manifest it runs under.
//
// /inference/enable and /inference/disable (inference plan 4 Task 8, R5) are
// MINT doors: enable mints an app key that spends the account's money,
// sealed into the app's config, and disable retires it. A credential must
// not mint or retire a spending credential, so both are a person's acts.
//
// systemDoors is the `carlos system` family (apisystem.go), and it is the
// widest subject of the four: the PLATFORM's own binary on every box in the
// deployment. A credential reaching one of these could point the whole fleet
// at a binary of its choosing, which is not a wider version of any workload's
// authority — it is the end of the boundary the roles are drawn inside. One
// substring covers all eight doors, and no role may ever reach any of them.
//
// The one exception to "a credential never mints a credential" is not in
// mintDoors on purpose: the platform door POST
// /api/cli/platform/{account}/customers/{customer}/credentials, which only
// the platform role reaches (AGENTS.md, "Rules this repo has paid for",
// names it and its limits). Its pin is
// TestCustomerCredentialNeverReachesPersonOrMintDoors: what it mints reaches
// none of these doors, nor itself.
var (
	mintDoors   = []string{"/instance-token", "/door-keys", "/api/cli/services/", "/email/credentials", "/api/cli/shares/", "/inference/enable", "/inference/disable"}
	fleetDoors  = []string{"/api/cli/fleets/"}
	policyDoors = []string{"/instances-manifest", "/{app}/updates", "/{app}/routes", "/email/pause", "/push/pause", "/build-probe", "/{app}/swap", "/{app}/policy", "/{app}/interactive"}
	systemDoors = []string{"/api/cli/system/"}
)

// closedDoors is the exact set of /api/cli/ patterns registered with the zero
// Set — the Set that permits nothing, including admin.
//
// The list is spelled out rather than derived, and asserted as an EQUALITY,
// because the two ways of getting this wrong pull in opposite directions. A
// door that forgot to name its roles must fail (it would be an accidental
// zero Set, unreachable by every credential, and silently so). A door that
// must be shut but is not must fail too (it would be an escalation path).
// Only an equality catches both; "no empty Sets" catches neither, and "these
// are empty" catches only the first.
var closedDoors = []string{
	// Claimed app source: people (owners and members) only; no service or
	// app credential may fetch an app's source.
	"GET /api/cli/apps/{account}/{app}/source",
	"GET /api/cli/fleets/{account}/{fleet}",
	"GET /api/cli/system/managed-fleets",
	"PUT /api/cli/system/managed-fleets",
	"POST /api/cli/system/managed-fleets/confirm-gone",
	// Deployment-wide scanning policy. There is no {account} to scope a
	// service credential to, and enabling it starts reading tenant bytes
	// across every store on the deployment — an owner's decision, not a
	// credential's.
	"GET /api/cli/system/antivirus",
	"GET /api/cli/system/pdf",
	"GET /api/cli/system/media",
	"POST /api/cli/system/antivirus",
	"POST /api/cli/system/antivirus/rotate-webhook-key",
	// Resolving an unknown transfer in is an operator's (a person's) act.
	"POST /api/cli/system/domains/purchases/{id}/resolve",
	// Platform GeoIP (geoip spec §4.2): deployment-wide, operator-only, a
	// person's decision. Publishing replaces what every edge serves.
	"PUT /api/cli/system/geoip",
	"GET /api/cli/system/geoip",
	"DELETE /api/cli/system/geoip",
	// The seeds floor (seeded-instances spec §3.3): deployment-wide and
	// operator-only. Publishing arms a floor every box enforces.
	"POST /api/cli/system/seeds-floor",
	// Legacy route assignments (seeded-instances spec §6.4): operator-only.
	// An assignment lets an import take over routes filed under the
	// operator account.
	"POST /api/cli/system/legacy-routes",
	// The lifetimes cutover (self-serve moves plan 1): deployment-wide and
	// operator-only. It closes the console to legacy record work.
	"POST /api/cli/system/lifetimes/cutover",
	// The inference operator doors (inference plan 4 Task 6): credits, the
	// credit wait, aliases and prices. Deployment-wide money and model
	// settings, a system operator's (a person's) acts.
	"POST /api/cli/system/inference/credits",
	"GET /api/cli/system/inference/credits/{id}",
	"PUT /api/cli/system/inference/aliases/{name}",
	"PUT /api/cli/system/inference/prices/{alias}",
	// carlos inference authority recover (inference plan 4 Task 7): retires
	// every app key after a console restore, an operator's act.
	"POST /api/cli/system/inference/authority/recover",
	// The inference customer doors (inference plan 4 Task 8): enable mints
	// and disable retires an app key that spends the account's money, a
	// person's act (R5); account status and models read the account's own
	// money. App status is not here: it keeps the relay's Allow(Admin).
	"POST /api/cli/apps/{account}/{app}/inference/enable",
	"POST /api/cli/apps/{account}/{app}/inference/disable",
	"GET /api/cli/accounts/{account}/inference",
	"GET /api/cli/accounts/{account}/inference/models",
	// A credential may never mint a credential, including itself. This is
	// the escalation cut of spec §3 (the one exception and its limits:
	// AGENTS.md, "Rules this repo has paid for").
	"POST /api/cli/apps/{account}/{app}/instance-token",
	// The sign-in gate: people only (sign-in gate spec §22 item 2).
	"PUT /api/cli/apps/{account}/{app}/signin-gate",
	"DELETE /api/cli/apps/{account}/{app}/signin-gate",
	// The deploy watch's sign-in pass: people only (spec §7, R6).
	"POST /api/cli/apps/{account}/{app}/instances/{host}/signin-pass",
	// Door keys (#175 P7) are credentials too: minting one is the same cut,
	// and listing and revoking them are closed with it, as the services
	// family's are.
	"GET /api/cli/apps/{account}/{app}/door-keys",
	"POST /api/cli/apps/{account}/{app}/door-keys",
	"POST /api/cli/apps/{account}/{app}/door-keys/{id}/revoke",
	// Enabling instances writes the MANIFEST — standing policy about which
	// domain, pool, regions and channel the app may ever be brought up on.
	// A credential the app itself holds must not rewrite the bounds it runs
	// inside, and none ever has: handleAPIInstanceEnable gates on
	// apiAccountApp, which could not see a non-person at all. Closing it at
	// the registration says so where the role table can be read.
	"GET /api/cli/apps/{account}/{app}/routes",
	"PUT /api/cli/apps/{account}/{app}/instances-manifest",
	// The app's instance update policy (settings spec §3.2) is written onto
	// that same manifest: which settings an instance may change itself, and
	// the defaults new and existing instances follow. Shut for the manifest
	// door's reason, and the instance-bound credential (#155 step 6) does not
	// open it either: an instance must not widen its own control.
	"PUT /api/cli/apps/{account}/{app}/updates",
	// The fleet-wide live tenancy read (discussion #11). Shut to every
	// credential for a reason that is about the door's SUBJECT rather than
	// any role: the answer names every account's instances on every box.
	// There is no app-scoped reading of it — narrowing it to the caller's
	// own account would be a different door answering a different question —
	// so no service role can be the right holder, whatever roles exist
	// later. The operator check itself is in the handler, because cliRoute's
	// Set only narrows service principals and a person always passes it.
	"GET /api/cli/status/instances",
	// carlos status --layout (plan 4, task 5): the same fleet-wide,
	// subject-shaped cut as the door above — which layout every instance on
	// every box is on is an operator's view, not any one app's, so no
	// service role is the right holder here either.
	"GET /api/cli/status/layout",
	// Enrolling a BOX into a fleet, and rotating or detaching one, is a
	// human act with a machine's credentials as its output. Same cut.
	"POST /api/cli/fleets/{account}/new",
	"POST /api/cli/fleets/{account}/managed-plan",
	"POST /api/cli/fleets/{account}/{fleet}/managed-boxes",
	"GET /api/cli/fleets/{account}",
	"POST /api/cli/fleets/{account}/{fleet}/boxes",
	"POST /api/cli/fleets/{account}/{fleet}/boxes/{label}/rotate",
	"POST /api/cli/fleets/{account}/{fleet}/boxes/{label}/detach",
	"POST /api/cli/fleets/{account}/{fleet}/boxes/{label}/drain",
	"POST /api/cli/fleets/{account}/{fleet}/boxes/{label}/maintenance/start",
	"POST /api/cli/fleets/{account}/{fleet}/boxes/{label}/maintenance/end",
	"POST /api/cli/fleets/{account}/{fleet}/boxes/{label}/remove",
	"POST /api/cli/fleets/{account}/{fleet}/boxes/{label}/tags",
	"POST /api/cli/fleets/{account}/{fleet}/remove",
	// Tying an unlabelled fleet record to the box serving it (fleet record
	// labels spec §5) decides where the fleet keeps the instance: the
	// fleet doors' cut, and owner-gated inside.
	"POST /api/cli/apps/{account}/{app}/instances/{host}/label",
	// Setting a fleet's secrets key decides who can read the fleet's future
	// secrets. Same cut, and owner-gated inside.
	"PUT /api/cli/fleets/{account}/{fleet}/secrets-key",
	// A linked deployment's card, listed and unlinked by a person: the
	// Fleet tab's section for the CLI (linked deployments spec §5.3, §5.4).
	// Same cut as the fleet doors; the unlink is owner-gated inside.
	"POST /api/cli/shares/{account}",
	"POST /api/cli/system/shares/stop",
	"GET /api/cli/links/{account}",
	"DELETE /api/cli/links/{account}/{id}",
	// The home side of a link: this deployment's own link to a serving
	// console (linked deployments spec §5.1-§5.3). Deployment-wide like
	// the system doors, and gated inside the same way (apiSystemRoller).
	"POST /api/cli/link/start",
	"GET /api/cli/link",
	"POST /api/cli/link/publications",
	"DELETE /api/cli/link/publications/{name}",
	"POST /api/cli/link/rotate",
	"DELETE /api/cli/link",
	// Minting, rotating and revoking a SERVICE credential is the same cut
	// seen from the other side: these are the doors that hand out authority,
	// so a credential must never reach them — not even the admin one, and
	// not even to rotate itself. Owner-gated inside, for a person.
	"POST /api/cli/services/{account}",
	"GET /api/cli/services/{account}",
	"POST /api/cli/services/{account}/{name}/rotate",
	"POST /api/cli/services/{account}/{name}/revoke",
	// Minting a STANDALONE SMTP credential is the same cut again, and the
	// sharpest case of it: this door's 200 body carries the password in
	// plaintext, because a standalone credential is displayed once and
	// nothing else ever will (spec §6b). A service credential that could
	// call it would convert "may deploy this app" into "may send as this
	// account's domain" — with no delivery step, no config seal, and no
	// expiry. Revoke is closed with it for the services family's symmetry:
	// nothing a service could have minted here exists for it to clean up.
	"POST /api/cli/apps/{account}/{app}/email/credentials",
	"DELETE /api/cli/apps/{account}/{app}/email/credentials/{name}",
	// The email abuse brake. It already resolves an ADDRESS against
	// CARLOS_MAIL_OPERATORS, which no service principal can hold, so any
	// role named here would be a registration that lies about who gets in.
	// It also raises the daily cap in the same request, which is an
	// authority grant rather than a runtime toggle.
	"POST /api/cli/apps/{account}/{app}/email/pause",
	// The push brake (platform push submission Task 5): a platform
	// operator's, a person, which no service principal can be.
	"POST /api/cli/apps/{account}/{app}/push/pause",
	// Applying for and deciding an account-level storage entitlement are
	// person-only acts. An admin service credential belongs to an app and may
	// neither speak for the account owner nor grant its account permission to
	// mint deployment-owned cloud estate. The queue is closed with its writes
	// so machine credentials cannot enumerate applicants and their notes.
	// Turning a store's versioning on or off (store versioning spec,
	// decision 5): an app holding an Admin service credential must not be
	// able to weaken its own store's history.
	"POST /api/cli/apps/{account}/{app}/store/versioning",
	"POST /api/cli/accounts/{account}/store/apply",
	"POST /api/cli/accounts/{account}/store/approve",
	"POST /api/cli/accounts/{account}/store/decline",
	"GET /api/cli/store/approvals",
	// An account's plan, packs and sponsored limits are a fleet operator's
	// decision (plans-caps-packs spec §4, §8.7); no machine credential reads
	// or sets them.
	"GET /api/cli/accounts/{account}/domains/purchases/{id}",
	"POST /api/cli/accounts/{account}/domains/check",
	"POST /api/cli/accounts/{account}/domains/purchases",
	"POST /api/cli/accounts/{account}/domains/transfers/check",
	"POST /api/cli/accounts/{account}/domains/transfers",
	// An account's domains are read by its people (members), and its saved
	// contacts are the owner's personal data: no machine credential.
	"GET /api/cli/accounts/{account}/domains",
	"GET /api/cli/accounts/{account}/domains/contacts",
	"POST /api/cli/accounts/{account}/domains/contacts",
	"PUT /api/cli/accounts/{account}/domains/contacts/{id}",
	"DELETE /api/cli/accounts/{account}/domains/contacts/{id}",
	// Pointing a bought domain is the owner's act, a person's (domainpoint.go).
	"POST /api/cli/apps/{account}/{app}/domains/point",
	"GET /api/cli/accounts/{account}/plan",
	"POST /api/cli/accounts/{account}/plan",
	// Looking a person up by address is an operator's act.
	"GET /api/cli/ops/people/{address}",
	// Granting platform status is an operator's act; no credential reaches it.
	"GET /api/cli/accounts/{account}/platform",
	"PUT /api/cli/accounts/{account}/platform",
	"POST /api/cli/accounts/{account}/platform/revoke",
	// An account's subdomain, and the inventory of labels no account
	// holds, are a platform operator's (account subdomains spec §4.3): a
	// person, never a machine credential. The handler admits
	// platformOperator only.
	"GET /api/cli/accounts/{account}/subdomain",
	"POST /api/cli/accounts/{account}/subdomain",
	"DELETE /api/cli/accounts/{account}/subdomain",
	"GET /api/cli/system/subdomain-inventory",
	// Billing problems are settled by a fleet operator in the provider's
	// dashboard (plans 6a, Calls 1 and 2); no machine credential lists or
	// closes them.
	"GET /api/cli/billing/problems",
	"GET /api/cli/billing/revenue",
	"GET /api/cli/billing/payments",
	"POST /api/cli/billing/problems/{id}/close",
	// Marking an account as a house account makes its checkout free (plans
	// 6b, Task 14): a fleet operator's decision, never a machine credential's.
	"POST /api/cli/billing/house",
	// Moving a route between channels decides what that route SERVES, which
	// is release authority wearing a config-shaped hat: a credential the app
	// itself holds must not be able to walk its own route onto a channel
	// whose rules it never met. Shut for the same reason the manifest door
	// is — an app may not rewrite the bounds it runs inside.
	"POST /api/cli/apps/{account}/{app}/instances/{host}/channel",
	// Instance update settings (settings spec §3.3): a member's preference
	// about which authorized build an instance runs. svcrole.Instance is
	// app-wide, so it would let one instance's code pin a sibling; the
	// instance-bound credential that may reach these is #155 step 6.
	"GET /api/cli/apps/{account}/{app}/instances/{host}/updates",
	"PUT /api/cli/apps/{account}/{app}/instances/{host}/updates",
	// "Update now" (settings plan 3 Task 7) asks root to move this instance:
	// the same app-wide reason, and fast_track is an account owner's alone.
	"POST /api/cli/apps/{account}/{app}/instances/{host}/updates/install",
	// The `carlos db` replica door (apidb.go) serves the whole customer
	// database, file by file. No credential the app holds needs it: the app
	// reads its own database live, and CI has no business pulling
	// production data. Shut to every role, admin included (spec 2026-09-02
	// §6, "Who may open it").
	"GET /api/cli/apps/{account}/{app}/db/{host}/ltx/{level}",
	"GET /api/cli/apps/{account}/{app}/db/{host}/ltx/{level}/{span}",
	// The forwarded `carlos db` read (db region forward spec §9.1) runs the
	// same door's gate for an instance in another region and relays its
	// rows: the same cut.
	"POST /api/cli/apps/{account}/{app}/db/{host}/reads",
	// The six `carlos run` doors are not here: since the service runs spec
	// (2026-10-24 §1, amending run spec §2 ruling 1) they take the run role
	// and no other, Admin included, through svcrole.Exactly. runDoors below
	// pins that.
	// The build probe is what `carlos deploy`'s watch TRUSTS in place of the
	// X-Carlos-Version header — the header being the thing that reports a
	// release before any process has restarted. A credential that could
	// repoint the probe could therefore make its own deploys report success
	// over a process that never cycled, which is the precise failure the
	// probe exists to prevent. Setting it is a person's one-time act.
	"POST /api/cli/apps/{account}/{app}/build-probe",
	// The swap policy (zero-downtime spec §4.1, §11): whether a release runs
	// beside the previous build on the instance's database. "Changed only by
	// app members": a credential the app holds must not choose what its own
	// migrations run beside.
	"PUT /api/cli/apps/{account}/{app}/swap",
	"PUT /api/cli/apps/{account}/{app}/copies",
	// The app's icon: a person's setting, no part of a deploy.
	"PUT /api/cli/apps/{account}/{app}/icon",
	"DELETE /api/cli/apps/{account}/{app}/icon",
	// The interactive sessions setting (rootfs apps spec §5.10): whether
	// members may open a live shell into production data on the app's
	// instances. A credential the app holds must not open that for itself;
	// turning it on is an account owner's act, in the handler.
	"PUT /api/cli/apps/{account}/{app}/interactive",
	// Its read (passkey gate spec §6.4, carlos apps interactive): a person's
	// view of who approves a session; person only, as the PUT.
	"GET /api/cli/apps/{account}/{app}/interactive",
	// The poll door of a settings approval that PUT made (interactive
	// passkey gate spec §6.3): it answers only the person's credential that
	// asked, so no credential the app holds has any business there.
	"GET /api/cli/apps/{account}/{app}/interactive/approvals/{id}",
	"DELETE /api/cli/apps/{account}/{app}/interactive/approvals/{id}",
	// The interactive session door (rootfs apps spec §5.10): a live shell
	// into production data on one instance. People only, the run role
	// included in the refusal: a credential the app holds must never open a
	// terminal on its own instances.
	"GET /api/cli/apps/{account}/{app}/instances/{host}/interactive",
	// The app policy (instance sizes and egress spec §6): operator-only, both
	// the read and the write. Its egress allow opens private addresses to an
	// app's instances, so a credential the app holds must never widen it, and
	// no service role is the right holder of an operator's decision.
	"GET /api/cli/apps/{account}/{app}/policy",
	"PUT /api/cli/apps/{account}/{app}/policy",
	"PUT /api/cli/apps/{account}/{app}/policy/process-size",
	// An app's region (appregionset.go): an account owner or a deployment
	// operator changes it, a person in either case.
	"GET /api/cli/apps/{account}/{app}/region",
	"PUT /api/cli/apps/{account}/{app}/region",
	// The sidecar manifest, shut for the instances manifest's reason and one
	// of its own. It is standing policy — which domain, pool, regions and
	// channel a sidecar may ever come up on — and it also carries `args`,
	// the argv the platform execs after the release binary. A credential the
	// app itself holds must not be able to rewrite what its own boxes will
	// exec on its behalf. The five sidecar doors beside it stay open to the
	// instance role, which is the point of the family: an app process mints
	// a bot per member, inside bounds a person set.
	"PUT /api/cli/apps/{account}/{app}/sidecars-manifest",
	// The placements write (#447, spec §6.2): the only way into regional
	// mode, fixing where a hostname is served in every region and its
	// capabilities for the claim's life. A person's act: no credential the
	// app holds, and no team credential, may make a name regional.
	"PUT /api/cli/apps/{account}/{app}/domains/{host}/placements",
	// Imported certificates (#1429): a platform operator's act, a person's.
	"PUT /api/cli/apps/{account}/{app}/domains/{host}/cert",
	"DELETE /api/cli/apps/{account}/{app}/domains/{host}/cert",
	// `carlos system` (apisystem.go): what the whole deployment RUNS. The
	// same cut as the mint and fleet doors, taken over the substrate every
	// tenant sits inside rather than over one account's credentials, so it
	// is shut to every role including admin. The owner check is in the
	// handlers, because a person passes cliRoute's Set regardless.
	"GET /api/cli/system/status",
	// /fleet/backups as JSON (member backups 2b): apiSystemRoller, as
	// status.
	"GET /api/cli/system/backups",
	// The fleet's alert incidents as JSON: apiSystemRoller, as status.
	"GET /api/cli/system/ha-readiness",
	"GET /api/cli/system/incidents",
	"POST /api/cli/system/update",
	"GET /api/cli/system/jobs/{id}",
	"PUT /api/cli/system/upload",
	"POST /api/cli/system/rollback",
	// Per-box update holds (#1442): the same subject, the same cut.
	"POST /api/cli/system/hold",
	"POST /api/cli/system/hold/release",
	// Cancelling an unpublished executable activation (claim plan 9, I-4)
	// frees a channel for the next promote or rollback: the same subject,
	// the same cut.
	"POST /api/cli/system/activation/cancel",
	// The layout door (plan 5): the fleet's instance layout is the
	// substrate every tenant sits inside, the same cut as the five above.
	"GET /api/cli/system/layout",
	"POST /api/cli/system/layout",
	// Pointer digests (#253, spec §4.6): every account's emission marker,
	// and the report of channels still without digests. Deployment-wide and
	// root-signed, the same cut as the update doors.
	"GET /api/cli/system/pointer-digests",
	"POST /api/cli/system/pointer-digests",
	// The hostname history's status (nearest-region never-reuse): an
	// operator's deployment-wide view, the same cut.
	"GET /api/cli/system/hosts-used/status",
	// `carlos channels resign`: the console signs digests a person has
	// confirmed. A credential never confirms on a person's behalf.
	"POST /api/cli/apps/{account}/{app}/channels/resign",
	// `carlos canary retire` (#1634): deleting a canary's pointer is a
	// person's act, like the browser's Retire.
	"POST /api/cli/apps/{account}/{app}/canary/retire",
	// `carlos releases authorize`: the console signs a promotion record for
	// the digest a person confirmed. The GET is closed with it, as the
	// pointer-digests read is: a credential has no plan to confirm.
	"GET /api/cli/apps/{account}/{app}/releases/{version}/authorize",
	"POST /api/cli/apps/{account}/{app}/releases/{version}/authorize",
	// `carlos releases authorize --all` (#1684): the console re-signs, with
	// its root key, records the account's own deploy credentials signed. A
	// credential never vouches for what it signed; the GET is closed with
	// it, as authorize's is.
	"GET /api/cli/apps/{account}/{app}/releases/unbound",
	"POST /api/cli/apps/{account}/{app}/releases/unbound",
	// Adopting, releasing and forking an environment into or out of a
	// team scope (team-scoped credentials §5) change what a credential
	// reaches, and fork moves sealed secrets into a scope's reach: an
	// owner's acts, through the gate services create uses, and never a
	// credential's — least of all the team credential whose reach they set.
	"POST /api/cli/apps/{account}/{app}/environments/{name}/adopt",
	"POST /api/cli/apps/{account}/{app}/environments/{name}/release",
	"POST /api/cli/apps/{account}/{app}/environments/fork",
}

// runDoors are the six `carlos run` doors (service runs spec §1, and § 3's
// key lookup). They are
// the one family registered with svcrole.Exactly: the run role reaches them
// and NO other role does, Admin included, so a credential that may provision
// instances cannot run commands on them unless it was minted for that.
var runDoors = []string{
	"POST /api/cli/apps/{account}/{app}/instances/{host}/runs",
	"GET /api/cli/apps/{account}/{app}/instances/{host}/runs",
	"GET /api/cli/apps/{account}/{app}/instances/{host}/runs/{id}",
	"POST /api/cli/apps/{account}/{app}/instances/{host}/runs/{id}/cancel",
	"POST /api/cli/apps/{account}/{app}/instances/{host}/runs/{id}/expire",
	"POST /api/cli/apps/{account}/{app}/instances/{host}/runs/{id}/ack",
}

// TestRunDoorsTakeOnlyTheRunRole is the route-role table's row for the run
// doors, and the only doors the run role reaches.
func TestRunDoorsTakeOnlyTheRunRole(t *testing.T) {
	s := newConsoleFixture(t).srv
	isRunDoor := map[string]bool{}
	for _, pattern := range runDoors {
		isRunDoor[pattern] = true
		set, ok := s.cliRoles[pattern]
		if !ok {
			t.Errorf("%s is not registered", pattern)
			continue
		}
		if got := set.Roles(); len(got) != 1 || got[0] != svcrole.Run {
			t.Errorf("%s takes roles %v, want exactly [run]", pattern, got)
		}
		for _, r := range svcrole.All() {
			if r != svcrole.Run && set.Permits(r) {
				t.Errorf("%s is reachable by role %q; only run may reach a run door", pattern, r)
			}
		}
		if set.Permits(svcrole.Admin) {
			t.Errorf("%s admits Admin", pattern)
		}
	}
	for pattern, set := range s.cliRoles {
		if set.Permits(svcrole.Run) && !isRunDoor[pattern] {
			t.Errorf("%s is reachable by the run role, which reaches the run doors only", pattern)
		}
	}
}

// usageDoors is the intent list for the usage role (instance usage design
// §9): the one door it reaches. The role is outside Admin's union and
// Allow refuses it, so no later Allow(...) registration can hand a usage
// credential a second door; this list says which door it has.
var usageDoors = []string{
	"GET /api/cli/apps/{account}/{app}/usage",
}

// TestUsageDoorIsTheOnlyUsageDoor: with the switch on, the only registered
// door whose Set permits Usage is the usage door, and it takes exactly the
// analytics read's holders plus Usage. In the source, the only declaration
// naming Usage is that door's, built with Exactly: no Allow-built Set
// carries it (Allow panics on it besides).
func TestUsageDoorIsTheOnlyUsageDoor(t *testing.T) {
	s := usageFixture(t, true).srv
	var reach []string
	for pattern, set := range s.cliRoles {
		if set.Permits(svcrole.Usage) {
			reach = append(reach, pattern)
		}
	}
	sort.Strings(reach)
	if !slices.Equal(reach, usageDoors) {
		t.Errorf("the usage role reaches %q, want exactly %q", reach, usageDoors)
	}
	for _, pattern := range usageDoors {
		set, ok := s.cliRoles[pattern]
		if !ok {
			t.Errorf("%s is not registered with the switch on", pattern)
			continue
		}
		if got := set.Roles(); !slices.Equal(got, []svcrole.Role{svcrole.Admin, svcrole.Instance, svcrole.Operate, svcrole.Usage}) {
			t.Errorf("%s takes %v, want [admin instance operate usage]", pattern, got)
		}
	}
	fset, files := parseConsoleSource(t)
	lit := findRouteDecls(t, fset, files)
	var named []string
	for _, el := range lit.Elts {
		cl, ok := el.(*ast.CompositeLit)
		if !ok {
			continue
		}
		var pattern string
		var allow ast.Expr
		for _, e := range cl.Elts {
			kv, ok := e.(*ast.KeyValueExpr)
			if !ok {
				continue
			}
			switch id, _ := kv.Key.(*ast.Ident); {
			case id == nil:
			case id.Name == "Pattern":
				pattern, _ = stringLit(kv.Value)
			case id.Name == "Allow":
				allow = kv.Value
			}
		}
		if allow == nil || !mentionsIdent(allow, "Usage") {
			continue
		}
		named = append(named, pattern)
		var fun ast.Expr
		if call, ok := allow.(*ast.CallExpr); ok {
			fun = call.Fun
		}
		exactly := false
		if sel, ok := fun.(*ast.SelectorExpr); ok {
			pkg, isID := sel.X.(*ast.Ident)
			exactly = isID && pkg.Name == "svcrole" && sel.Sel.Name == "Exactly"
		}
		if !exactly {
			t.Errorf("%s at %s names Usage outside svcrole.Exactly", pattern, fset.Position(allow.Pos()))
		}
	}
	sort.Strings(named)
	if !slices.Equal(named, usageDoors) {
		t.Errorf("declarations naming Usage: %q, want exactly %q", named, usageDoors)
	}
}

// Emailing the owner of what was suspended is a person's decision. Like
// every operator door it answers a credential with a bare 404, not the
// closed door's 403 (TestOperatorActionEmails).
var operatorNoticeDoors = []string{"POST /api/cli/operator/actions/{id}/notice"}

// Demo operators are recorded even without demo configuration. Host-claim
// consoles cannot run demos and must not register these doors.
var demoOperatorDoors = []string{
	"GET /api/cli/system/demos",
	"PUT /api/cli/system/demos/serving",
	"POST /api/cli/system/demos/takedown",
	"GET /api/cli/system/demos/takedown",
	"GET /api/cli/system/demos/reports",
	"POST /api/cli/system/demos/reports/{id}/resolve",
	"PUT /api/cli/system/demos/sandbox-intent",
}

// interactiveApprovalDoors are closed doors (in closedDoors) that a
// host-claim console does not register: it refuses the interactive policy,
// so it never makes a settings approval to poll.
var interactiveApprovalDoors = []string{
	"GET /api/cli/apps/{account}/{app}/interactive/approvals/{id}",
	"DELETE /api/cli/apps/{account}/{app}/interactive/approvals/{id}",
}

// domainBuyDoors are closed doors (in closedDoors) that a host-claim console
// does not register: buying domains is off there.
var domainBuyDoors = []string{
	"GET /api/cli/accounts/{account}/domains/contacts",
	"POST /api/cli/accounts/{account}/domains/contacts",
	"PUT /api/cli/accounts/{account}/domains/contacts/{id}",
	"DELETE /api/cli/accounts/{account}/domains/contacts/{id}",
	"GET /api/cli/accounts/{account}/domains/purchases/{id}",
	"POST /api/cli/accounts/{account}/domains/check",
	"POST /api/cli/accounts/{account}/domains/purchases",
	"POST /api/cli/accounts/{account}/domains/transfers/check",
	"POST /api/cli/accounts/{account}/domains/transfers",
	"POST /api/cli/apps/{account}/{app}/domains/point",
	"POST /api/cli/system/domains/purchases/{id}/resolve",
}

// domainCertDoors are closed doors (in closedDoors) that a host-claim
// console does not register: it cannot detach an alias, and an import is
// bound to a claim acquisition it does not manage.
var domainCertDoors = []string{
	"PUT /api/cli/apps/{account}/{app}/domains/{host}/cert",
	"DELETE /api/cli/apps/{account}/{app}/domains/{host}/cert",
}

// inferenceClosedDoors are closed doors (in closedDoors) that a host-claim
// console does not register: inference is off there (R16, preflight F7).
// Task 7 added recover; Task 8 its four person-only customer doors (app
// status is not closed, and its gate is read from its declaration).
var inferenceClosedDoors = []string{
	"POST /api/cli/system/inference/credits",
	"GET /api/cli/system/inference/credits/{id}",
	"PUT /api/cli/system/inference/aliases/{name}",
	"PUT /api/cli/system/inference/prices/{alias}",
	"POST /api/cli/system/inference/authority/recover",
	"POST /api/cli/apps/{account}/{app}/inference/enable",
	"POST /api/cli/apps/{account}/{app}/inference/disable",
	"GET /api/cli/accounts/{account}/inference",
	"GET /api/cli/accounts/{account}/inference/models",
}

// TestEveryCLIDoorNamesItsRoles is the default-deny guarantee for the
// /api/cli/ half. A door declared plain would not appear in cliRoles at
// all (and the scan refuses it); a door declared with an accidental empty Set
// is unreachable by every service principal. Both are failures worth catching
// at build time rather than in production.
func TestEveryCLIDoorNamesItsRoles(t *testing.T) {
	// Doors registered only behind a switch. Each is declared with its
	// switch's gate (the default-deny scan sees it) and may be absent from
	// cliRoles only while that gate is off. The host claim's are closed doors (the zero Set);
	// CARLOS_MOVES_PHASE1's resolve keeps the Instance role so a service
	// token meets the family's 404 rather than the role gate's 403.
	hostClaimDoors := []string{
		"POST /api/cli/ops/hosts/{host}/resolve/inspect",
		"POST /api/cli/ops/hosts/{host}/resolve",
	}
	// Box and group roles (region HA spec 2 §7): closed doors (operator
	// only), registered only with host claims and CARLOS_REGION_HA both on.
	regionHADoors := []string{
		"POST /api/cli/system/boxes/{box}/role",
		"POST /api/cli/system/groups/{region}/role",
	}
	movesDoors := []string{
		"POST /api/cli/apps/{account}/{app}/instances/{host}/move/resolve",
	}
	src := scanCLISource(t)
	// gateNamed maps each gate's identifier to the gate, so a declaration's
	// Gate as the source spells it can be evaluated against a Config.
	gateNamed := map[string]*routeGate{
		"gateDemo":          gateDemo,
		"gateHostClaim":     gateHostClaim,
		"gateNoHostClaim":   gateNoHostClaim,
		"gateRegionHA":      gateRegionHA,
		"gateMoves":         gateMoves,
		"gateInstanceUsage": gateInstanceUsage,
	}
	named := map[*routeGate]bool{}
	for _, g := range gateNamed {
		named[g] = true
	}
	for _, g := range routeGates {
		if !named[g] {
			t.Fatalf("gate %q is in routeGates but not named here", g.name)
		}
	}
	if len(gateNamed) != len(routeGates) {
		t.Fatalf("this test names %d gates, routeGates holds %d", len(gateNamed), len(routeGates))
	}
	cliGate := map[string]string{}
	for _, d := range src.decls {
		// The link doors name no roles: linkRoute admits a link
		// credential alone (TestLinkDoorsRefuseEveryOtherBearer).
		if d.Kind == "kindPlain" || d.Kind == "kindLink" {
			continue
		}
		if d.Gate != "" && gateNamed[d.Gate] == nil {
			t.Errorf("%s: declared with gate %s, which is not a named gate", d.Pattern, d.Gate)
		}
		cliGate[d.Pattern] = d.Gate
	}
	// The switch-only doors carry the gates of their switches.
	for _, c := range []struct {
		doors []string
		gate  string
	}{
		{hostClaimDoors, "gateHostClaim"},
		{regionHADoors, "gateRegionHA"},
		{movesDoors, "gateMoves"},
		{usageDoors, "gateInstanceUsage"},
		{demoOperatorDoors, "gateNoHostClaim"},
		{operatorNoticeDoors, "gateNoHostClaim"},
		{domainBuyDoors, "gateNoHostClaim"},
		{domainCertDoors, "gateNoHostClaim"},
		{inferenceClosedDoors, "gateNoHostClaim"},
	} {
		for _, pattern := range c.doors {
			g, ok := cliGate[pattern]
			if !ok {
				t.Errorf("%s: no cli declaration in routeDecls", pattern)
			} else if g != c.gate {
				t.Errorf("%s: declared with gate %q, want %s", pattern, g, c.gate)
			}
		}
	}
	for _, tc := range []struct {
		name      string
		hostClaim bool
		moves     bool
		regionHA  bool
		usage     bool
	}{
		{"flag-off", false, false, false, false},
		{"flag-on", true, false, false, false},
		{"moves-on", false, true, false, false},
		{"flag-on-moves-on", true, true, false, false},
		{"region-ha-on", false, false, true, false},
		{"flag-on-region-ha-on", true, false, true, false},
		{"usage-on", false, false, false, true},
		{"flag-on-usage-on", true, false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := openTestStore(t)
			if tc.hostClaim {
				var err error
				st, err = OpenGated(filepath.Join(t.TempDir(), "gated.db"))
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { st.Close() })
			}
			s, err := NewServer(Config{Origin: "https://console.example", Keymail: "https://keymail.example", HostClaim: tc.hostClaim, MovesEnabled: tc.moves, RegionHA: tc.regionHA, InstanceUsage: tc.usage}, st)
			if err != nil {
				t.Fatal(err)
			}
			var empty []string
			for pattern, set := range s.cliRoles {
				if set.Empty() {
					empty = append(empty, pattern)
				}
			}
			wantClosed := append([]string(nil), closedDoors...)
			if !tc.hostClaim {
				wantClosed = append(append(wantClosed, demoOperatorDoors...), operatorNoticeDoors...)
			}
			roles := tc.hostClaim && tc.regionHA
			if tc.hostClaim {
				wantClosed = append(wantClosed, hostClaimDoors...)
				wantClosed = slices.DeleteFunc(wantClosed, func(d string) bool {
					return slices.Contains(domainBuyDoors, d) || slices.Contains(domainCertDoors, d) || slices.Contains(interactiveApprovalDoors, d) || slices.Contains(inferenceClosedDoors, d)
				})
			}
			if roles {
				wantClosed = append(wantClosed, regionHADoors...)
			}
			sort.Strings(empty)
			sort.Strings(wantClosed)
			if !reflect.DeepEqual(empty, wantClosed) {
				t.Errorf("doors registered with an empty role set: got %q, want %q", empty, wantClosed)
			}

			// The doors the server recorded are exactly the cli
			// declarations whose gate holds for this configuration: a door
			// may be absent only while its gate is off.
			wantRegistered := make(map[string]bool)
			for pattern, g := range cliGate {
				if g == "" || gateNamed[g] != nil && gateNamed[g].holds(s.cfg) {
					wantRegistered[pattern] = true
				}
			}
			for pattern := range wantRegistered {
				if _, ok := s.cliRoles[pattern]; !ok {
					t.Errorf("%s: declared, its gate holds, and the server did not record it", pattern)
				}
			}
			for pattern := range s.cliRoles {
				if !wantRegistered[pattern] {
					t.Errorf("%s: the server recorded it, but no cli declaration whose gate holds here names it", pattern)
				}
			}

			// The switches by hand, independent of the gates' own
			// predicates: present exactly while the switch is on.
			for _, pattern := range hostClaimDoors {
				set, present := s.cliRoles[pattern]
				if present != tc.hostClaim || (present && !set.Empty()) {
					t.Errorf("%s: present=%v empty=%v, want present=%v and no service roles", pattern, present, set.Empty(), tc.hostClaim)
				}
			}
			for _, pattern := range regionHADoors {
				set, present := s.cliRoles[pattern]
				if present != roles || (present && !set.Empty()) {
					t.Errorf("%s: present=%v empty=%v, want present=%v and no service roles", pattern, present, set.Empty(), roles)
				}
			}
			for _, pattern := range movesDoors {
				set, present := s.cliRoles[pattern]
				if present != tc.moves || (present && set.Empty()) {
					t.Errorf("%s: present=%v empty=%v, want present=%v and a role set", pattern, present, set.Empty(), tc.moves)
				}
			}
			for _, pattern := range usageDoors {
				set, present := s.cliRoles[pattern]
				if present != tc.usage || (present && !set.Permits(svcrole.Usage)) {
					t.Errorf("%s: present=%v, want present=%v and the usage role", pattern, present, tc.usage)
				}
			}
			for _, pattern := range demoOperatorDoors {
				set, present := s.cliRoles[pattern]
				if present == tc.hostClaim || (present && !set.Empty()) {
					t.Errorf("%s: present=%v empty=%v, want present=%v and no service roles", pattern, present, set.Empty(), !tc.hostClaim)
				}
			}
		})
	}
}

// TestNoRoleReachesAMintFleetOrPolicyDoor is the escalation cut: a credential
// must never be able to mint or rotate a credential — including itself —
// must never enrol a box, must never rewrite the policy that bounds what its
// own app may be brought up as, and must never move the platform binary the
// whole deployment runs (systemDoors).
func TestNoRoleReachesAMintFleetOrPolicyDoor(t *testing.T) {
	// The usage switch on, so the usage door is registered too.
	s := usageFixture(t, true).srv
	var families []string
	families = append(families, mintDoors...)
	families = append(families, fleetDoors...)
	families = append(families, policyDoors...)
	families = append(families, systemDoors...)
	for pattern, set := range s.cliRoles {
		for _, closed := range families {
			if !strings.Contains(pattern, closed) {
				continue
			}
			for _, r := range svcrole.All() {
				if set.Permits(r) {
					t.Errorf("%s is reachable by role %q; mint, fleet and policy doors must be closed to every role", pattern, r)
				}
			}
		}
	}
}

// exemptFromLegacyPin names doors that permit `instance` DELIBERATELY as new
// access rather than as legacy reach, and so must not be pinned by
// TestInstanceRoleMatchesTodaysAppTokenReach.
//
// GET /api/cli/apps is the only one. It is scope-scoped rather than
// role-gated (spec §3a-i): its answer is the caller's OWN binding, nothing
// else, so every role may ask it. Listing it in `want` below would make that
// map lie about what LEGACY reach is — an app token could not reach this
// door before service principals existed, so it is new access granted
// deliberately, not compatibility being preserved.
//
// GET .../domains/{host} is the second, and for the same reason. It is the
// per-host read (#299 §2e) and it did not exist before service principals,
// so no app token has ever reached it and listing it in `want` would make
// that map lie about what LEGACY reach is. The instance role reaches it
// DELIBERATELY: an app's router refreshes one hostname's managed state with
// its CARLOS_INSTANCE_TOKEN, which is the entire reason the door was added.
// It discloses strictly less than the list door beside it — one hostname the
// caller already owns — so it cannot need a role that list does not have.
//
// GET .../features is the third (#347), on the same footing: it did not
// exist before service principals, and the instance role reaches it
// DELIBERATELY because the app IS the consumer — its router reads its own
// switches with its CARLOS_INSTANCE_TOKEN. The same map already rides on
// the domains list answer that role has always reached, so this discloses
// nothing the list does not. The WRITE beside it is admin-only, and
// TestAPIFeaturesRoles pins that an instance credential never reaches it.
// The three move doors (#331) are the fourth, fifth and sixth, together:
// they did not exist before service principals, so listing them in `want`
// would make the legacy map lie. The instance role reaches them
// DELIBERATELY — the tenant's ROUTER drives a move with the app-held
// CARLOS_INSTANCE_TOKEN (the residence design's stated caller), and a
// credential that may already CREATE and DELETE instances (both in `want`)
// is not gaining authority by relocating one. TestAPIInstanceMoveVerbs
// pins what the doors themselves refuse.
//
// PUT .../domains/{host}/paths is the seventh, and on the same footing: path
// routing did not exist before service principals, so listing it in `want`
// would make the legacy map lie. The instance role reaches it DELIBERATELY,
// to match the READ of the same state (GET .../domains/{host}, exempted
// above) — an app's router that may read its own published prefix map with
// its CARLOS_INSTANCE_TOKEN is the writer this door was built for, and a
// credential that may already attach and detach that hostname is not gaining
// authority by saying how its traffic splits. The door is owner-gated on
// account and app and refuses a control-plane app outright, so an instance
// token can only ever publish its OWN app's map.
// TestAPIDomainPathsReachesPublishAndInstance pins the contract itself.
//
// The five sidecar doors stand on exactly that
// footing: sidecar members did not exist before service principals, so
// listing them in `want` would make the legacy map lie. The instance role
// reaches them DELIBERATELY, and this is the requirement the design was
// written for — Eleven's app process creates a bot per enrolled member
// holding no AWS credentials and no box access, with the
// CARLOS_INSTANCE_TOKEN it already has. A credential that may already
// CREATE and DELETE instances (both in `want`) is not gaining authority by
// creating a member that nothing can dial; if anything it is narrower, since
// a sidecar has no route, no hostname and no inbound path at all. The
// MANIFEST door is the one held back (svcrole.Set{}, see closedDoors): it
// carries the argv the platform execs, which is not a thing an app's own
// credential may rewrite.
//
// GET .../errors is the eighth (spec 2026-09-07 §3.6). It did not exist
// before service principals, so listing it in `want` would make the legacy
// map lie. The instance role reaches it DELIBERATELY, to match the logs door
// pinned in `want` below: the errors window is the same records read from the
// other end, and a credential that may read EVERY line of its own app's logs
// gains nothing by reading the error-level ones grouped. The telemetry PUT
// registered beside it is Operate-only and no instance credential reaches it
// — TestAPITelemetryPutSetsLogLevel pins that refusal.
// GET .../analytics is the ninth (spec 2026-09-07 §3.6), and it stands on
// the errors door's footing exactly. It did not exist before service
// principals, so listing it in `want` would make the legacy map lie. The
// instance role reaches it DELIBERATELY, for the reason the logs door in
// `want` is reached: the counts are the app's own traffic, aggregated and
// stripped of addresses, and a credential that may read every line of its
// own app's logs is not learning anything new from a tally of its own page
// views. The telemetry PUT that decides whether those counts are collected
// at all is Operate-only and no instance credential reaches it —
// TestAPITelemetryPutSetsAnalytics pins that half.
//
// GET .../availability is the tenth (spec 2026-09-07 §11), and it stands on
// the errors door's footing exactly: it is the other half of the same
// records, split off 2026-09-24. Before the split an instance credential
// read these very rows through GET .../errors, so granting it here widens
// nothing — refusing it would be the change.
//
// POST .../instances/{host}/gate-pass stands on the same footing
// (discussion #164). It
// did not exist before service principals, so listing it in `want` would
// make the legacy map lie. The instance role reaches it DELIBERATELY: the
// pass is fifteen minutes' read past one host's password gate, and an
// instance credential can already clear that gate outright through the
// PATCH door pinned in `want`. TestAPIInstanceGatePassRoles pins who gets in.
var exemptFromLegacyPin = map[string]bool{
	"GET /api/cli/apps":                                      true,
	"GET /api/cli/apps/{account}/{app}/errors":               true,
	"GET /api/cli/apps/{account}/{app}/availability":         true,
	"GET /api/cli/apps/{account}/{app}/analytics":            true,
	"GET /api/cli/apps/{account}/{app}/domains/{host}":       true,
	"PUT /api/cli/apps/{account}/{app}/domains/{host}/paths": true,
	"GET /api/cli/apps/{account}/{app}/features":             true,
	"GET /api/cli/apps/{account}/{app}/regions":              true,
	// The region guess (nearest-region spec §9.4) stands on GET .../regions'
	// footing: the same deployment topology, filtered by the app's own
	// policy, for a hint the caller supplies. It did not exist before
	// service principals, and titogo's per-instance picker is its consumer.
	"POST /api/cli/apps/{account}/{app}/regions/guess":             true,
	"GET /api/cli/apps/{account}/{app}/instances/{host}/move":      true,
	"POST /api/cli/apps/{account}/{app}/instances/{host}/move":     true,
	"POST /api/cli/apps/{account}/{app}/instances/{host}/move/cut": true,
	"DELETE /api/cli/apps/{account}/{app}/instances/{host}/move":   true,
	// The gate pass, on the footing set out above the map.
	"POST /api/cli/apps/{account}/{app}/instances/{host}/gate-pass": true,
	// The rate-limit read (#358) stands on the instance GET's footing: the
	// record it reads is one the instance role already reads and PATCHes,
	// and the counts are that host's own refusals. It did not exist before
	// service principals.
	"GET /api/cli/apps/{account}/{app}/instances/{host}/rate-limit": true,
	// The offline operator move's doors: each is operator-only behind
	// moveOperatorGate (a service token meets the family's 404), and
	// refuses with MV-O20 on a console with host claims or Phase 1 on.
	"GET /api/cli/apps/{account}/{app}/instances/{host}/move/offline":         true,
	"POST /api/cli/apps/{account}/{app}/instances/{host}/move/offline":        true,
	"POST /api/cli/apps/{account}/{app}/instances/{host}/move/offline/stage":  true,
	"POST /api/cli/apps/{account}/{app}/instances/{host}/move/offline/seal":   true,
	"POST /api/cli/apps/{account}/{app}/instances/{host}/move/offline/flip":   true,
	"POST /api/cli/apps/{account}/{app}/instances/{host}/move/offline/open":   true,
	"POST /api/cli/apps/{account}/{app}/instances/{host}/move/offline/finish": true,
	"POST /api/cli/apps/{account}/{app}/instances/{host}/move/offline/abort":  true,
	"POST /api/cli/apps/{account}/{app}/instances/{host}/move/offline/nudge":  true,
	"GET /api/cli/apps/{account}/{app}/sidecars":                              true,
	"POST /api/cli/apps/{account}/{app}/sidecars":                             true,
	"GET /api/cli/apps/{account}/{app}/sidecars/{name}":                       true,
	"DELETE /api/cli/apps/{account}/{app}/sidecars/{name}":                    true,
	"POST /api/cli/apps/{account}/{app}/sidecars/{name}/wake":                 true,
	// The platform's GeoIP lookup (geoip spec §11.1) is new access on the
	// analytics read's footing: it did not exist before service principals,
	// and the app itself is the consumer (a batch job or a webhook handler
	// placing an address with its CARLOS_INSTANCE_TOKEN). It discloses
	// nothing about the account; only what the deployment's database says
	// about an address the caller chose.
	"GET /api/cli/apps/{account}/{app}/geo": true,
	// The edge reference code read (apiedgeref.go) is new access on the logs
	// read's footing: an authenticated, app-scoped read of the same app's
	// edge records, behind the same instance gate and roles. An unsealed
	// code, or a sealed one the console has no mesh key to check, decodes
	// and is answered with verified:false; a forged or malformed code gets
	// the gate's own 404. It did not exist before service principals.
	"GET /api/cli/apps/{account}/{app}/edge-refs/{code}": true,
	// The import door (seeded-instances spec §6.1) is new access on the
	// create door's footing: every import call takes the instance role, as
	// the create that begins the import does. It did not exist before
	// service principals.
	"PUT /api/cli/apps/{account}/{app}/instances/{host}/import":          true,
	"POST /api/cli/apps/{account}/{app}/instances/{host}/import/stopped": true,
	"POST /api/cli/apps/{account}/{app}/instances/{host}/import/commit":  true,
	"POST /api/cli/apps/{account}/{app}/instances/{host}/import/abort":   true,
	// The asset status read (edge asset cache design §6) is new access for
	// every app role: it did not exist before service principals, and it
	// discloses only the app's own instance records and what their homes
	// published, which the instance list and GET .../instances/{host} the
	// role already reaches carry most of.
	"GET /api/cli/apps/{account}/{app}/assets": true,
	// The placements read (#447) stands on GET .../domains/{host}'s
	// footing: the same claim, plus which boxes serve its route and their
	// public addresses, which DNS for the route already shows. It did not
	// exist before service principals.
	"GET /api/cli/apps/{account}/{app}/domains/{host}/placements": true,
	// The usage read (instance usage design §9) stands on the analytics
	// read's footing: the app's own traffic, counted per instance, admitted
	// to the analytics read's holders plus Usage. It did not exist before
	// service principals. TestInstanceRoleMatchesTodaysAppTokenReach checks
	// Instance reaches it with the switch on.
	"GET /api/cli/apps/{account}/{app}/usage": true,
}

// TestInstanceRoleMatchesTodaysAppTokenReach is the compatibility pin of spec
// §5. kind='app' tokens today reach the instance verbs AND domains AND logs —
// titogo's router re-attaches every hostname on every reload pass with its
// CARLOS_INSTANCE_TOKEN. A tidy `instance` role meaning "the instance verbs"
// would 403 that router on the next console deploy.
//
// PUT .../instances-manifest IS ABSENT ON PURPOSE, and its absence is a
// correction rather than an oversight. The first draft of this list was built
// from the route registrations filed under "instances" instead of from each
// handler's actual gate, and it wrongly included the enable door.
// handleAPIInstanceEnable has always gated on apiAccountApp, which refused a
// non-person at cliUser with a 401 — no app token has ever reached it. So it
// is not legacy reach, it is a door that is closed (svcrole.Set{}, see
// closedDoors) and always was. Do not add it back without first making an app
// token reach it on a pre-service-principals build.
//
// If this test fails because a door moved, that is the point: decide
// deliberately, then update BOTH this list and the role table.
func TestInstanceRoleMatchesTodaysAppTokenReach(t *testing.T) {
	want := map[string]bool{
		"GET /api/cli/apps/{account}/{app}/instances":           true,
		"POST /api/cli/apps/{account}/{app}/instances":          true,
		"GET /api/cli/apps/{account}/{app}/instances/{host}":    true,
		"PATCH /api/cli/apps/{account}/{app}/instances/{host}":  true,
		"DELETE /api/cli/apps/{account}/{app}/instances/{host}": true,
		"GET /api/cli/apps/{account}/{app}/domains":             true,
		"POST /api/cli/apps/{account}/{app}/domains":            true,
		"DELETE /api/cli/apps/{account}/{app}/domains/{host}":   true,
		"GET /api/cli/apps/{account}/{app}/logs":                true,
	}
	// The usage switch on, so the usage door is registered: new access for
	// Instance, exempted above and checked here.
	s := usageFixture(t, true).srv
	if set, ok := s.cliRoles["GET /api/cli/apps/{account}/{app}/usage"]; !ok || !set.Permits(svcrole.Instance) {
		t.Errorf("GET /api/cli/apps/{account}/{app}/usage: registered=%v, want it registered and reached by role instance", ok)
	}
	got := map[string]bool{}
	for pattern, set := range s.cliRoles {
		if set.Permits(svcrole.Instance) && !exemptFromLegacyPin[pattern] {
			got[pattern] = true
		}
	}
	for p := range want {
		if !got[p] {
			t.Errorf("%s: role instance does not reach it, but an app token does today", p)
		}
	}
	for p := range got {
		if !want[p] {
			t.Errorf("%s: role instance reaches it, but an app token does not today — widening the legacy role", p)
		}
	}
}

// ---- reading the package's own source ---------------------------------------
//
// http.ServeMux cannot be enumerated: there is no way to ask a live server
// which patterns it holds, so a test that wants to prove EVERY door is gated
// has to read the source that declares them. That is an unusual shape for a
// test and it earns its place: it is the only thing that catches a door
// added tomorrow as a plain declaration, or registered outside the list
// altogether, which are the exact ways default-deny would be lost.
//
// Every route is one element of routeDecls (routedecls.go), registered by
// registerDecls through its kind's helper. So the scan reads that composite
// literal: each element's Pattern, Kind, Gate, Allow and handler. And it is
// still one go/ast pass over every non-test file in the package, because
// the list is only the whole story if nothing registers around it: any call
// of registerRoute, cliRoute, cliRouteJournaled or cliScopedRoute outside
// registerDecls and the helpers forwarding to registerRoute, any mux
// registration outside registerRoute, and any routeDecl literal outside
// routeDecls is reported with its position (registrarViolations). AST rather
// than strings, because a declaration split across lines escapes a
// substring match, and because a line scanner keying on "s.mux.HandleFunc("
// fails the build for any COMMENT that happens to quote it.

// muxDoor is one plain declaration: its pattern and the handler expression
// the scan can read, a method expression's selector or the function literal
// a Build returns. handler is nil when the declaration's handler is in
// neither shape, which TestAuthCLIFamilyResolvesOnlyPersons refuses.
type muxDoor struct {
	pattern string
	handler ast.Expr
}

// scannedDecl is one element of routeDecls as the source spells it.
type scannedDecl struct {
	Pattern string
	Kind    string // the kind constant's name; kindPlain when unnamed
	Gate    string // the gate variable's name; "" when unnamed
	Handler string // the method a Handler: (*Server).X names, else ""
}

// cliSource is what that single pass yields.
type cliSource struct {
	fset  *token.FileSet
	funcs map[string]*ast.FuncDecl // by bare name
	gated []string                 // patterns of cli-kind declarations
	plain []muxDoor                // plain declarations
	link  []muxDoor                // kindLink declarations
	decls []scannedDecl            // every declaration, in order
}

// routeKindNames are the kinds a declaration may name.
var routeKindNames = map[string]bool{"kindPlain": true, "kindCLI": true, "kindCLIJournaled": true, "kindCLIScoped": true, "kindLink": true}

// scanCLISource parses the package and classifies every route declaration
// in it. Anything it cannot classify is an error rather than a silent skip:
// a declaration this test cannot read is a declaration it cannot vouch for.
// A scan that finds no declarations at all fails before anything else.
func scanCLISource(t *testing.T) *cliSource {
	t.Helper()
	fset, files := parseConsoleSource(t)
	src := &cliSource{fset: fset, funcs: map[string]*ast.FuncDecl{}}
	for _, f := range files {
		for _, d := range f.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok && fd.Name != nil && fd.Body != nil {
				src.funcs[fd.Name.Name] = fd
			}
		}
	}
	violations, _ := registrarViolations(fset, files)
	for _, v := range violations {
		t.Error(v)
	}
	lit := findRouteDecls(t, fset, files)
	for _, el := range lit.Elts {
		src.readDecl(t, el)
	}
	if len(src.decls) == 0 {
		t.Fatal("routeDecls holds no declarations; the scan has nothing to vouch for")
	}
	return src
}

// parseConsoleSource parses every non-test file of the package.
func parseConsoleSource(t *testing.T) (*token.FileSet, []*ast.File) {
	t.Helper()
	fset := token.NewFileSet()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("parse package: %v", err)
	}
	var files []*ast.File // in name order: ReadDir sorts
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatalf("parse package: %v", err)
		}
		if f.Name.Name == "console" {
			files = append(files, f)
		}
	}
	if len(files) == 0 {
		t.Fatal("package console not found by the parser")
	}
	return fset, files
}

// findRouteDecls returns the routeDecls composite literal. It fails if
// there is none, if there are two, if anything assigns to routeDecls or
// takes its address, or if a routeDecl literal appears anywhere else: a
// declaration outside the list is a route the scan would not see.
func findRouteDecls(t *testing.T, fset *token.FileSet, files []*ast.File) *ast.CompositeLit {
	t.Helper()
	var lit *ast.CompositeLit
	for _, f := range files {
		for _, d := range f.Decls {
			gd, ok := d.(*ast.GenDecl)
			if !ok || gd.Tok != token.VAR {
				continue
			}
			for _, spec := range gd.Specs {
				vs := spec.(*ast.ValueSpec)
				for i, name := range vs.Names {
					if name.Name != "routeDecls" {
						continue
					}
					if lit != nil {
						t.Fatalf("routeDecls declared twice, again at %s", fset.Position(name.Pos()))
					}
					if i >= len(vs.Values) {
						t.Fatalf("routeDecls at %s has no literal value", fset.Position(name.Pos()))
					}
					cl, ok := vs.Values[i].(*ast.CompositeLit)
					if !ok {
						t.Fatalf("routeDecls at %s is not a composite literal, so this test cannot read it", fset.Position(name.Pos()))
					}
					lit = cl
				}
			}
		}
	}
	if lit == nil {
		t.Fatal("no routeDecls composite literal in the package; every route is declared there")
	}
	elements := map[ast.Node]bool{lit: true}
	for _, el := range lit.Elts {
		elements[el] = true
	}
	for _, f := range files {
		ast.Inspect(f, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.CompositeLit:
				if !elements[n] && n.Type != nil && mentionsIdent(n.Type, "routeDecl") {
					t.Errorf("a routeDecl literal outside routeDecls at %s; every route is declared in routeDecls", fset.Position(n.Pos()))
				}
			case *ast.AssignStmt:
				for _, lhs := range n.Lhs {
					if mentionsIdent(lhs, "routeDecls") {
						t.Errorf("routeDecls is assigned at %s; it is written once, by its declaration", fset.Position(n.Pos()))
					}
				}
			case *ast.UnaryExpr:
				if n.Op == token.AND && mentionsIdent(n.X, "routeDecls") {
					t.Errorf("routeDecls has its address taken at %s", fset.Position(n.Pos()))
				}
			}
			return true
		})
	}
	return lit
}

// mentionsIdent reports whether name appears as an identifier in e.
func mentionsIdent(e ast.Node, name string) bool {
	found := false
	ast.Inspect(e, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok && id.Name == name {
			found = true
		}
		return !found
	})
	return found
}

// readDecl classifies one element of routeDecls.
func (src *cliSource) readDecl(t *testing.T, el ast.Expr) {
	t.Helper()
	at := src.fset.Position(el.Pos())
	cl, ok := el.(*ast.CompositeLit)
	if !ok {
		t.Errorf("routeDecls element at %s is not a literal, so this test cannot classify it", at)
		return
	}
	fields := map[string]ast.Expr{}
	for _, e := range cl.Elts {
		kv, ok := e.(*ast.KeyValueExpr)
		if !ok {
			t.Errorf("routeDecls element at %s has an unkeyed field, so this test cannot classify it", at)
			return
		}
		id, ok := kv.Key.(*ast.Ident)
		if !ok {
			t.Errorf("routeDecls element at %s has a field key this test cannot read", at)
			return
		}
		fields[id.Name] = kv.Value
	}
	pattern, ok := stringLit(fields["Pattern"])
	if !ok {
		t.Errorf("routeDecls element at %s: pattern is not a string literal, so this test cannot classify it", at)
		return
	}
	d := scannedDecl{Pattern: pattern, Kind: "kindPlain"}
	if k, ok := fields["Kind"]; ok {
		id, isIdent := k.(*ast.Ident)
		if !isIdent || !routeKindNames[id.Name] {
			t.Errorf("%s at %s: Kind is not one of the route kinds, so this test cannot classify it", pattern, at)
			return
		}
		d.Kind = id.Name
	}
	if g, ok := fields["Gate"]; ok {
		id, isIdent := g.(*ast.Ident)
		if !isIdent {
			t.Errorf("%s at %s: Gate is not a named gate, so this test cannot classify it", pattern, at)
			return
		}
		d.Gate = id.Name
	}
	var handler ast.Expr
	h, hasHandler := fields["Handler"]
	b, hasBuild := fields["Build"]
	if hasHandler == hasBuild {
		t.Errorf("%s at %s: sets %s of Handler and Build; a declaration sets exactly one", pattern, at, map[bool]string{true: "both", false: "neither"}[hasHandler])
	}
	if hasHandler {
		if sel, ok := h.(*ast.SelectorExpr); ok && isServerMethodExpr(sel.X) {
			handler = sel
			d.Handler = sel.Sel.Name
		}
	}
	if hasBuild && !hasHandler {
		handler = buildLiteral(b)
	}
	cli := d.Kind != "kindPlain" && d.Kind != "kindLink"
	_, hasAllow := fields["Allow"]
	_, hasTarget := fields["Target"]
	_, hasRefused := fields["Refused"]
	if d.Kind == "kindLink" {
		// A linked deployment's door: under /api/link, behind linkRoute
		// alone, which admits no role (a link principal holds none).
		if !strings.HasPrefix(strings.TrimPrefix(pattern[strings.Index(pattern, " ")+1:], " "), "/api/link") {
			t.Errorf("%s: declared kindLink but is not under /api/link", pattern)
		}
		if hasAllow || hasTarget || hasRefused {
			t.Errorf("%s at %s: a kindLink declaration with Allow, Target or Refused, which only cli kinds read", pattern, at)
		}
		src.link = append(src.link, muxDoor{pattern: pattern, handler: handler})
	} else if cli {
		src.gated = append(src.gated, pattern)
		if !strings.Contains(pattern, "/api/cli/") {
			t.Errorf("%s: declared %s but is not under /api/cli/", pattern, d.Kind)
		}
		if !hasAllow {
			t.Errorf("%s at %s: a %s door names no roles; write Allow (svcrole.Set{} for a closed door)", pattern, at, d.Kind)
		}
		if hasTarget != (d.Kind == "kindCLIScoped") {
			t.Errorf("%s at %s: Target belongs to kindCLIScoped doors only, and every one of them names it", pattern, at)
		}
		if hasRefused != (d.Kind == "kindCLIJournaled") {
			t.Errorf("%s at %s: Refused belongs to kindCLIJournaled doors only, and every one of them names it", pattern, at)
		}
	} else {
		// The bypass guard: an /api/cli/ door declared plain names no roles
		// and is therefore gated by nothing at all.
		if strings.Contains(pattern, "/api/cli/") {
			t.Errorf("%s at %s: declared kindPlain, bypassing the role gate", pattern, at)
		}
		if strings.Contains(pattern, "/api/link") {
			t.Errorf("%s at %s: declared kindPlain, bypassing linkRoute", pattern, at)
		}
		if hasAllow || hasTarget || hasRefused {
			t.Errorf("%s at %s: a plain declaration with Allow, Target or Refused, which only cli kinds read", pattern, at)
		}
		src.plain = append(src.plain, muxDoor{pattern: pattern, handler: handler})
	}
	src.decls = append(src.decls, d)
}

// isServerMethodExpr reports whether x is (*Server), the receiver of a
// method expression.
func isServerMethodExpr(x ast.Expr) bool {
	p, ok := x.(*ast.ParenExpr)
	if !ok {
		return false
	}
	star, ok := p.X.(*ast.StarExpr)
	if !ok {
		return false
	}
	id, ok := star.X.(*ast.Ident)
	return ok && id.Name == "Server"
}

// buildLiteral returns the function literal a Build returns, when the
// Build is exactly `func(s *Server) http.HandlerFunc { return func(...) {...} }`,
// and nil otherwise.
func buildLiteral(b ast.Expr) ast.Expr {
	fl, ok := b.(*ast.FuncLit)
	if !ok || len(fl.Body.List) != 1 {
		return nil
	}
	ret, ok := fl.Body.List[0].(*ast.ReturnStmt)
	if !ok || len(ret.Results) != 1 {
		return nil
	}
	inner, ok := ret.Results[0].(*ast.FuncLit)
	if !ok {
		return nil
	}
	return inner
}

// registrationHelpers are the functions that put a route on the mux.
var registrationHelpers = map[string]bool{"registerRoute": true, "cliRoute": true, "cliRouteJournaled": true, "cliScopedRoute": true}

// registrarSites is where each helper may be named: registerDecls calls
// every helper (THE loop), and the cli helpers forward to registerRoute.
// These are the only exemptions; they are the mechanism the scans assert
// ABOUT, and reading them as doors would be reading the lock as a way in.
var registrarSites = map[string]map[string]bool{
	"registerDecls":     {"registerRoute": true, "cliRoute": true, "cliRouteJournaled": true, "cliScopedRoute": true},
	"cliRoute":          {"registerRoute": true},
	"cliRouteJournaled": {"registerRoute": true},
	"cliScopedRoute":    {"registerRoute": true},
}

// registrarViolations is the registration-completeness guard: it reports,
// with its position, every way it knows of to put a route on what the
// console serves without passing registerRoute (and so routeDecls, the
// scanners and claimEntries).
//
// Scope. It catches a route added outside routeDecls by any ordinary
// means: a registration helper named outside registrarSites (a call, a
// method value or a method expression alike); a selector named Handle or
// HandleFunc anywhere outside registerRoute, whatever its receiver (s.mux,
// an alias, http's default mux, a method value); any reference to the mux
// outside the boundary below; a mux at construction that is not a fresh
// http.NewServeMux(); a middleware wrap that is not the imported perf
// package; a second assignment of the served handler; and an embedded
// routing field in Server. It does not defend against code inside the
// package written to evade it (shadowing tricks it does not model,
// reflection, unsafe); code review covers that.
//
// The boundary: the console's mux is reached only through registerRoute.
// A selector named mux is allowed inside registerRoute and as the argument
// of the one perf.Middleware(...)(s.mux) that NewServer assigns to
// s.handler; the field is set only by NewServer's literal, to exactly
// http.NewServeMux(); s.handler is assigned exactly once, there; and no
// identifier perf is declared in the package, so perf can only be the
// import. muxSites counts registerRoute's Handle/HandleFunc selectors, so
// a caller can tell an empty walk from a clean one.
func registrarViolations(fset *token.FileSet, files []*ast.File) (violations []string, muxSites int) {
	const muxBoundary = "the console's mux is reached only through registerRoute"
	report := func(format string, args ...any) { violations = append(violations, fmt.Sprintf(format, args...)) }
	handlerAssigns := 0
	for _, f := range files {
		var enclosing *ast.FuncDecl
		wrapped := map[*ast.SelectorExpr]bool{}
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Recv != nil || fd.Name.Name != "NewServer" || fd.Body == nil {
				continue
			}
			if !importsPerf(f) {
				report("%s: NewServer's file does not import internal/perf as perf, so the middleware wrap is not the reviewed one", fset.Position(f.Package))
			}
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				as, ok := n.(*ast.AssignStmt)
				if !ok || len(as.Lhs) != 1 || len(as.Rhs) != 1 || !isSelectorNamed(as.Lhs[0], "handler") {
					return true
				}
				if sel, ok := perfWrappedMux(as.Rhs[0]); ok {
					wrapped[sel] = true
				}
				return true
			})
		}
		var visit func(n ast.Node) bool
		visit = func(n ast.Node) bool {
			site, onServer := "", false
			inNewServer := enclosing != nil && enclosing.Recv == nil && enclosing.Name.Name == "NewServer"
			if enclosing != nil {
				site, onServer = enclosing.Name.Name, receiverIsServer(enclosing)
			}
			switch n := n.(type) {
			case *ast.KeyValueExpr:
				id, ok := n.Key.(*ast.Ident)
				if !ok {
					return true
				}
				switch {
				case id.Name == "mux" && !inNewServer:
					report("mux set outside NewServer at %s: %s", fset.Position(n.Pos()), muxBoundary)
				case id.Name == "mux" && !isFreshServeMux(n.Value):
					report("mux set at %s to something other than a fresh http.NewServeMux(): %s", fset.Position(n.Pos()), muxBoundary)
				case id.Name == "handler":
					report("handler set in a literal at %s; the served handler is assigned once, in NewServer", fset.Position(n.Pos()))
				}
				return true
			case *ast.AssignStmt:
				for _, lhs := range n.Lhs {
					if isSelectorNamed(lhs, "handler") {
						handlerAssigns++
						if !inNewServer {
							report("the served handler assigned at %s; it is assigned once, in NewServer", fset.Position(n.Pos()))
						}
					}
				}
				if n.Tok == token.DEFINE {
					for _, lhs := range n.Lhs {
						if id, ok := lhs.(*ast.Ident); ok && id.Name == "perf" {
							report("perf declared at %s; perf names only the imported package", fset.Position(id.Pos()))
						}
					}
				}
				return true
			case *ast.ValueSpec:
				for _, id := range n.Names {
					if id.Name == "perf" {
						report("perf declared at %s; perf names only the imported package", fset.Position(id.Pos()))
					}
				}
				return true
			case *ast.FuncType:
				for _, fl := range []*ast.FieldList{n.Params, n.Results} {
					if fl == nil {
						continue
					}
					for _, fld := range fl.List {
						for _, id := range fld.Names {
							if id.Name == "perf" {
								report("perf declared at %s; perf names only the imported package", fset.Position(id.Pos()))
							}
						}
					}
				}
				return true
			case *ast.TypeSpec:
				if n.Name.Name == "perf" {
					report("perf declared at %s; perf names only the imported package", fset.Position(n.Name.Pos()))
				}
				if st, ok := n.Type.(*ast.StructType); ok && n.Name.Name == "Server" {
					for _, fld := range st.Fields.List {
						if len(fld.Names) == 0 && isRoutingType(fld.Type) {
							report("Server embeds a routing field at %s: %s", fset.Position(fld.Pos()), muxBoundary)
						}
					}
				}
				return true
			case *ast.SelectorExpr:
				name := n.Sel.Name
				if name == "mux" && !(onServer && site == "registerRoute") && !wrapped[n] {
					report("mux referenced at %s: %s", fset.Position(n.Pos()), muxBoundary)
				}
				if registrationHelpers[name] && !(onServer && registrarSites[site][name]) {
					report("%s outside registerDecls and the helpers forwarding to registerRoute: %s", name, fset.Position(n.Pos()))
				}
				if name == "Handle" || name == "HandleFunc" {
					if onServer && site == "registerRoute" {
						muxSites++
					} else {
						report("mux registration outside registerRoute: %s", fset.Position(n.Pos()))
					}
				}
			}
			return true
		}
		for _, d := range f.Decls {
			enclosing = nil
			if fd, ok := d.(*ast.FuncDecl); ok {
				enclosing = fd
				if fd.Name.Name == "perf" {
					report("perf declared at %s; perf names only the imported package", fset.Position(fd.Name.Pos()))
				}
				ast.Inspect(fd.Type, visit)
				if fd.Body != nil {
					ast.Inspect(fd.Body, visit)
				}
				continue
			}
			ast.Inspect(d, visit)
		}
	}
	if handlerAssigns != 1 {
		report("the served handler is assigned %d times; it is assigned exactly once, in NewServer", handlerAssigns)
	}
	return violations, muxSites
}

// isSelectorNamed reports whether e is a selector x.name.
func isSelectorNamed(e ast.Expr, name string) bool {
	sel, ok := e.(*ast.SelectorExpr)
	return ok && sel.Sel.Name == name
}

// isFreshServeMux reports whether e is exactly http.NewServeMux().
func isFreshServeMux(e ast.Expr) bool {
	call, ok := e.(*ast.CallExpr)
	if !ok || len(call.Args) != 0 {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "NewServeMux" {
		return false
	}
	pkg, ok := sel.X.(*ast.Ident)
	return ok && pkg.Name == "http"
}

// isRoutingType reports whether t is http.ServeMux, *http.ServeMux or
// http.Handler.
func isRoutingType(t ast.Expr) bool {
	if star, ok := t.(*ast.StarExpr); ok {
		t = star.X
	}
	sel, ok := t.(*ast.SelectorExpr)
	return ok && (sel.Sel.Name == "ServeMux" || sel.Sel.Name == "Handler")
}

// importsPerf reports whether f imports internal/perf under the name perf.
func importsPerf(f *ast.File) bool {
	for _, imp := range f.Imports {
		path, err := strconv.Unquote(imp.Path.Value)
		if err != nil || path != "github.com/carlosframework/platform/internal/perf" {
			continue
		}
		return imp.Name == nil || imp.Name.Name == "perf"
	}
	return false
}

// perfWrappedMux matches perf.Middleware(...)(x.mux) and returns x.mux.
func perfWrappedMux(n ast.Node) (*ast.SelectorExpr, bool) {
	call, ok := n.(*ast.CallExpr)
	if !ok || len(call.Args) != 1 {
		return nil, false
	}
	inner, ok := call.Fun.(*ast.CallExpr)
	if !ok {
		return nil, false
	}
	fn, ok := inner.Fun.(*ast.SelectorExpr)
	if !ok || fn.Sel.Name != "Middleware" {
		return nil, false
	}
	if pkg, ok := fn.X.(*ast.Ident); !ok || pkg.Name != "perf" {
		return nil, false
	}
	sel, ok := call.Args[0].(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "mux" {
		return nil, false
	}
	return sel, true
}

// receiverIsServer reports whether fd is a method on *Server.
func receiverIsServer(fd *ast.FuncDecl) bool {
	if fd.Recv == nil || len(fd.Recv.List) != 1 {
		return false
	}
	star, ok := fd.Recv.List[0].Type.(*ast.StarExpr)
	if !ok {
		return false
	}
	id, ok := star.X.(*ast.Ident)
	return ok && id.Name == "Server"
}

// stringLit unwraps an argument that is a plain quoted string.
func stringLit(e ast.Expr) (string, bool) {
	lit, ok := e.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	s, err := strconv.Unquote(lit.Value)
	if err != nil {
		return "", false
	}
	return s, true
}

// TestAuthCLIFamilyResolvesOnlyPersons is the OTHER half of default-deny.
// The /auth/cli/ handlers — whoami, revoke, tokens/revoke, accounts (which
// creates an ACCOUNT) — sit outside cliRoute and need no role bindings,
// because every one of them that reads a bearer at all gates on cliUser,
// which answers only for a person's token. That is currently true by
// construction; this makes it true by test, so the day someone reaches for
// CLIPrincipal over there the build says so.
//
// It asserts over EVERY plain declaration in routeDecls, not just the CLI
// family, because the property is the same one everywhere: a
// handler the role gate does not stand in front of must not be resolving a
// service credential. A browser page passes it trivially, which is the
// correct answer for a browser page.
func TestAuthCLIFamilyResolvesOnlyPersons(t *testing.T) {
	src := scanCLISource(t)
	for _, d := range src.plain {
		switch h := d.handler.(type) {
		case *ast.SelectorExpr:
			assertResolvesOnlyPersons(t, src, d.pattern, src.funcs[h.Sel.Name])
		case *ast.FuncLit:
			assertBodyResolvesOnlyPersons(t, src, d.pattern, h.Body)
		default:
			t.Errorf("%s: handler is neither a (*Server) method expression nor a Build returning a function literal; this test cannot see inside it", d.pattern)
		}
	}

	// A concrete presence check rather than a count: the CLI identity family
	// is the part of this surface the assertion exists for, so name it. If
	// the walker breaks, or one of these moves under cliRoute without the
	// move being intended, this says so — where a minimum-length guard would
	// have gone on passing.
	seen := map[string]bool{}
	for _, d := range src.plain {
		seen[d.pattern] = true
	}
	for _, pattern := range []string{
		"POST /auth/cli/start",
		"POST /auth/cli/poll",
		"GET /auth/cli",
		"POST /auth/cli/approve",
		"GET /settings",
		"GET /auth/cli/tokens",
		"POST /auth/cli/tokens/revoke",
		"GET /auth/cli/whoami",
		"POST /auth/cli/revoke",
		"POST /auth/cli/accounts",
	} {
		if !seen[pattern] {
			t.Errorf("%s: not found as a plain declaration; either it moved or the walker is broken", pattern)
		}
	}

	// The link doors: linkRoute is the one resolver site for kindLink. A
	// link handler reads the principal linkRoute put on the context
	// (linkPrincipalFrom) and resolves no bearer itself, nor reads the CLI
	// gate's principal; linkRoute itself resolves through CLIPrincipal.
	if len(src.link) == 0 {
		t.Error("no kindLink declarations found; the link doors moved or the walker is broken")
	}
	for _, d := range src.link {
		sel, ok := d.handler.(*ast.SelectorExpr)
		if !ok {
			t.Errorf("%s: a kindLink handler must be a (*Server) method expression", d.pattern)
			continue
		}
		fd := src.funcs[sel.Sel.Name]
		if fd == nil {
			t.Errorf("%s: handler %s not found", d.pattern, sel.Sel.Name)
			continue
		}
		assertNoLinkResolver(t, src, d.pattern, fd.Body, map[string]bool{})
	}
	if lr := src.funcs["linkRoute"]; lr == nil || !callsSelector(lr.Body, "CLIPrincipal") && !callsSelector(lr.Body, "CLIPrincipalContext") {
		t.Error("linkRoute does not resolve the bearer through CLIPrincipal")
	}

	// The positive half: the three doors of the family that DO read a
	// bearer must read it through cliUser. Without this the test above
	// would still pass if a handler stopped authenticating altogether.
	for _, name := range []string{"handleCLIWhoami", "handleCLIRevoke", "handleCLINewAccount"} {
		fd, ok := src.funcs[name]
		if !ok {
			t.Errorf("%s: not found in the package", name)
			continue
		}
		if !callsSelector(fd.Body, "cliUser") {
			t.Errorf("%s: does not go through cliUser; a bearer-reading /auth/cli/ door must", name)
		}
	}
}

// assertResolvesOnlyPersons is assertBodyResolvesOnlyPersons with the lookup
// of a named handler folded in.
func assertResolvesOnlyPersons(t *testing.T, src *cliSource, what string, fd *ast.FuncDecl) {
	t.Helper()
	if fd == nil {
		t.Errorf("%s: handler function not found in the package", what)
		return
	}
	assertBodyResolvesOnlyPersons(t, src, what, fd.Body)
}

// assertBodyResolvesOnlyPersons fails if a handler outside /api/cli/ resolves
// a bearer by any route other than cliUser. CLIPrincipal answers for a
// SERVICE credential and CLITokenAddress is the raw resolver cliUser wraps
// (each with its ...Context form, which is the same resolver);
// a handler over here calling either one has stopped being person-only, and
// that is precisely the drift this catches. It matches identifiers, not
// only selectors: principalFrom is a package function, so a call of it is
// a bare name that a selector-only match would never see.
func assertBodyResolvesOnlyPersons(t *testing.T, src *cliSource, what string, body *ast.BlockStmt) {
	t.Helper()
	if body == nil {
		return
	}
	ast.Inspect(body, func(n ast.Node) bool {
		id, ok := n.(*ast.Ident)
		if !ok {
			return true
		}
		switch id.Name {
		case "CLIPrincipal", "CLIPrincipalContext", "CLITokenAddress", "CLITokenAddressContext", "principalFrom":
			t.Errorf("%s: resolves a bearer through %s at %s — the /auth/cli/ family must go through cliUser, which answers only for a person",
				what, id.Name, src.fset.Position(id.Pos()))
		}
		return true
	})
}

// assertNoLinkResolver fails if body, or a (*Server) method or package
// function it calls (transitively, within the package), resolves a bearer:
// CLIPrincipal, CLITokenAddress (or either's ...Context form), cliUser or
// bearer, or reads the CLI gate's
// principal (principalFrom). seen stops the descent at a function already
// read.
func assertNoLinkResolver(t *testing.T, src *cliSource, what string, body *ast.BlockStmt, seen map[string]bool) {
	t.Helper()
	if body == nil {
		return
	}
	ast.Inspect(body, func(n ast.Node) bool {
		var name string
		switch n := n.(type) {
		case *ast.SelectorExpr:
			name = n.Sel.Name
		case *ast.Ident:
			name = n.Name
		default:
			return true
		}
		switch name {
		case "CLIPrincipal", "CLIPrincipalContext", "CLITokenAddress", "CLITokenAddressContext", "cliUser", "bearer", "principalFrom":
			t.Errorf("%s: resolves a bearer through %s at %s; a link door reads linkRoute's principal (linkPrincipalFrom)",
				what, name, src.fset.Position(n.Pos()))
		case "linkRoute":
		default:
			if fd, ok := src.funcs[name]; ok && !seen[name] {
				seen[name] = true
				assertNoLinkResolver(t, src, what, fd.Body, seen)
			}
		}
		return true
	})
}

// callsSelector reports whether body calls something named name.
func callsSelector(body *ast.BlockStmt, name string) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		switch fn := call.Fun.(type) {
		case *ast.SelectorExpr:
			if fn.Sel.Name == name {
				found = true
			}
		case *ast.Ident:
			if fn.Name == name {
				found = true
			}
		}
		return true
	})
	return found
}

// TestRoleRefusalIsConstantAcrossAccounts is the reason role is checked
// before scope. The same credential at the same door gets the SAME BYTES
// whether the account segment names its own account, an account that belongs
// to someone else, or an account that does not exist at all. Were scope
// checked first, the 404/403 pair would answer "are you a member of this?"
// for any account an attacker cared to name.
func TestRoleRefusalIsConstantAcrossAccounts(t *testing.T) {
	fx := newConsoleFixture(t)
	now := time.Now()
	if err := fx.st.CreateAccount(42, "cdef", "widgets", "bob@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	// A publish credential at an OPERATE door.
	tok := serviceToken(t, fx.st, OpsAccountID, "shipper", "kass", svcrole.Publish)

	var bodies []string
	for _, acct := range []string{fx.sqid, "cdef", "zzzz"} {
		status, body := getRaw(t, fx.ts.URL+"/api/cli/apps/"+acct+"/kass/config", tok)
		if status != http.StatusForbidden {
			t.Fatalf("publish credential on the config door of %q = %d %s, want 403", acct, status, body)
		}
		bodies = append(bodies, body)
	}
	for i := 1; i < len(bodies); i++ {
		if bodies[i] != bodies[0] {
			t.Errorf("role refusal differs by account:\n own: %s\nother: %s", bodies[0], bodies[i])
		}
	}
	if !strings.Contains(bodies[0], "publish") || !strings.Contains(bodies[0], "operate") {
		t.Errorf("403 body = %s; it should name the role held and the role the door needs", bodies[0])
	}
}

// TestServiceRoleReachesTheDoorItNames: a credential whose role is on the
// door gets the ANSWER, not merely a non-403. Both halves of the gate have
// to work for that — the role gate here, and the scope resolution that finds
// the credential's own account and app without a membership in sight — so
// this is the one test that says the two compose into a working caller
// rather than into two refusals that happen to agree.
func TestServiceRoleReachesTheDoorItNames(t *testing.T) {
	fx := newConsoleFixture(t)
	tok := serviceToken(t, fx.st, OpsAccountID, "runner", "kass", svcrole.Operate)
	status, body := getRaw(t, fx.ts.URL+"/api/cli/apps/"+fx.sqid+"/kass/config", tok)
	if status != http.StatusOK {
		t.Fatalf("operate credential on the config door = %d %s, want 200", status, body)
	}
	if !strings.Contains(body, `"bundle"`) {
		t.Errorf("config body = %s, want the door's own answer", body)
	}
}

// TestEveryClosedDoorRefusesAServiceCredential walks the closedDoors list
// itself and dials every pattern on it with a real service credential over
// HTTP. Driven off the list rather than off a hand-written set of URLs, so a
// ninth closed door added later is covered the moment it is registered — and
// so the list cannot become a claim nobody checks.
//
// This is what turns closedDoors from bookkeeping into a property. On its own
// the list only says "these are registered with the zero Set"; a door that
// was reopened while the list was edited to match would still be green
// against it. Here the answer comes from the running server.
//
// The credential holds ADMIN, the role most likely to slip through, and it is
// account-scoped so no app binding can be doing the refusing instead of the
// role gate. Answers use the closed-door 403, whose body is constant
// (TestClosedDoorRefusalIsItsOwnMessage), except for the claimed source door.
// Its admission wrapper requires the same 404 for service/app credentials
// and non-members; TestAppSourceDoors proves that no
// storage read precedes these refusals. The walk checks its exact 404 too.
func TestEveryClosedDoorRefusesAServiceCredential(t *testing.T) {
	// The usage switch on, and a usage credential walks the list too: the
	// one role outside Admin's union that an app-bound door admits.
	fx := usageFixture(t, true)
	for _, tok := range []string{
		serviceToken(t, fx.st, OpsAccountID, "root", "", svcrole.Admin),
		serviceToken(t, fx.st, OpsAccountID, "meter", "kass", svcrole.Usage),
	} {
		walkClosedDoors(t, fx, tok)
	}
}

// walkClosedDoors dials every closedDoors pattern with tok and checks the
// closed-door refusal.
func walkClosedDoors(t *testing.T, fx *consoleFixture, tok string) {
	t.Helper()
	seen := 0
	for _, pattern := range closedDoors {
		method, path, found := strings.Cut(pattern, " ")
		if !found {
			t.Fatalf("closedDoors entry %q is not \"METHOD /path\"", pattern)
		}
		// Fill the wildcards with things that EXIST where they can, so a 403
		// is the role gate refusing and not a 404 arriving first. Order is
		// role before scope, so this is belt and braces.
		u := strings.NewReplacer(
			"{account}", fx.sqid,
			"{app}", "kass",
			"{fleet}", "edge",
			"{label}", "box1",
			"{name}", "hub",
			"{host}", "web.go.tito.io",
			"{id}", "deadbeefdeadbeef",
			"{level}", "0",
			"{span}", "1-1",
			"{version}", "v1",
			"{alias}", "fast",
			"{address}", "paul@keymail.dev",
		).Replace(path)
		if strings.Contains(u, "{") {
			t.Fatalf("closedDoors entry %q has a wildcard this test does not fill", pattern)
		}
		body := ""
		if method == http.MethodPost || method == http.MethodPut {
			body = `{}`
		}
		status, _, out := rawReq(t, method, fx.ts.URL+u, tok, body)
		if pattern == "GET /api/cli/apps/{account}/{app}/source" {
			if status != http.StatusNotFound || out != "404 page not found\n" {
				t.Errorf("%s = %d %q, want the claimed source door's identical 404", pattern, status, out)
			}
		} else {
			if status != http.StatusForbidden {
				t.Errorf("%s = %d %s, want the closed-door 403", pattern, status, out)
			}
			if !strings.Contains(out, "closed to service credentials") {
				t.Errorf("%s body = %s, want the closed-door refusal", pattern, out)
			}
		}
		seen++
	}
	if seen != len(closedDoors) || seen != 153 {
		t.Errorf("walked %d closed doors, want all %d (and 153 today: the person lookup, the two app icon doors, the two sign-in gate doors, the sign-in watch pass door, three domain purchase doors, two domain transfer doors, the account's domains list, four saved-contact doors, the domain point door, the transfer resolve door, two managed admission doors, the fleet show door, two managed configuration doors, the managed confirm-gone door, three environment ownership doors, instance-token, three door-key doors, the routes door, the regional placements write, instances-manifest, the app update policy, sidecars-manifest, the route-channel move, three instance update settings doors, two db replica doors, the forwarded db read, eleven fleets (with the managed box and fleet remove doors and the two maintenance doors), the instance label door, the fleet secrets key door, the two person link doors (list and unlink), the share mint, the operator's share stop, the six home link doors, four services, two email credentials, email pause, push pause, the build probe, the swap policy, the copy count, the interactive setting and its read, two interactive approval poll doors, the interactive session door, two app policy doors, the process-size door, two app region doors, the live tenancy read, the layout read, the activation-cancel door, thirteen system doors, three deployment-wide antivirus, the PDF status door, the media status door, three platform geoip doors, two pointer digest doors, the hostname history status, the channel resign, the canary retire (#1634), two release authorize doors, the two unbound-record doors (#1684), four store-entitlement doors, the store versioning setter, two account plan doors, three platform grant doors, two billing problem doors, the billing revenue and payments doors, the billing house door, three account subdomain doors, the subdomain inventory, the two certificate import doors (#1429), the two platform update hold doors (#1442), the five inference operator doors (credit, credit wait, alias set, price set, authority recover), the four inference customer doors (enable, disable, account status, models), and the claimed source door)",
			seen, len(closedDoors))
	}
}

// TestAdminIsRefusedAtAClosedDoor proves the escalation cut end to end, not
// just in the table. Admin is the union of every role, so it is the one
// credential most likely to slip through a door that named no roles — and
// the zero Set has to refuse it too, or "forgot to name a role" would read
// as "admin-only" rather than as the closure it is.
func TestAdminIsRefusedAtAClosedDoor(t *testing.T) {
	fx := newConsoleFixture(t)
	tok := serviceToken(t, fx.st, OpsAccountID, "root", "", svcrole.Admin)
	if status, body := postRaw(t, fx.ts.URL+"/api/cli/apps/"+fx.sqid+"/kass/instance-token",
		map[string]string{}, tok); status != http.StatusForbidden {
		t.Fatalf("admin credential minting a token = %d %s, want 403", status, body)
	}
	if status, body := postRaw(t, fx.ts.URL+"/api/cli/fleets/"+fx.sqid+"/new",
		map[string]string{"name": "edge"}, tok); status != http.StatusForbidden {
		t.Fatalf("admin credential enrolling a fleet = %d %s, want 403", status, body)
	}
}

// TestClosedDoorRefusalIsItsOwnMessage: a door no role reaches must not say
// "this door needs one of []". That renders from the general refusal when
// Roles() is empty, and it misleads — it implies some role exists that would
// work, and sends whoever reads it looking for the role that opens the mint
// door. The closed-door answer is its own sentence, and it is CONSTANT: the
// same bytes for every role and every account segment, so it discloses
// neither what the caller holds nor whether the account it named is real.
func TestClosedDoorRefusalIsItsOwnMessage(t *testing.T) {
	fx := newConsoleFixture(t)
	now := time.Now()
	if err := fx.st.CreateAccount(42, "cdef", "widgets", "bob@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	admin := serviceToken(t, fx.st, OpsAccountID, "root", "", svcrole.Admin)
	shipper := serviceToken(t, fx.st, OpsAccountID, "shipper", "kass", svcrole.Publish)

	var bodies []string
	for _, c := range []struct{ tok, acct string }{
		{admin, fx.sqid}, {shipper, fx.sqid}, {admin, "cdef"}, {shipper, "zzzz"},
	} {
		status, body := postRaw(t, fx.ts.URL+"/api/cli/apps/"+c.acct+"/kass/instance-token",
			map[string]string{}, c.tok)
		if status != http.StatusForbidden {
			t.Fatalf("closed door = %d %s, want 403", status, body)
		}
		bodies = append(bodies, body)
	}
	for i := 1; i < len(bodies); i++ {
		if bodies[i] != bodies[0] {
			t.Errorf("closed-door refusal varies with the caller or the account:\n %s\n %s", bodies[0], bodies[i])
		}
	}
	if strings.Contains(bodies[0], "[]") || strings.Contains(bodies[0], "needs one of") {
		t.Errorf("closed-door refusal = %s; it must not offer a role list, there is no role that works", bodies[0])
	}
	if !strings.Contains(bodies[0], "closed to service credentials") {
		t.Errorf("closed-door refusal = %s; it should say the door is closed to service credentials", bodies[0])
	}
}

// TestPersonNeverMeetsTheRoleGate: a person's authority is their membership
// set, evaluated per request by the handler. The role gate is for service
// principals only and must be invisible to a human at a terminal — including
// at the doors only `admin` reaches.
func TestPersonNeverMeetsTheRoleGate(t *testing.T) {
	fx := newConsoleFixture(t)
	tok := cliToken(t, fx, "paul@keymail.dev", "code-role-gate-person")
	for _, u := range []string{
		fx.ts.URL + "/api/cli/apps/" + fx.sqid + "/kass/ledgers",
		fx.ts.URL + "/api/cli/apps/" + fx.sqid + "/kass/config",
		fx.ts.URL + "/api/cli/apps/" + fx.sqid + "/kass/store",
		// The zero-Set doors are the ones that matter here. They refuse
		// EVERY role, so a gate that mistook a person for a service
		// principal would lock every human out of `carlos instances token`
		// and `carlos fleets` — the loudest possible regression, and the
		// one a test named for the person's exemption should be the place
		// to find covered.
		fx.ts.URL + "/api/cli/fleets/" + fx.sqid,
	} {
		if status, body := getRaw(t, u, tok); status == http.StatusForbidden {
			t.Errorf("person at %s = 403 %s; the role gate must not see a person at all", u, body)
		}
	}
	for _, u := range []string{
		fx.ts.URL + "/api/cli/apps/" + fx.sqid + "/kass/instance-token",
		fx.ts.URL + "/api/cli/fleets/" + fx.sqid + "/new",
	} {
		if status, body := postRaw(t, u, map[string]string{"name": "edge"}, tok); status == http.StatusForbidden {
			t.Errorf("person at %s = 403 %s; a closed door is closed to SERVICE credentials, not to people", u, body)
		}
	}
}

// TestCLIRouteUnauthorizedMatchesCLIUser: the gate's 401 and cliUser's 401
// are the SAME BYTES. If they differed, "this bearer is a service credential
// at a person's door" would be distinguishable from "this bearer does not
// exist" — which is exactly the property the service-principal model exists
// to hold.
func TestCLIRouteUnauthorizedMatchesCLIUser(t *testing.T) {
	fx := newConsoleFixture(t)
	// /auth/cli/whoami is cliUser's own door; /api/cli/apps is cliRoute's.
	userStatus, userBody := getRaw(t, fx.ts.URL+"/auth/cli/whoami", "not-a-token")
	routeStatus, routeBody := getRaw(t, fx.ts.URL+"/api/cli/apps", "not-a-token")
	if userStatus != http.StatusUnauthorized || routeStatus != http.StatusUnauthorized {
		t.Fatalf("whoami = %d, apps = %d; want 401 from both", userStatus, routeStatus)
	}
	if userBody != routeBody {
		t.Errorf("401 bodies differ:\ncliUser:  %s\ncliRoute: %s", userBody, routeBody)
	}
	// A revoked service credential is the same answer as a fabricated one.
	tok := serviceToken(t, fx.st, OpsAccountID, "gone", "kass", svcrole.Publish)
	if err := fx.st.RevokeServicePrincipal(OpsAccountID, "gone", time.Now()); err != nil {
		t.Fatal(err)
	}
	if status, body := getRaw(t, fx.ts.URL+"/api/cli/apps", tok); status != http.StatusUnauthorized || body != routeBody {
		t.Errorf("revoked service credential = %d %s, want the fabricated-token 401 %s", status, body, routeBody)
	}
}

// TestPrincipalReachesTheHandler: cliRoute resolves the bearer once and hands
// the result down the request context, so the handler's own resolution (Task
// 4's collapse of apiInstancePrincipal) needs no second database read. The
// probe door is registered on this fixture's own server, which is why it does
// not disturb the coverage tests above.
func TestPrincipalReachesTheHandler(t *testing.T) {
	fx := newConsoleFixture(t)
	got := make(chan Principal, 1)
	fx.srv.cliRoute(routeDecl{Pattern: "GET /api/cli/probe", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Publish)}, func(w http.ResponseWriter, r *http.Request) {
		p, ok := principalFrom(r.Context())
		if !ok {
			t.Error("principalFrom: no principal on a cliRoute request")
		}
		got <- p
		w.WriteHeader(http.StatusNoContent)
	})

	tok := serviceToken(t, fx.st, OpsAccountID, "shipper", "kass", svcrole.Publish)
	if status, body := getRaw(t, fx.ts.URL+"/api/cli/probe", tok); status != http.StatusNoContent {
		t.Fatalf("probe = %d %s, want 204", status, body)
	}
	p := <-got
	if p.Kind != PrincipalService || p.Role != svcrole.Publish || p.Name != "shipper" ||
		p.App != "kass" || p.AccountID != OpsAccountID {
		t.Errorf("principal = %+v, want the shipper service principal", p)
	}

	person := cliToken(t, fx, "paul@keymail.dev", "code-role-gate-probe")
	if status, body := getRaw(t, fx.ts.URL+"/api/cli/probe", person); status != http.StatusNoContent {
		t.Fatalf("probe as a person = %d %s, want 204", status, body)
	}
	p = <-got
	if p.Kind != PrincipalUser || p.Address != "paul@keymail.dev" {
		t.Errorf("principal = %+v, want paul as a person", p)
	}
}

// TestPrincipalFromEmptyContextIsNotAPrincipal: nothing outside this package
// can forge a principal onto a request, and a request that never went through
// cliRoute reports no principal rather than a zero-valued one that would read
// as a user principal with no address.
func TestPrincipalFromEmptyContextIsNotAPrincipal(t *testing.T) {
	if p, ok := principalFrom(context.Background()); ok {
		t.Errorf("principalFrom(background) = %+v, true; want ok=false", p)
	}
}
