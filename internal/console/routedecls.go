package console

import (
	"fmt"
	"net/http"

	"github.com/carlosframework/platform/internal/svcrole"
	"github.com/carlosframework/platform/internal/version"
)

// routeKind picks the helper a declaration is registered through, and so
// the wrapper its handler runs behind.
type routeKind uint8

const (
	// kindPlain is registerRoute alone: no role gate. Never an /api/cli/
	// door (TestAuthCLIFamilyResolvesOnlyPersons, the bypass scan).
	kindPlain routeKind = iota
	// kindCLI is cliRoute: the bearer resolved once and the role gate.
	kindCLI
	// kindCLIJournaled is cliRouteJournaled: cliRoute whose refusals are
	// also told to Refused.
	kindCLIJournaled
	// kindCLIScoped is cliScopedRoute: the team role admitted, with the
	// scope step for Target before the handler.
	kindCLIScoped
	// kindLink is linkRoute: a linked deployment's own doors under
	// /api/link (linked deployments spec §6.1). Only a link credential is
	// admitted, its channel is synced, and the principal is handed down;
	// every other bearer gets the no-bearer 401. Machine-to-machine doors
	// with no browser twin, so not parity members.
	kindLink
)

// isCLI reports whether the kind is one of the /api/cli/ door kinds.
func (k routeKind) isCLI() bool {
	return k == kindCLI || k == kindCLIJournaled || k == kindCLIScoped
}

// parityMember reports whether a declaration of this kind is a console
// parity member: the browser's and the plain doors, not the /api/cli/ doors
// nor the link doors.
func (k routeKind) parityMember() bool { return k == kindPlain }

// routeGate is a named predicate over Config. A declaration with a gate is
// registered only when the gate holds for the console's configuration at
// the moment registerDecls runs.
type routeGate struct {
	name  string
	holds func(Config) bool
}

var (
	gateDemo        = &routeGate{"demo", func(c Config) bool { return c.Demo.Enabled || c.Demo.BoxMode() }}
	gateHostClaim   = &routeGate{"host-claim", func(c Config) bool { return c.HostClaim }}
	gateNoHostClaim = &routeGate{"no-host-claim", func(c Config) bool { return !c.HostClaim }}
	gateRegionHA    = &routeGate{"region-ha", func(c Config) bool { return c.HostClaim && c.RegionHA }}
	gateMoves       = &routeGate{"moves", func(c Config) bool { return c.MovesEnabled }}
	// gateInstanceUsage is CONSOLE_INSTANCE_USAGE (instance usage design
	// §12): the usage read is registered only while it is on.
	gateInstanceUsage = &routeGate{"instance-usage", func(c Config) bool { return c.InstanceUsage }}
)

// routeGates is every gate a declaration may carry. The equality test
// (TestRouteDeclsMatchRegistrations) flips each one on and off.
var routeGates = []*routeGate{gateDemo, gateHostClaim, gateNoHostClaim, gateRegionHA, gateMoves, gateInstanceUsage}

// routeDecl is one console route: everything its registration needs.
type routeDecl struct {
	// Pattern is the mux pattern exactly as registered, method first when
	// it has one ("GET /a/{sqid}/apps/{app}", or methodless
	// "/fleet/architecture").
	Pattern string
	Kind    routeKind
	// Off is what the door does for an account an operator suspended
	// (suspendgate.go). Left unset, a read stays open and a change that
	// names an account in its path is refused.
	Off offClass
	// Gate is nil for a route every console registers.
	Gate *routeGate
	// Allow is the role set of a cli kind. The zero Set admits no
	// service credential.
	Allow svcrole.Set
	// Target is the scope step of a kindCLIScoped door.
	Target scopeTarget
	// Refused is a kindCLIJournaled door's refusal hook, a method
	// expression.
	Refused func(*Server, *http.Request, Principal, int)
	// Handler is a method expression, e.g. (*Server).handleHome. Exactly
	// one of Handler and Build is set.
	Handler func(*Server, http.ResponseWriter, *http.Request)
	// Build returns the handler for one that closes over state. A plain
	// declaration's Build returns a function literal, so the person-only
	// scan can read its body.
	Build func(*Server) http.HandlerFunc
}

// routeDecls is every route the console registers. NewServer registers
// from it through registerDecls, and nothing else in the package touches
// the mux (TestClaimConsoleMuxHasOneRegistrar).
var routeDecls = []routeDecl{
	// The browser console, its sign-in and the unauthenticated doors
	// (server.go): pages, forms, webhooks and the box doors.
	{Pattern: "GET /{$}", Handler: (*Server).handleHome},
	{Pattern: "GET /static/{hash}/{file...}", Handler: (*Server).handleStatic},
	{Pattern: "POST /auth/continue", Off: offAllow, Handler: (*Server).handleContinue},
	{Pattern: "GET /auth/email/link", Handler: (*Server).handleEmailLinkPage},
	{Pattern: "POST /auth/email/link", Off: offAllow, Handler: (*Server).handleEmailLink},
	{Pattern: "POST /auth/email/code", Off: offAllow, Handler: (*Server).handleEmailCode},
	{Pattern: "POST /auth/email/stepup/code", Off: offAllow, Handler: (*Server).handleStepUpEmailCode},
	{Pattern: "GET /auth/signin", Handler: (*Server).handleSignin},
	{Pattern: "GET /auth/callback", Handler: (*Server).handleCallback},
	// Passkey step-up (stepup.go): where a re-authentication lands, on its own
	// route so a step-up code and a sign-in code are never interchangeable.
	{Pattern: "GET /auth/stepup/callback", Handler: (*Server).handleStepUpCallback},
	{Pattern: "GET /auth/confirm", Handler: (*Server).handleConfirm},
	// Signing in to a sign-in-gated app (signin_flow.go, spec §3.3, §3.5):
	// begin starts an attempt, authorize issues the pass. Both outside
	// /a/{sqid}/..., and neither names an app in its path.
	{Pattern: "GET /signin/begin", Handler: (*Server).handleSigninBegin},
	{Pattern: "GET /signin/authorize", Handler: (*Server).handleSigninAuthorize},
	{Pattern: "POST /auth/signout", Off: offAllow, Handler: (*Server).handleSignout},
	{Pattern: "GET /fleet", Handler: (*Server).handleDashboard},
	{Pattern: "GET /fleet/accounts", Handler: (*Server).handleOpAccounts},
	{Pattern: "GET /fleet/activity", Handler: (*Server).handleActivity},
	{Pattern: "GET /fleet/apps", Handler: (*Server).handleOpApps},
	{Pattern: "GET /fleet/boxes", Handler: (*Server).handleBoxes},
	{Pattern: "GET /fleet/index", Handler: (*Server).handleOpIndex},
	{Pattern: "GET /fleet/people", Handler: (*Server).handlePeople},
	{Pattern: "GET /fleet/people/{address}", Handler: (*Server).handlePerson},
	{Pattern: "GET /fleet/store", Handler: (*Server).handleStoreApprovalsPage},
	{Pattern: "POST /fleet/store/{account}/{decision}", Off: offAllow, Handler: (*Server).handleStoreDecisionPage},
	{Pattern: "POST /a/{sqid}/store/apply", Handler: (*Server).handleStoreApplyPage},
	{Pattern: "POST /a/{sqid}/dpa/accept", Handler: (*Server).handleDPAAccept},
	{Pattern: "GET /a/{sqid}/settings/dpa", Handler: (*Server).handleDPARecord},
	{Pattern: "GET /a/{sqid}/settings/dpa.pdf", Handler: (*Server).handleDPAPDF},
	{Pattern: "GET /fleet/metrics", Handler: (*Server).handleFleetMetrics},
	// Fleet alerts (alertpages.go): the operator pages, same gate. Their
	// writes are registered without a method, as the economics doors below
	// are and for the same reason: a wrong method answers the unknown
	// route's 404, never a 405 that says the door is there.
	{Pattern: "GET /fleet/alerts", Handler: (*Server).handleFleetAlerts},
	{Pattern: "GET /fleet/alerts/history", Handler: (*Server).handleFleetAlertHistory},
	{Pattern: "/fleet/alerts/connectors", Off: offAllow, Handler: (*Server).handleAlertConnectorAdd},
	{Pattern: "/fleet/alerts/connectors/{id}/test", Off: offAllow, Handler: (*Server).handleAlertConnectorTest},
	{Pattern: "/fleet/alerts/connectors/{id}/confirm-link", Off: offAllow, Handler: (*Server).handleAlertConnectorConfirmLink},
	{Pattern: "/fleet/alerts/connectors/{id}/delete", Off: offAllow, Handler: (*Server).handleAlertConnectorDelete},
	{Pattern: "/fleet/alerts/rules/{rule}", Off: offAllow, Handler: (*Server).handleAlertRuleSave},
	// The copy rule's per-app settings (app alerts addendum §5), off on a
	// host-claim console, where the claim gate refuses their writes.
	{Pattern: "/fleet/alerts/rules/copy_unhealthy/apps", Off: offAllow, Gate: gateNoHostClaim, Handler: (*Server).handleAlertCopyAppSave},
	{Pattern: "/fleet/alerts/rules/copy_unhealthy/apps/delete", Off: offAllow, Gate: gateNoHostClaim, Handler: (*Server).handleAlertCopyAppDelete},
	// The links alert messages carry, public: the token is the credential.
	// Each GET shows a page and acts on nothing; only the POST acts, so a
	// scanner that opens every link in a mail changes nothing.
	{Pattern: "GET /alerts/confirm/{token}", Handler: (*Server).handleAlertConfirmPage},
	{Pattern: "POST /alerts/confirm/{token}", Off: offAllow, Handler: (*Server).handleAlertConfirm},
	{Pattern: "GET /alerts/unsubscribe/{token}", Handler: (*Server).handleAlertUnsubscribePage},
	{Pattern: "POST /alerts/unsubscribe/{token}", Off: offAllow, Handler: (*Server).handleAlertUnsubscribe},
	{Pattern: "GET /alerts/snooze/{token}", Handler: (*Server).handleAlertSnoozePage},
	{Pattern: "POST /alerts/snooze/{token}", Off: offAllow, Handler: (*Server).handleAlertSnooze},
	{Pattern: "GET /alerts/signing-key", Handler: (*Server).handleAlertSigningKey},
	{Pattern: "GET /fleet/economics", Handler: (*Server).handleEconomics},
	// The operator's Protection page (protectionview.go) and its JSON door:
	// what the edge guard did across every app. Operators only, as Economics.
	{Pattern: "GET /fleet/protection", Handler: (*Server).handleFleetProtection},
	{Pattern: "GET /fleet/protection/data", Handler: (*Server).handleFleetProtectionData},
	// The operator's restore tests (fleetbackups_page.go), operatorOnly.
	{Pattern: "GET /fleet/backups", Handler: (*Server).handleFleetBackups},
	// The operator's legal documents and letterhead (oplegal.go),
	// operatorOnly. The two writes are registered without a method, as the
	// alert doors above are: a wrong method answers the unknown route's 404.
	{Pattern: "GET /fleet/legal", Handler: (*Server).handleOpLegal},
	{Pattern: "/fleet/legal/publish", Off: offAllow, Handler: (*Server).handleOpLegalPublish},
	{Pattern: "/fleet/legal/letterhead", Off: offAllow, Handler: (*Server).handleOpLegalLetterhead},
	// The deployment's map (archpage.go), same operatorOnly gate. BOTH are
	// registered WITHOUT a method prefix, for the reason spelled out below
	// the economics doors: a "GET /path" pattern answers a POST with 405 +
	// Allow, which distinguishes this route from an unrouted one to anyone
	// who merely guessed the URL — the exact probe the gate exists to
	// prevent. Each handler checks r.Method itself, first thing.
	{Pattern: "/fleet/architecture", Off: offAllow, Handler: (*Server).handleArchitecture},
	{Pattern: "/fleet/architecture/refresh", Off: offAllow, Handler: (*Server).handleArchitectureRefresh},
	// Per-account table (Task 14): same gate, its own search/filter/cursor
	// controls (econlistquery.go) over the same LoadEconomics rows.
	{Pattern: "GET /fleet/economics/accounts", Handler: (*Server).handleEconomicsAccounts},
	// Unit economics (Task 12): scenario/bill writes, operator-only, same
	// gate shape as handleDashboard above. GET /fleet/economics is handled
	// above by handleEconomics (Task 13). Registered WITHOUT a method
	// prefix, deliberately: a
	// "POST /path" pattern answers a GET with 405 + Allow, which leaks that
	// the route exists to someone who merely guessed the URL — the exact
	// probe operatorOnly's 404-to-everyone gate exists to prevent. Each
	// handler below checks r.Method itself, before anything else, so a
	// wrong-method request is byte-identical to an unknown route.
	{Pattern: "/fleet/economics/scenarios", Off: offAllow, Handler: (*Server).handleEconomicsScenarioSave},
	{Pattern: "/fleet/economics/bill", Off: offAllow, Handler: (*Server).handleEconomicsBillSave},
	{Pattern: "/api/economics/bill", Off: offAllow, Handler: (*Server).handleAPIEconomicsBill},
	{Pattern: "/api/economics/backhaul", Off: offAllow, Handler: (*Server).handleAPIEconomicsBackhaul},
	// Account tier (economics-v2, Task 4): same bare-registration/method-
	// first reasoning as the two doors above.
	{Pattern: "/fleet/economics/tier", Off: offAllow, Handler: (*Server).handleEconomicsTierSave},
	// The operator Billing pages (opbilling.go). Registered on every console
	// and WITHOUT a method prefix, for the reason above: with billing off, a
	// wrong method, or anyone but an operator, billingPageGate answers the
	// missing-route 404 itself.
	{Pattern: "/fleet/billing", Off: offAllow, Handler: (*Server).handleOpBilling},
	{Pattern: "/fleet/billing/accounts", Off: offAllow, Handler: (*Server).handleOpBillingAccounts},
	{Pattern: "/fleet/billing/payments", Off: offAllow, Handler: (*Server).handleOpBillingPayments},
	// The billing sync (opbilling_sync.go): the pages' script and Sync now
	// POST the start (CSRF); the script polls the status. Same bare
	// registration: billingSyncGate answers the missing-route 404.
	{Pattern: "/fleet/billing/sync", Off: offAllow, Handler: (*Server).handleOpBillingSync},
	{Pattern: "/fleet/billing/sync/status", Off: offAllow, Handler: (*Server).handleOpBillingSyncStatus},
	// Account-scoped and explicit: /a/<sqid>/apps/<app> rather than
	// account-by-session, so a link a teammate opens lands where you meant.
	{Pattern: "GET /a/{sqid}/{$}", Handler: (*Server).handleAccountHome},
	{Pattern: "GET /a/{sqid}/index", Handler: (*Server).handleAccountIndex},
	// The account's domains (accountdomainspage.go, Plan 2a): member reads,
	// not gated on buying, since a domain registered elsewhere needs nothing
	// configured.
	{Pattern: "GET /a/{sqid}/domains", Handler: (*Server).handleAccountDomains},
	{Pattern: "GET /a/{sqid}/domains/{domain}", Handler: (*Server).handleAccountDomain},
	// Check now on a domain's page (domaincheck.go): a member looks at its
	// addresses' DNS at once. Under /domains/check/, not
	// /domains/{domain}/check, which the mux refuses beside
	// /domains/contacts/{id}. Not registered on a host-claim console, as the
	// buy doors beside it are not (domainCheckFor offers no button there).
	{Pattern: "POST /a/{sqid}/domains/check/{domain}", Off: offAllow, Gate: gateNoHostClaim, Handler: (*Server).handleAccountDomainCheck},
	// Buying at the account (accountdomainbuy.go, Plan 2a Task 9): the
	// three-step page, its search and its purchase, the purchase card
	// Checkout returns to and its poll, and the saved contacts' forms.
	// Owner sessions, CSRF on every post; a member, a stranger and another
	// account's purchase or contact get the same 404. Go's mux prefers
	// these literals over {domain} above. Not registered on a host-claim
	// console, where buying is off.
	{Pattern: "GET /a/{sqid}/domains/buy", Gate: gateNoHostClaim, Handler: (*Server).handleAccountDomainBuy},
	{Pattern: "POST /a/{sqid}/domains/buy/check", Off: offAllow, Gate: gateNoHostClaim, Handler: (*Server).handleAccountDomainBuyCheck},
	{Pattern: "POST /a/{sqid}/domains/buy", Gate: gateNoHostClaim, Handler: (*Server).handleAccountDomainBuyPay},
	{Pattern: "GET /a/{sqid}/domains/purchases/{id}", Gate: gateNoHostClaim, Handler: (*Server).handleAccountDomainPurchase},
	{Pattern: "GET /a/{sqid}/domains/purchases/{id}/status", Gate: gateNoHostClaim, Handler: (*Server).handleAccountDomainPurchaseStatus},
	{Pattern: "POST /a/{sqid}/domains/contacts", Gate: gateNoHostClaim, Handler: (*Server).handleDomainContactAdd},
	{Pattern: "POST /a/{sqid}/domains/contacts/{id}", Gate: gateNoHostClaim, Handler: (*Server).handleDomainContactEdit},
	{Pattern: "POST /a/{sqid}/domains/contacts/{id}/remove", Gate: gateNoHostClaim, Handler: (*Server).handleDomainContactRemove},
	// Moving a domain registered elsewhere here (accountdomaintransfer.go,
	// transfers in): the form and its start, behind the buy door's gate;
	// its card is the purchase card above. Under /domains/transfer/, not
	// /domains/{domain}/transfer, which the mux refuses beside
	// /domains/purchases/{id} (both match /domains/purchases/transfer).
	{Pattern: "GET /a/{sqid}/domains/transfer/{domain}", Gate: gateNoHostClaim, Handler: (*Server).handleAccountDomainTransfer},
	{Pattern: "POST /a/{sqid}/domains/transfer/{domain}", Gate: gateNoHostClaim, Handler: (*Server).handleAccountDomainTransferStart},
	{Pattern: "GET /a/{sqid}/fleet", Handler: (*Server).handleAccountFleetTab},
	{Pattern: "GET /a/{sqid}/fleet/byo", Handler: (*Server).handleFleetBYO},
	{Pattern: "GET /a/{sqid}/team", Handler: (*Server).handleTeam},
	{Pattern: "GET /a/{sqid}/settings", Handler: (*Server).handleAccountSettings},
	{Pattern: "POST /a/{sqid}/errors/level", Handler: (*Server).handleAccountErrorLevel},
	{Pattern: "POST /a/{sqid}/analytics/setting", Handler: (*Server).handleAccountAnalyticsSetting},
	// Plans 4d: owners choose what stays after a lapse (planlapse_keep.go).
	{Pattern: "GET /a/{sqid}/plan/keep", Handler: (*Server).handlePlanKeep},
	{Pattern: "POST /a/{sqid}/plan/keep", Handler: (*Server).handlePlanKeepSave},
	// Plans 6b: an owner's Confirm now finishes a billing operation left
	// without a definite outcome (billingops.go). 404 with billing off.
	{Pattern: "POST /a/{sqid}/billing/confirm", Handler: (*Server).handleBillingConfirm},
	// Plans 6b: Checkout (billingcheckout.go). The owner's buy and Start over
	// POST, Continue back to an open payment page, and the return from it.
	// 404 with billing off.
	{Pattern: "POST /a/{sqid}/billing/checkout", Handler: (*Server).handleBillingCheckout},
	{Pattern: "GET /a/{sqid}/billing/continue", Handler: (*Server).handleBillingContinue},
	{Pattern: "GET /a/{sqid}/billing/done", Handler: (*Server).handleBillingDone},
	// Plans 6b: an owner's pack change or plan upgrade, and stopping or
	// resuming renewal (billingchange.go). 404 with billing off.
	{Pattern: "POST /a/{sqid}/billing/change", Handler: (*Server).handleBillingChange},
	{Pattern: "POST /a/{sqid}/billing/renewal", Off: offAllow, Handler: (*Server).handleBillingRenewal},
	// Managed boxes: an owner buys places, and stops them (boxbuying.go).
	{Pattern: "POST /a/{sqid}/billing/boxes", Gate: gateNoHostClaim, Handler: (*Server).handleBillingBoxes},
	{Pattern: "POST /a/{sqid}/billing/boxes/stop", Gate: gateNoHostClaim, Off: offAllow, Handler: (*Server).handleBillingBoxesStop},
	// Plans 6b: an owner's way to the provider's locked portal for cards
	// and invoices (billingportal.go). 404 with billing off.
	{Pattern: "POST /a/{sqid}/billing/portal", Off: offAllow, Handler: (*Server).handleBillingPortal},
	// The card setup is for buying domains, so it goes where buying goes.
	{Pattern: "POST /a/{sqid}/billing/card", Gate: gateNoHostClaim, Handler: (*Server).handleBillingCard},
	// The billing page (billingpage.go): member-readable, its forms the
	// owner's. 404 with billing off.
	{Pattern: "GET /a/{sqid}/billing", Handler: (*Server).handleBilling},
	// Go 1.22's mux prefers this literal over apps/{app} below — exactly why
	// "new" must be a reserved app name (claimApp): an app so named could
	// never be viewed.
	{Pattern: "GET /a/{sqid}/apps/new", Handler: (*Server).handleNewAppForm},
	{Pattern: "POST /a/{sqid}/apps/new", Handler: (*Server).handleNewApp},
	{Pattern: "POST /a/{sqid}/apps/new/region", Handler: (*Server).handleNewAppRegion},
	{Pattern: "GET /a/{sqid}/apps/{app}/source", Handler: (*Server).handleBrowserAppSource},
	{Pattern: "GET /a/{sqid}/apps/{app}", Handler: (*Server).handleApp},
	{Pattern: "GET /a/{sqid}/apps/{app}/index", Handler: (*Server).handleAppIndex},
	{Pattern: "GET /a/{sqid}/apps/{app}/releases", Handler: (*Server).handleAppReleases},
	// The retired Deployments tab: Live now on the Releases page took its
	// table. accountApp's gates run before the 303.
	{Pattern: "GET /a/{sqid}/apps/{app}/deployments", Handler: (*Server).handleAppDeploymentsRedirect},
	{Pattern: "GET /a/{sqid}/apps/{app}/account-review", Handler: (*Server).handleAppAccountReview},
	{Pattern: "GET /a/{sqid}/apps/{app}/instances", Handler: (*Server).handleAppInstances},
	{Pattern: "GET /a/{sqid}/apps/{app}/instances/{host}", Handler: (*Server).handleAppInstance},
	{Pattern: "POST /a/{sqid}/apps/{app}/restart", Handler: (*Server).handleAppRestart},
	{Pattern: "POST /a/{sqid}/apps/{app}/instances/{host}/restart", Handler: (*Server).handleInstanceRestart},
	{Pattern: "POST /a/{sqid}/apps/{app}/instances/{host}/retry", Handler: (*Server).handleInstanceRetry},
	{Pattern: "POST /a/{sqid}/apps/{app}/instances/{host}/updates", Handler: (*Server).handleBrowserUpdates},
	{Pattern: "POST /a/{sqid}/apps/{app}/instances/{host}/updates/install", Handler: (*Server).handleBrowserUpdateNow},
	{Pattern: "GET /a/{sqid}/apps/{app}/logs", Handler: (*Server).handleAppLogs},
	{Pattern: "GET /a/{sqid}/apps/{app}/logs/data", Handler: (*Server).handleAppLogsData},
	// The Errors tab and its two setting doors (errorsview.go): the tab is
	// member-readable like every other app tab; the level is the owner's,
	// at app and account level, and both POSTs go through the console gate
	// (CSRF, then owner, then the byte-identical 404).
	{Pattern: "GET /a/{sqid}/apps/{app}/errors", Handler: (*Server).handleAppErrors},
	{Pattern: "POST /a/{sqid}/apps/{app}/errors/level", Handler: (*Server).handleAppErrorLevel},
	// Availability (errorsview.go): the Errors tab's sibling for the
	// failures that are the instance's, not the request's — edge 502/503/504
	// by cause and the platform's lifecycle events. Member-readable, no
	// setting of its own.
	{Pattern: "GET /a/{sqid}/apps/{app}/availability", Handler: (*Server).handleAppAvailability},
	// The Analytics tab (analyticsview.go) and the switch beside it. The tab
	// is member-readable like every other app tab; the switch rides the same
	// gate the errors level does at both levels, and bumps the serial where
	// the errors level does not: a box acts on whether the edge counts.
	{Pattern: "GET /a/{sqid}/apps/{app}/analytics", Handler: (*Server).handleAppAnalytics},
	{Pattern: "GET /a/{sqid}/apps/{app}/analytics/live", Handler: (*Server).handleAnalyticsLive},
	{Pattern: "POST /a/{sqid}/apps/{app}/analytics/setting", Handler: (*Server).handleAppAnalyticsSetting},
	// The Protection tab (protectionview.go) and its JSON door: what the
	// edge guard checked, recorded and blocked for the app. Member-readable
	// like the Analytics tab, through the same gate.
	{Pattern: "GET /a/{sqid}/apps/{app}/protection", Handler: (*Server).handleAppProtection},
	{Pattern: "GET /a/{sqid}/apps/{app}/protection/data", Handler: (*Server).handleAppProtectionData},
	{Pattern: "POST /a/{sqid}/apps/{app}/protection/setting", Handler: (*Server).handleAppProtectionSetting},
	{Pattern: "GET /a/{sqid}/apps/{app}/activity", Handler: (*Server).handleAppActivity},
	{Pattern: "GET /a/{sqid}/apps/{app}/settings", Handler: (*Server).handleAppSettings},
	{Pattern: "GET /a/{sqid}/apps/{app}/settings/{section}", Handler: (*Server).handleAppSettings},
	{Pattern: "GET /a/{sqid}/apps/{app}/settings/index", Handler: (*Server).handleAppSettingsIndex},
	// The Environments section's one form (envform.go): any member, CSRF;
	// staging re-renders, Save writes one bundle.
	{Pattern: "POST /a/{sqid}/apps/{app}/settings/environments", Handler: (*Server).handleEnvForm},
	// The pipeline settings page (pipelinepage.go, release pipelines v2 §5)
	// is the Settings tab's Release pipeline section; the old GET answers
	// with a 303 to it, after accountApp's gates. POST goes through the same
	// guarded path the API PUT does, and keeps this path.
	{Pattern: "GET /a/{sqid}/apps/{app}/pipeline", Handler: (*Server).handleAppPipelineRedirect},
	{Pattern: "POST /a/{sqid}/apps/{app}/pipeline", Handler: (*Server).handlePipelineSettingsSave},
	{Pattern: "POST /a/{sqid}/apps/{app}/promote", Handler: (*Server).handlePromote},
	{Pattern: "POST /a/{sqid}/apps/{app}/rollback", Handler: (*Server).handleRollback},
	{Pattern: "POST /a/{sqid}/apps/{app}/production", Handler: (*Server).handleProduction},
	{Pattern: "POST /a/{sqid}/apps/{app}/fasttrack", Handler: (*Server).handleFastTrack},
	// The pending-change doors (pendinghandlers.go, release pipelines v2 §4):
	// confirm is member-gated with the passkey step-up LAST, reject is the
	// proposer's or an owner's and deliberately carries no step-up — refusing
	// authority is not exercising it.
	{Pattern: "POST /a/{sqid}/apps/{app}/pending/{id}/confirm", Handler: (*Server).handlePendingConfirm},
	{Pattern: "POST /a/{sqid}/apps/{app}/pending/{id}/reject", Handler: (*Server).handlePendingReject},
	{Pattern: "POST /a/{sqid}/apps/{app}/canary", Handler: (*Server).handleNewCanary},
	{Pattern: "POST /a/{sqid}/apps/{app}/canary/retire", Handler: (*Server).handleRetireCanary},
	// The app Settings writes (appsettings.go): owner-only, and delete/move
	// behind passkey step-up besides.
	{Pattern: "POST /a/{sqid}/apps/{app}/place", Handler: (*Server).handleAppPlace},
	// The password-gate form (appsettings.go's handleAppGate): member-gated,
	// unlike the owner-only writes above it.
	{Pattern: "POST /a/{sqid}/apps/{app}/gate", Handler: (*Server).handleAppGate},
	// The sign-in gate form (signin_set_doors.go): on is any member's, off
	// an owner's behind a fresh passkey.
	{Pattern: "POST /a/{sqid}/apps/{app}/signin-gate", Handler: (*Server).handleAppSigninGate},
	// The rate-limit form beside it (handleAppRateLimit): member-gated too.
	{Pattern: "POST /a/{sqid}/apps/{app}/ratelimit", Handler: (*Server).handleAppRateLimit},
	// The Deploys card's form (appswap.go): member-gated, like the gate.
	{Pattern: "POST /a/{sqid}/apps/{app}/swap", Handler: (*Server).handleAppSwap},
	// The app's icon (appicon.go): its form in Settings and the picture, both
	// any member's.
	{Pattern: "POST /a/{sqid}/apps/{app}/icon", Handler: (*Server).handleAppIconSet},
	{Pattern: "GET /a/{sqid}/apps/{app}/icon/{hash}", Handler: (*Server).handleAppIcon},
	{Pattern: "POST /a/{sqid}/apps/{app}/rename", Handler: (*Server).handleAppRename},
	{Pattern: "POST /a/{sqid}/apps/{app}/region", Handler: (*Server).handleAppRegionSet},
	{Pattern: "POST /a/{sqid}/apps/{app}/keep", Handler: (*Server).handleAppKeep},
	// The app list's star (any member, the viewer's own) and Extend form
	// (owners) (applist.go).
	{Pattern: "POST /a/{sqid}/apps/{app}/star", Off: offAllow, Handler: (*Server).handleAppStar},
	{Pattern: "POST /a/{sqid}/apps/{app}/extend", Handler: (*Server).handleAppExtend},
	// The Getting started card's preferences (any member, the viewer's own)
	// (gettingstarted_handlers.go).
	{Pattern: "POST /a/{sqid}/getting-started/hide", Off: offAllow, Handler: (*Server).handleGettingStartedHide},
	{Pattern: "POST /a/{sqid}/getting-started/show", Off: offAllow, Handler: (*Server).handleGettingStartedShow},
	{Pattern: "POST /a/{sqid}/getting-started/skip", Off: offAllow, Handler: (*Server).handleGettingStartedSkip},
	{Pattern: "POST /a/{sqid}/getting-started/done", Off: offAllow, Handler: (*Server).handleGettingStartedDone},
	{Pattern: "POST /a/{sqid}/apps/{app}/delete", Handler: (*Server).handleAppDelete},
	{Pattern: "POST /a/{sqid}/apps/{app}/move", Handler: (*Server).handleAppMoveAccount},
	// The control-plane flag's two directions, both browser-only and both
	// owner-only. Clearing is passkey-gated, setting is not — the asymmetry
	// is spec §6's, and there is deliberately no API sibling for either
	// (controlplane.go).
	{Pattern: "POST /a/{sqid}/apps/{app}/control-plane/clear", Handler: (*Server).handleAppControlPlaneClear},
	{Pattern: "POST /a/{sqid}/apps/{app}/control-plane/set", Handler: (*Server).handleAppControlPlaneSet},
	// Plan 1's app-scoped buy routes, kept for open pages, stale forms and
	// Checkouts prepared before buying moved to the account: they only
	// redirect there (appdomainbuy.go), checking membership and a
	// purchase's account, never that the app still exists. The two posts
	// (CSRF checked) start nothing. Not registered on a host-claim console,
	// where buying is off.
	{Pattern: "GET /a/{sqid}/apps/{app}/domains/buy", Gate: gateNoHostClaim, Handler: (*Server).handleAppDomainBuyRedirect},
	{Pattern: "POST /a/{sqid}/apps/{app}/domains/check", Off: offAllow, Gate: gateNoHostClaim, Handler: (*Server).handleAppDomainBuyRedirect},
	{Pattern: "POST /a/{sqid}/apps/{app}/domains/buy", Off: offAllow, Gate: gateNoHostClaim, Handler: (*Server).handleAppDomainBuyRedirect},
	{Pattern: "GET /a/{sqid}/apps/{app}/domains/purchases/{id}", Gate: gateNoHostClaim, Handler: (*Server).handleAppDomainPurchaseRedirect},
	{Pattern: "GET /a/{sqid}/apps/{app}/domains/purchases/{id}/status", Gate: gateNoHostClaim, Handler: (*Server).handleAppDomainPurchaseRedirect},
	// Custom domain attach/detach (appdomains.go, #82): owner-only, no
	// passkey step-up (spec §6) — detach's guard is the typed-host confirm.
	{Pattern: "POST /a/{sqid}/apps/{app}/domains/attach", Handler: (*Server).handleAppDomainAttach},
	{Pattern: "POST /a/{sqid}/apps/{app}/domains/detach", Handler: (*Server).handleAppDomainDetach},
	// Pointing a bought domain at an app (domainpoint.go): the attach door's
	// gate plus domainBuyReady, so not registered where buying is off.
	{Pattern: "POST /a/{sqid}/apps/{app}/domains/point", Gate: gateNoHostClaim, Handler: (*Server).handleAppDomainPoint},

	// Customer fleets (Task 9): the owner's own remote boxes and what's
	// placed on them — member-readable, owner-gated for rotate/detach
	// (fleets.go).
	{Pattern: "GET /a/{sqid}/fleets/{fleet}", Handler: (*Server).handleFleetPage},
	{Pattern: "POST /a/{sqid}/fleets/{fleet}/rotate", Handler: (*Server).handleFleetRotateBoxPage},
	{Pattern: "POST /a/{sqid}/fleets/{fleet}/detach", Handler: (*Server).handleFleetDetachBoxPage},
	{Pattern: "POST /a/{sqid}/fleets/{fleet}/tags", Handler: (*Server).handleFleetTagBoxPage},
	{Pattern: "POST /a/{sqid}/fleets/{fleet}/place", Handler: (*Server).handleFleetPlacePage},
	// Linked deployments (accountlinks.go): the Fleet tab card's Unlink,
	// owner-gated with CSRF like a fleet box's detach.
	{Pattern: "POST /a/{sqid}/links/{id}/unlink", Off: offAllow, Handler: (*Server).handleLinkUnlinkPage},
	// The object store's destroy door (appsettings.go, issue #55): the account
	// owner, the bucket name typed out, and a passkey. It is the only console
	// route that destroys a customer's objects outside the app trash, and
	// unlike the trash there is no cooloff behind it.
	{Pattern: "POST /a/{sqid}/apps/{app}/store/destroy", Handler: (*Server).handleStoreDestroy},
	{Pattern: "POST /a/{sqid}/invite", Handler: (*Server).handleInvite},
	{Pattern: "POST /a/{sqid}/invite/revoke", Off: offAllow, Handler: (*Server).handleRevokeInvite},
	// Owner-only account administration, every one of them behind passkey
	// step-up as well as ownership and CSRF (ownership.go, spec §7a).
	{Pattern: "POST /a/{sqid}/members/remove", Handler: (*Server).handleRemoveMember},
	{Pattern: "POST /a/{sqid}/members/transfer", Handler: (*Server).handleTransferOwnership},
	{Pattern: "POST /a/{sqid}/members/role", Handler: (*Server).handleMemberRole},
	{Pattern: "POST /a/{sqid}/delete", Handler: (*Server).handleDeleteAccount},
	// The service-credential pane's writes (svcpage.go, issue #220):
	// owner-only, and create/rotate behind passkey step-up besides. Revoke
	// deliberately is NOT — it is the emergency control, and it must not sit
	// behind a round trip that fails closed. See svcpage.go's doc comment.
	{Pattern: "POST /a/{sqid}/services/new", Handler: (*Server).handleServiceCreatePage},
	{Pattern: "POST /a/{sqid}/services/rotate", Handler: (*Server).handleServiceRotatePage},
	{Pattern: "POST /a/{sqid}/services/revoke", Off: offAllow, Handler: (*Server).handleServiceRevokePage},
	{Pattern: "GET /a/{sqid}/trash", Handler: (*Server).handleTrash},
	{Pattern: "POST /a/{sqid}/trash/restore", Handler: (*Server).handleRestoreApp},
	{Pattern: "POST /a/{sqid}/trash/delete", Handler: (*Server).handlePurgeApp},
	// GET only shows the invitation; joining is the POST its button sends
	// (discussion #219, item 4).
	{Pattern: "GET /invite/{token}", Handler: (*Server).handleInvitePage},
	{Pattern: "POST /invite/{token}", Off: offOwn, Handler: (*Server).handleAcceptInvite},
	{Pattern: "GET /accounts", Handler: (*Server).handleAccountsIndex},
	{Pattern: "GET /accounts/new", Handler: (*Server).handleNewAccountForm},
	// The upgrade entry the public pricing page links to (billingpage.go,
	// plans 6b Call 1): signed out, the front door with next; signed in,
	// the billing page of the account the viewer owns. 404 with billing off.
	{Pattern: "GET /upgrade", Handler: (*Server).handleUpgrade},
	{Pattern: "POST /accounts/new", Off: offAllow, Handler: (*Server).handleNewAccount},
	// The pre-accounts URLs, kept as redirects so old links and bookmarks
	// still land somewhere sensible rather than 404ing.
	{Pattern: "GET /apps", Handler: (*Server).handleLegacyApps},
	{Pattern: "GET /apps/{app}", Handler: (*Server).handleLegacyApp},
	// "ok <build>" — the build comes from THIS PROCESS (ldflags, at link
	// time), which is the whole point: X-Carlos-Version is stamped by the
	// edge from the route row, so it reports the version adoption INTENDED
	// from the moment the symlink moves, whether or not anything restarted.
	// `carlos deploy` polls this instead for any app declaring a build probe.
	//
	// "ok" stays the first token: internal/vet and the edge health probe read
	// this endpoint and check status, not body, but keeping the prefix means
	// a human or a script eyeballing it sees what it always saw.
	{Pattern: "GET /healthz", Build: func(s *Server) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprintln(w, "ok", version.Build)
		}
	}},
	// SES event ingest (sesevents.go, tenant-email spec §9): UNAUTHENTICATED,
	// like healthz above — SNS is not a signed-in member, so there is no
	// session, no CSRF and no owner check ahead of it. Its whole security
	// model lives inside handleSESEvents: a TopicArn allowlist, a
	// label-aware SigningCertURL host check, and a verified signature,
	// all run before any field of the message is trusted.
	{Pattern: "POST /api/ses/events", Off: offAllow, Handler: (*Server).handleSESEvents},
	// The same ingest behind a secret path (Config.SESEventsToken): when
	// one is set, it is the only door that reads anything.
	{Pattern: "POST /api/ses/events/{token}", Off: offAllow, Handler: (*Server).handleSESEventsWithToken},
	{Pattern: "POST /api/fleet/enrol", Off: offAllow, Handler: (*Server).handleManagedEnrol},
	// The seed door (managedseed.go): the same public, token-bound shape as
	// enrolment, read-only, and it never consumes the token.
	{Pattern: "POST /api/fleet/enrol/seed", Off: offAllow, Handler: (*Server).handleManagedSeed},
	// The managed key door (managedfleetkey.go): a managed box's tunnel
	// token registers its fleet's first secrets key, and nothing more.
	{Pattern: "POST /api/fleet/managed/secrets-key", Off: offAllow, Handler: (*Server).handleManagedFleetKey},
	// The box door of interactive sessions (apiinteractivebox.go, rootfs
	// apps spec §5.10): no console principal either. The box that owns a
	// session's instance proves itself with the session's own token from
	// its grant and, on a fleet, its fleet identity; every refusal is the
	// same 404. lifetimesExempt names its prefix (interactive.
	// AttachPathPrefix, the path every grant's Attach URL carries): it
	// touches no record.
	{Pattern: "GET /api/box/interactive/{id}", Handler: (*Server).handleBoxInteractive},
	// The run door (apirunsbox.go, rootfs apps Plan 6 Task 16): a fleet
	// box carries one run over it, and the console makes the run's bucket
	// writes. The box door's gate: the run's own token from its grant and
	// the fleet identity; every refusal is the same 404. lifetimesExempt
	// names its prefix (interactive.RunAttachPathPrefix): the connection
	// holds no unit, and each record write is a step of its own.
	{Pattern: "GET /api/box/runs/{id}", Handler: (*Server).handleBoxRun},
	// Billing webhook (billingwebhook.go, plans 6a): UNAUTHENTICATED for
	// the same reason; the provider's signature is checked before anything
	// in the body is used, and the body only names what to re-read. Always
	// registered: with billing off it answers 404.
	{Pattern: "POST /billing/webhook", Off: offAllow, Handler: (*Server).handleBillingWebhook},

	// The CLI-identity surface and the CLI API (authcli.go).
	//
	// The /auth/cli/ family and GET /settings below stay plain, deliberately:
	// they are the OTHER half of default-deny. Every one of them that reads a
	// bearer at all gates on cliUser, which answers only for a person, so a
	// service credential meets there exactly the 401 a fabricated token meets.
	// Pinned by TestAuthCLIFamilyResolvesOnlyPersons.
	//
	// Every /api/cli/ door is a cli kind and names its roles. Pinned by
	// TestEveryCLIDoorNamesItsRoles.
	{Pattern: "POST /api/fleet/replicas/{account}/{app}/{host}/coordinator", Off: offAllow, Handler: (*Server).handleReplicaCoordinator},
	{Pattern: "POST /api/fleet/replicas/{account}/{app}/{host}/release", Off: offAllow, Handler: (*Server).handleReplicaRelease},
	{Pattern: "POST /api/fleet/replicas/{account}/{app}/{host}/deploy", Off: offAllow, Handler: (*Server).handleReplicaDeploy},
	// The fleet seeds door (apifleetseeds.go, fleet seeded create design
	// §3.5): a customer-fleet box reports its file seed's placement,
	// failure and rollback, authenticated as the replica doors are. Every
	// refusal of the caller is the same 404.
	{Pattern: "POST /api/fleet/seeds/{account}/{app}/{host}/placed", Off: offAllow, Handler: (*Server).handleFleetSeedPlaced},
	{Pattern: "POST /api/fleet/seeds/{account}/{app}/{host}/failed", Off: offAllow, Handler: (*Server).handleFleetSeedFailed},
	{Pattern: "POST /api/fleet/seeds/{account}/{app}/{host}/rolledback", Off: offAllow, Handler: (*Server).handleFleetSeedRolledBack},
	{Pattern: "POST /auth/cli/start", Off: offAllow, Handler: (*Server).handleCLIStart},
	{Pattern: "POST /auth/cli/poll", Off: offAllow, Handler: (*Server).handleCLIPoll},
	{Pattern: "GET /auth/cli", Handler: (*Server).handleCLIApprovePage},
	{Pattern: "POST /auth/cli/approve", Off: offAllow, Handler: (*Server).handleCLIApprove},
	// The approve page of the interactive passkey gate (sessionapprove.go,
	// spec §7.4): the browser half of a session or settings approval the
	// CLI asks for. Plain doors, like the device page above: a session, CSRF
	// on the POST, who-sees-what, then a step-up attempt bound to the row.
	// Not on a host-claim console, which refuses interactive sessions and
	// their settings, so holds no approval to decide.
	{Pattern: "GET /sessions/approve", Gate: gateNoHostClaim, Handler: (*Server).handleSessionApprovePage},
	{Pattern: "POST /sessions/approve", Off: offOwn, Gate: gateNoHostClaim, Handler: (*Server).handleSessionApprove},
	{Pattern: "GET /settings", Handler: (*Server).handleCLITokens},
	{Pattern: "GET /auth/cli/tokens", Build: func(s *Server) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/settings", http.StatusSeeOther)
		}
	}},
	{Pattern: "POST /auth/cli/tokens/revoke", Off: offAllow, Handler: (*Server).handleCLITokenRevoke},
	{Pattern: "GET /auth/cli/whoami", Handler: (*Server).handleCLIWhoami},
	{Pattern: "POST /auth/cli/revoke", Off: offAllow, Handler: (*Server).handleCLIRevoke},
	{Pattern: "POST /auth/cli/accounts", Off: offAllow, Handler: (*Server).handleCLINewAccount},
	// A linked deployment's doors (apilinks.go, linked deployments spec
	// §5.2, §5.3, §6.1): the link credential's whole reach. linkRoute is
	// their one gate and their one resolver.
	{Pattern: "GET /api/link", Kind: kindLink, Handler: (*Server).handleLinkGet},
	{Pattern: "DELETE /api/link", Off: offAllow, Kind: kindLink, Handler: (*Server).handleLinkUnlink},
	{Pattern: "POST /api/link/publications", Off: offOwn, Kind: kindLink, Handler: (*Server).handleLinkPublish},
	{Pattern: "DELETE /api/link/publications/{app}", Off: offAllow, Kind: kindLink, Handler: (*Server).handleLinkUnpublish},
	{Pattern: "POST /api/link/rotate", Off: offOwn, Kind: kindLink, Handler: (*Server).handleLinkRotate},
	// The CLI's read-only API (apicli.go) — deliberately a different prefix
	// (/api/cli/) from the identity routes above (/auth/cli/), which must not
	// move now that CLIs depend on them.
	{Pattern: "GET /api/cli/apps", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Publish, svcrole.Deploy, svcrole.Instance, svcrole.Operate), Handler: (*Server).handleAPIApps},
	// The fleet-wide live tenancy read (discussion #11). An EMPTY role set:
	// no service credential of any role reaches it, because the answer names
	// every account's instances on every box, and that is an operator's view
	// rather than any workload's. The operator check itself is inside the
	// handler, since cliRoute's role set can only narrow SERVICE principals
	// and a person always passes through it.
	{Pattern: "GET /api/cli/status/instances", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIStatusInstances},
	// Host loss inspection and submission are person-only and repeat the
	// fleet-operator check in their handlers. Until the follow-on integration supplies the
	// ActorDirectory both routes stop at the same inert refusal.
	{Pattern: "POST /api/cli/ops/hosts/{host}/resolve/inspect", Off: offAllow, Kind: kindCLI, Gate: gateHostClaim, Allow: svcrole.Set{}, Handler: (*Server).handleAPIHostResolveInspect},
	{Pattern: "POST /api/cli/ops/hosts/{host}/resolve", Off: offAllow, Kind: kindCLI, Gate: gateHostClaim, Allow: svcrole.Set{}, Handler: (*Server).handleAPIHostResolve},
	// Box and group roles (region HA spec 2 §7, apiboxroles.go):
	// operator-only, and registered only with CARLOS_REGION_HA on too,
	// so with it off they answer as any unknown route, as on main.
	{Pattern: "POST /api/cli/system/boxes/{box}/role", Off: offAllow, Kind: kindCLI, Gate: gateRegionHA, Allow: svcrole.Set{}, Handler: (*Server).handleAPISystemBoxRole},
	{Pattern: "POST /api/cli/system/groups/{region}/role", Off: offAllow, Kind: kindCLI, Gate: gateRegionHA, Allow: svcrole.Set{}, Handler: (*Server).handleAPISystemGroupRole},
	// carlos status --layout (plan 4, task 5): which layout each instance is
	// on, box by box. Same posture as the door above — an empty role set, the
	// operator check inside the handler.
	{Pattern: "GET /api/cli/status/layout", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIStatusLayout},
	// The literal `new` mirrors the browser door (/a/{sqid}/apps/new); no
	// bare POST .../{app} route exists to collide with, and the mux prefers
	// the literal if one ever does.
	{Pattern: "POST /api/cli/apps/{account}/new", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Publish), Handler: (*Server).handleAPICreateApp},
	// Temporary apps (temporary static sites spec §3). A separate route, not a
	// field on /new: /new's decoder accepts unknown fields, so an older
	// console would take "temporary" silently and create a permanent app. An
	// older console answers this route 404 and the CLI stops there.
	{Pattern: "POST /api/cli/apps/{account}/new-temporary", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Publish), Handler: (*Server).handleAPICreateTemporaryApp},
	{Pattern: "GET /api/cli/apps/{account}/list", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Publish), Handler: (*Server).handleAPIAppList},
	{Pattern: "POST /api/cli/apps/{account}/{app}/ttl", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Publish), Handler: (*Server).handleAPIAppTTL},
	{Pattern: "POST /api/cli/apps/{account}/{app}/keep", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Publish), Handler: (*Server).handleAPIAppKeep},
	// The app's region, the default for its NEW instances (appregionset.go).
	// A person only: an account owner or a deployment operator may change
	// it, so no service role reaches either door.
	{Pattern: "GET /api/cli/apps/{account}/{app}/source", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIAppSource},
	{Pattern: "GET /api/cli/apps/{account}/{app}/region", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIAppRegionGet},
	{Pattern: "PUT /api/cli/apps/{account}/{app}/region", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIAppRegionSet},
	{Pattern: "GET /api/cli/apps/{account}/{app}/channels", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Publish, svcrole.Deploy), Handler: (*Server).handleAPIChannels},
	{Pattern: "POST /api/cli/apps/{account}/{app}/promote", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Publish, svcrole.Deploy), Handler: (*Server).handleAPIPromote},
	{Pattern: "POST /api/cli/apps/{account}/{app}/rollback", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Publish, svcrole.Deploy), Handler: (*Server).handleAPIRollback},
	// `carlos channels resign` (#253, spec §4.6): a person confirms the
	// manifest digests the console then signs into the channel's pointer, so
	// no credential reaches it.
	{Pattern: "POST /api/cli/apps/{account}/{app}/channels/resign", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIChannelResign},
	// `carlos canary retire` (#1634): the browser's Retire over the CLI. A
	// person's act, like resign: closed to every service credential.
	{Pattern: "POST /api/cli/apps/{account}/{app}/canary/retire", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIRetireCanary},
	// `carlos releases authorize` (settings spec §4.1): GET shows a build's
	// digests, POST signs a promotion record for the digest a person
	// confirmed. A credential the app holds never vouches for a build.
	{Pattern: "GET /api/cli/apps/{account}/{app}/releases/{version}/authorize", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIAuthorize},
	{Pattern: "POST /api/cli/apps/{account}/{app}/releases/{version}/authorize", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIAuthorize},
	// `carlos releases authorize --all` (#1684): GET lists the promotion
	// records a pre-v0.44.2 console signed under a grant naming no account,
	// POST re-signs those under the account's own deploy credentials with
	// the root key. Operator-only and person-only, as authorize. No route
	// ends at releases/{version}, so the literal "unbound" shadows none.
	{Pattern: "GET /api/cli/apps/{account}/{app}/releases/unbound", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIUnboundRecords},
	{Pattern: "POST /api/cli/apps/{account}/{app}/releases/unbound", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIUnboundRecords},
	{Pattern: "POST /api/cli/apps/{account}/{app}/releases", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Publish, svcrole.Deploy), Handler: (*Server).handleAPIShip},
	// `carlos restart` (issue #113): a member's "cycle this app's processes"
	// with no version and no config to push — the same write-door class as
	// promote and rollback, and the only one whose subject is a running
	// process rather than a pointer.
	{Pattern: "POST /api/cli/apps/{account}/{app}/restart", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Operate), Handler: (*Server).handleAPIRestart},
	// The NARROWED form (discussion #16): one route, or everything reading one
	// config environment, plus the dry run that shows the set first. A
	// SEPARATE path rather than a body on the door above, and deliberately so:
	// that one reads no body, so a console predating this would answer a
	// narrowed request by cycling the whole app. Here it answers 404 and the
	// CLI says why. Same role — the subject is still a running process.
	{Pattern: "POST /api/cli/apps/{account}/{app}/restart/scope", Kind: kindCLIScoped, Allow: svcrole.Allow(svcrole.Operate), Target: scopeRestartBody, Handler: (*Server).handleAPIRestartScope},
	// `carlos schedule` (apischedule.go, scheduled-work spec §8): declare
	// recurring work, take it back, and make it fire now. The RESTART class,
	// not the publish one — operating a running app rather than moving a
	// version pointer — so the same Operate role reaches all four. `delete`
	// and `run` are literal segments after the {name} wildcard, so a schedule
	// named "delete" is still just a name; the mux prefers the literal
	// regardless of registration order.
	{Pattern: "GET /api/cli/apps/{account}/{app}/schedules", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Operate), Handler: (*Server).handleAPIScheduleList},
	{Pattern: "POST /api/cli/apps/{account}/{app}/schedules", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Operate), Handler: (*Server).handleAPIScheduleSet},
	{Pattern: "POST /api/cli/apps/{account}/{app}/schedules/{name}/delete", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Operate), Handler: (*Server).handleAPIScheduleRemove},
	{Pattern: "POST /api/cli/apps/{account}/{app}/schedules/{name}/run", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Operate), Handler: (*Server).handleAPIScheduleRun},
	// `carlos releases retention` (issue #136): a member's ambient-prune
	// policy — read, set, clear, preview. Same identity gates as every
	// door here; the safety list in release.PruneEligible is what keeps a
	// policy from ever deleting anything promoted, tagged, or recent.
	{Pattern: "GET /api/cli/apps/{account}/{app}/retention", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Publish), Handler: (*Server).handleAPIRetentionGet},
	{Pattern: "POST /api/cli/apps/{account}/{app}/retention", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Publish), Handler: (*Server).handleAPIRetentionSet},
	// The version-target, tags and releases-list API (apiversion.go,
	// release versioning spec 2026-08-08). GET .../releases coexists with
	// the POST above on the SAME path — a distinct method route, not a
	// collision — for `carlos releases` to read what `carlos ship` writes.
	{Pattern: "GET /api/cli/apps/{account}/{app}/version-target", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Publish, svcrole.Deploy), Handler: (*Server).handleAPIVersionTargetGet},
	{Pattern: "PUT /api/cli/apps/{account}/{app}/version-target", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Publish), Handler: (*Server).handleAPIVersionTargetSet},
	{Pattern: "GET /api/cli/apps/{account}/{app}/tags", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Publish, svcrole.Deploy), Handler: (*Server).handleAPITagsList},
	{Pattern: "GET /api/cli/apps/{account}/{app}/tags/{version}", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Publish, svcrole.Deploy), Handler: (*Server).handleAPITagGet},
	{Pattern: "GET /api/cli/apps/{account}/{app}/releases", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Publish, svcrole.Deploy), Handler: (*Server).handleAPIReleasesList},
	// #1389 item 1 (.superpowers/sdd/2026-11-25-1389/DESIGN.md): one
	// release's stored manifest and the artifacts it names, read by
	// `carlos releases pull` to copy a release to another console. Release
	// metadata and bytes, reached by whoever reaches the list above.
	{Pattern: "GET /api/cli/apps/{account}/{app}/releases/{version}/manifest", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Publish, svcrole.Deploy), Handler: (*Server).handleAPIReleaseManifest},
	{Pattern: "GET /api/cli/apps/{account}/{app}/releases/{version}/artifacts/{file}", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Publish, svcrole.Deploy), Handler: (*Server).handleAPIReleaseArtifact},
	// The pipeline API (apipipeline.go, release pipelines v2). GET is
	// release metadata like channels/releases above — Publish reaches it.
	// PUT rewrites the policy governing every promotion into every channel
	// (bake, passkey, approval quorum), account authority in the same
	// register as ledgers and store grants below — Admin-only for a
	// SERVICE credential. svcrole.Allow() alone would be the WRONG way to
	// say that: the empty Set is fully closed, Admin included
	// (TestEmptySetPermitsNothingIncludingAdmin, internal/svcrole) — the
	// same zero value svcrole.Set{} spells for the person-only doors
	// below. Naming Admin explicitly is what actually opens the door to an
	// admin-role service and closes it to every other role, exactly like
	// the ledgers and store families.
	{Pattern: "GET /api/cli/apps/{account}/{app}/pipeline", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Publish, svcrole.Deploy), Handler: (*Server).handleAPIPipelineGet},
	{Pattern: "PUT /api/cli/apps/{account}/{app}/pipeline", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Admin), Handler: (*Server).handleAPIPipelinePut},
	// What the app is waiting on: the proposals a gated promote, fast-track
	// or policy edit turned into (pendinghandlers.go). Read-only, and Publish
	// like channels and releases — a proposal names no secret, and the CLI
	// needs to see one precisely because it can never confirm one itself
	// (spec §4: confirming takes a passkey, in the console).
	{Pattern: "GET /api/cli/apps/{account}/{app}/pending", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Publish, svcrole.Deploy), Handler: (*Server).handleAPIPending},
	// Trash and restore (apicli.go). Delete resolves through the LIVE-apps
	// door and restore through the trashed-apps one, so each verb answers
	// only for an app in the state it can act on — and both give a stranger
	// the same 404.
	{Pattern: "POST /api/cli/apps/{account}/{app}/delete", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Publish), Handler: (*Server).handleAPITrashApp},
	{Pattern: "POST /api/cli/apps/{account}/{app}/restore", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Publish), Handler: (*Server).handleAPIRestoreApp},
	// The ledger API (apiledger.go) — the only write path to ledgers/ from
	// outside a box. The literal `publish` segment is kept adjacent to the
	// {ledger} wildcards for readability; the mux prefers it regardless of
	// registration order.
	{Pattern: "GET /api/cli/apps/{account}/{app}/ledgers", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Admin), Handler: (*Server).handleAPILedgerList},
	{Pattern: "POST /api/cli/apps/{account}/{app}/ledgers/publish", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Admin), Handler: (*Server).handleAPILedgerPublish},
	{Pattern: "GET /api/cli/apps/{account}/{app}/ledgers/{ledger}/head", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Admin), Handler: (*Server).handleAPILedgerHead},
	{Pattern: "POST /api/cli/apps/{account}/{app}/ledgers/{ledger}/append", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Admin), Handler: (*Server).handleAPILedgerAppend},
	{Pattern: "POST /api/cli/apps/{account}/{app}/ledgers/{ledger}/blobs", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Admin), Handler: (*Server).handleAPILedgerBlob},
	// The instance provisioning API (apiinstances.go) — the only door onto
	// instances/ and domains/ from outside a box. It was once the only
	// family a non-person could speak to; since the role gate landed that is
	// a property of each door's Allow set, not of this block. `instance-token` is a literal segment beside the
	// {host} wildcards; the mux prefers a literal regardless of
	// registration order, and it deliberately sits under a DIFFERENT
	// prefix from instances/{host} so a host can never be mistaken for the
	// mint verb.
	// `instances-manifest` is the member-facing half of `carlos instances
	// enable` (issue #66): a literal sibling of instances/, never under it,
	// so a host named "instances-manifest" could still never reach it.
	//
	// The zero Set, for the same escalation cut the mint door takes. This
	// door writes the MANIFEST — standing policy about which domain, pool,
	// regions and channel the app may ever be brought up on — and a
	// credential the app itself holds must not be able to rewrite the
	// bounds it runs inside. It takes no authority away: handleAPIInstanceEnable
	// has always gated on apiAccountApp, which could not see a non-person at
	// all, so no app token has ever reached it. The registration is where
	// that is now said, because a registration reading "instance may pass"
	// while the handler refuses is a registration that lies. As at the mint
	// door, the ANSWER a credential gets here moves from 401 to 403.
	{Pattern: "PUT /api/cli/apps/{account}/{app}/instances-manifest", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIInstanceEnable},
	// Publish reads the records of an app it already deploys and manages
	// hostnames for: `carlos deploy` lists them before anything else
	// (platform accounts spec §6.3).
	{Pattern: "GET /api/cli/apps/{account}/{app}/instances", Kind: kindCLIScoped, Allow: svcrole.Allow(svcrole.Instance, svcrole.Deploy, svcrole.Publish), Target: scopeList, Handler: (*Server).handleAPIInstanceList},
	// A static app's first host for a Publish credential (apiplatformhost.go,
	// platform accounts spec §6.3): the host `carlos deploy --kind static`
	// mints for a person through the manifest door above, which stays shut
	// to every role. Narrow: the caller names a channel and a message, and
	// the door writes nothing itself; the create handler below does every
	// write, after its own refusals.
	{Pattern: "POST /api/cli/apps/{account}/{app}/platform-host", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Publish), Handler: (*Server).handleAPIPlatformHost},
	// The armed-regions answer for consumer pickers (issue #346) — the
	// same gate and role as the list beside it; see handleAPIRegions.
	{Pattern: "GET /api/cli/apps/{account}/{app}/regions", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Instance, svcrole.Deploy), Handler: (*Server).handleAPIRegions},
	// The per-caller region guess (nearest-region spec §9.4): POST, so the
	// hints never ride a URL a redirect could echo.
	{Pattern: "POST /api/cli/apps/{account}/{app}/regions/guess", Off: offAllow, Kind: kindCLI, Allow: svcrole.Allow(svcrole.Instance), Handler: (*Server).handleAPIRegionGuess},
	// Moving a route between channels (channelmove.go). The zero Set, for
	// the manifest door's reason: this decides what a route SERVES, and a
	// credential the app itself holds must not be able to walk its own route
	// onto a channel whose rules it never met. Widening it later is easy;
	// narrowing an authority already granted is not.
	{Pattern: "POST /api/cli/apps/{account}/{app}/instances/{host}/channel", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIInstanceChannel},
	// Update settings (instance update settings spec §5.1). Person-only until
	// #155 step 6 adds an instance-bound credential: svcrole.Instance is
	// app-wide, so it would let one instance's code set a sibling's pin.
	{Pattern: "GET /api/cli/apps/{account}/{app}/instances/{host}/updates", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIUpdatesGet},
	{Pattern: "PUT /api/cli/apps/{account}/{app}/instances/{host}/updates", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIUpdatesPut},
	// "Update now" asks root for the newest build the settings allow; the
	// same people-only gate, and fast_track only for an account owner.
	{Pattern: "POST /api/cli/apps/{account}/{app}/instances/{host}/updates/install", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIUpdatesInstall},
	// The app's instance update policy (spec §3.2) lives on the instances
	// manifest, so it is closed for the manifest door's reason: a credential
	// the app holds must not rewrite the bounds its instances run inside.
	{Pattern: "PUT /api/cli/apps/{account}/{app}/updates", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIUpdatesPolicy},
	// The logs read (`carlos logs`, apilogs.go) — same gate, same 404
	// discipline, and an app token may read its own app's logs.
	{Pattern: "GET /api/cli/apps/{account}/{app}/logs", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Instance, svcrole.Operate), Handler: (*Server).handleAPILogs},
	// The edge reference code read (apiedgeref.go): what the owner asks when
	// a visitor reads out the code from a block page. It reads the app's own
	// edge records, so it takes the logs door's gate and roles.
	{Pattern: "GET /api/cli/apps/{account}/{app}/edge-refs/{code}", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Instance, svcrole.Operate), Handler: (*Server).handleAPIEdgeRef},
	// The errors read (`carlos errors`, apierrors.go) — the logs door's twin,
	// over the same window from the other end: the same gate, the same roles,
	// and an app token may read its own app's errors for the same reason it
	// may read its own logs.
	{Pattern: "GET /api/cli/apps/{account}/{app}/errors", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Instance, svcrole.Operate), Handler: (*Server).handleAPIErrors},
	{Pattern: "GET /api/cli/apps/{account}/{app}/availability", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Instance, svcrole.Operate), Handler: (*Server).handleAPIAvailability},
	// The analytics read (`carlos analytics`, apianalytics.go) — the third of
	// the same family, on the same footing: an app token that may read every
	// line of its own logs is not learning anything new from a count of its
	// own page views. The SETTING that decides whether those counts exist is
	// the telemetry PUT below, and that stays Operate-only.
	{Pattern: "GET /api/cli/apps/{account}/{app}/analytics", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Instance, svcrole.Operate), Handler: (*Server).handleAPIAnalytics},
	// The platform's GeoIP answer for an arbitrary address (geoip spec
	// §11.1): the same holders as the analytics read.
	{Pattern: "GET /api/cli/apps/{account}/{app}/geo", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Instance, svcrole.Operate), Handler: (*Server).handleAPIGeo},
	// The usage read (`carlos usage`, apiusage.go; instance usage design
	// §8, §9): registered only while CONSOLE_INSTANCE_USAGE is on. The
	// analytics read's holders plus Usage, through Exactly because Usage is
	// outside Admin's union: this is the usage role's one door
	// (TestUsageDoorIsTheOnlyUsageDoor).
	{Pattern: "GET /api/cli/apps/{account}/{app}/usage", Kind: kindCLI, Gate: gateInstanceUsage,
		Allow:   svcrole.Exactly(svcrole.Usage, svcrole.Instance, svcrole.Operate, svcrole.Admin),
		Handler: (*Server).handleAPIUsage},
	// The telemetry SETTINGS write, Operate only and deliberately narrower
	// than the read beside it: this decides what counts as an error for the
	// app's owner, and a credential the app itself holds must not be able to
	// widen or narrow what its owner is shown.
	{Pattern: "PUT /api/cli/apps/{account}/{app}/telemetry", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Operate), Handler: (*Server).handleAPITelemetryPut},
	// Its read (`carlos protection` with no flag): the stored settings under
	// the PUT's own gate, since they are the settings that PUT writes.
	{Pattern: "GET /api/cli/apps/{account}/{app}/telemetry", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Operate), Handler: (*Server).handleAPITelemetryGet},
	// The app's edge rules (#1689, apiedgerules.go): the request headers it
	// reserves and the paths it keeps private. On the telemetry PUT's
	// footing: Operate only, owner authority (telemetryGate), and never the
	// app's own token, since the rules guard that app's own traffic.
	{Pattern: "GET /api/cli/apps/{account}/{app}/edge-rules", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Operate), Handler: (*Server).handleAPIEdgeRulesGet},
	{Pattern: "PUT /api/cli/apps/{account}/{app}/edge-rules", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Operate), Handler: (*Server).handleAPIEdgeRulesPut},
	{Pattern: "POST /api/cli/apps/{account}/{app}/instances", Kind: kindCLIScoped, Allow: svcrole.Allow(svcrole.Instance), Target: scopeCreateBody, Handler: (*Server).handleAPIInstanceCreate},
	{Pattern: "GET /api/cli/apps/{account}/{app}/instances/{host}", Kind: kindCLIScoped, Allow: svcrole.Allow(svcrole.Instance), Target: scopeHost, Handler: (*Server).handleAPIInstanceGet},
	// PATCH is the multi-upstream repoint (issue #152): the two fields of a
	// record — its addr set and its probe — that change while the instance
	// keeps serving. Same {host} wildcard, same gate, same byte-identical
	// 404 as its GET and DELETE siblings.
	{Pattern: "PATCH /api/cli/apps/{account}/{app}/instances/{host}", Kind: kindCLIScoped, Allow: svcrole.Allow(svcrole.Instance), Target: scopeHost, Handler: (*Server).handleAPIInstanceUpdate},
	// The edge asset cache's purge and status (design §6, apiassets.go).
	// The purge draws a fresh asset generation for every instance of the
	// app: the deploy loop's and a deploy pipeline's act, beside the ship
	// that declared the folders. The status read is open to every app role:
	// it shows the app's own records and what their homes published.
	{Pattern: "POST /api/cli/apps/{account}/{app}/assets/purge", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Publish, svcrole.Deploy), Handler: (*Server).handleAPIAssetsPurge},
	{Pattern: "GET /api/cli/apps/{account}/{app}/assets", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Publish, svcrole.Deploy, svcrole.Instance, svcrole.Operate), Handler: (*Server).handleAPIAssetsStatus},
	// An app's image keys (edge image resize spec §5, apiimages.go): ensure
	// (mint if none, else converge), rotate and delete. Operate, as the
	// app's other config secrets; a plain cliRoute, so no team credential
	// reaches them.
	{Pattern: "POST /api/cli/apps/{account}/{app}/images/key", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Operate), Handler: (*Server).handleAPIImagesKey},
	{Pattern: "DELETE /api/cli/apps/{account}/{app}/images/key", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Operate), Handler: (*Server).handleAPIImagesKeyDelete},
	{Pattern: "POST /api/cli/apps/{account}/{app}/images/rotate-key", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Operate), Handler: (*Server).handleAPIImagesRotateKey},
	// The deploy watch's gate pass (discussion #164). Instance, because an
	// Instance credential can already clear the gate through the PATCH
	// above, so a pass gives it nothing new. Deploy, because CI runs
	// `carlos deploy` with it, but per host: the handler refuses a host on a
	// channel the credential could not promote to. Publish is deliberately
	// NOT here: a Publish credential cannot always change what a host serves
	// (a passkey or approval rung turns its promote into a proposal), and it
	// cannot list instances, so `carlos deploy` never reaches this with one.
	{Pattern: "POST /api/cli/apps/{account}/{app}/instances/{host}/gate-pass", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Instance, svcrole.Deploy), Handler: (*Server).handleAPIInstanceGatePass},
	// The sign-in gate (signin_set_doors.go): people only, so the zero Set
	// closes both doors to every service credential (spec §22 item 2).
	{Pattern: "PUT /api/cli/apps/{account}/{app}/signin-gate", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPISigninGateSet},
	{Pattern: "DELETE /api/cli/apps/{account}/{app}/signin-gate", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPISigninGateClear},
	// The deploy watch's sign-in pass (signin_watch.go, spec §7): people
	// only, as the gate it opens lets in people only (R6).
	{Pattern: "POST /api/cli/apps/{account}/{app}/instances/{host}/signin-pass", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPISigninPass},
	// The backups door (member backups spec 2026-11-11 §1, #898): what the
	// console knows about one instance's copy, for `carlos instances
	// backups`. Read only, and no data: a member, and the deploy and operate
	// credentials a pipeline or an operator holds (admin by Allow).
	{Pattern: "GET /api/cli/apps/{account}/{app}/instances/{host}/backups", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Deploy, svcrole.Operate), Handler: (*Server).handleAPIInstanceBackups},
	// The residence-move doors (issue #331): requested by the tenant's
	// ROUTER with the app-held instance token (titogo's residence design —
	// never by an instance about itself... which the role system cannot yet
	// express; the Instance role is the same authority the create and
	// delete doors already grant this credential).
	{Pattern: "GET /api/cli/apps/{account}/{app}/instances/{host}/move", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Instance), Handler: (*Server).handleAPIInstanceMoveStatus},
	// The rate-limit read (#358): the settings the PATCH above writes, with
	// the plan ceiling, what the edge applies, and the last day's refusals.
	{Pattern: "GET /api/cli/apps/{account}/{app}/instances/{host}/rate-limit", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Instance), Handler: (*Server).handleAPIInstanceRateLimitGet},
	{Pattern: "POST /api/cli/apps/{account}/{app}/instances/{host}/move", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Instance), Handler: (*Server).handleAPIInstanceMoveRequest},
	{Pattern: "POST /api/cli/apps/{account}/{app}/instances/{host}/move/cut", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Instance), Handler: (*Server).handleAPIInstanceMoveCut},
	{Pattern: "DELETE /api/cli/apps/{account}/{app}/instances/{host}/move", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Instance), Handler: (*Server).handleAPIInstanceMoveAbort},
	// The offline operator move's doors: always registered, operator-only,
	// and refused with MV-O20 on a console with host claims or Phase 1 on.
	{Pattern: "GET /api/cli/apps/{account}/{app}/instances/{host}/move/offline", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Instance), Handler: (*Server).handleAPIInstanceOfflineStatus},
	{Pattern: "POST /api/cli/apps/{account}/{app}/instances/{host}/move/offline", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Instance), Handler: (*Server).handleAPIInstanceOfflineStart},
	{Pattern: "POST /api/cli/apps/{account}/{app}/instances/{host}/move/offline/stage", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Instance), Handler: (*Server).handleAPIInstanceOfflineStage},
	{Pattern: "POST /api/cli/apps/{account}/{app}/instances/{host}/move/offline/seal", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Instance), Build: func(s *Server) http.HandlerFunc { return s.offlineVerbDoor(offlineVerbSeal) }},
	{Pattern: "POST /api/cli/apps/{account}/{app}/instances/{host}/move/offline/flip", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Instance), Build: func(s *Server) http.HandlerFunc { return s.offlineVerbDoor(offlineVerbFlip) }},
	{Pattern: "POST /api/cli/apps/{account}/{app}/instances/{host}/move/offline/open", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Instance), Build: func(s *Server) http.HandlerFunc { return s.offlineVerbDoor(offlineVerbOpen) }},
	{Pattern: "POST /api/cli/apps/{account}/{app}/instances/{host}/move/offline/finish", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Instance), Build: func(s *Server) http.HandlerFunc { return s.offlineVerbDoor(offlineVerbFinish) }},
	{Pattern: "POST /api/cli/apps/{account}/{app}/instances/{host}/move/offline/abort", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Instance), Handler: (*Server).handleAPIInstanceOfflineAbort},
	{Pattern: "POST /api/cli/apps/{account}/{app}/instances/{host}/move/offline/nudge", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Instance), Handler: (*Server).handleAPIInstanceOfflineNudge},
	{Pattern: "DELETE /api/cli/apps/{account}/{app}/instances/{host}", Kind: kindCLIScoped, Allow: svcrole.Allow(svcrole.Instance), Target: scopeHost, Handler: (*Server).handleAPIInstanceDelete},
	// The import door (seeded-instances spec §5): the instance role, like
	// the create door that begins it.
	{Pattern: "PUT /api/cli/apps/{account}/{app}/instances/{host}/import", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Instance), Handler: (*Server).handleAPIImportUpload},
	{Pattern: "POST /api/cli/apps/{account}/{app}/instances/{host}/import/stopped", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Instance), Handler: (*Server).handleAPIImportStopped},
	{Pattern: "POST /api/cli/apps/{account}/{app}/instances/{host}/import/commit", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Instance), Handler: (*Server).handleAPIImportCommit},
	{Pattern: "POST /api/cli/apps/{account}/{app}/instances/{host}/import/abort", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Instance), Handler: (*Server).handleAPIImportAbort},
	// The run doors (service runs spec §1): a person on the member rule, or a
	// run service, and no other role. Exactly, not Allow, so Admin does not
	// join: a credential that may provision instances cannot run commands on
	// them unless it was minted for that.
	{Pattern: "POST /api/cli/apps/{account}/{app}/instances/{host}/runs", Kind: kindCLI, Allow: svcrole.Exactly(svcrole.Run), Handler: (*Server).handleAPIRunCreate},
	{Pattern: "GET /api/cli/apps/{account}/{app}/instances/{host}/runs", Kind: kindCLI, Allow: svcrole.Exactly(svcrole.Run), Handler: (*Server).handleAPIRunKeyLookup},
	{Pattern: "GET /api/cli/apps/{account}/{app}/instances/{host}/runs/{id}", Kind: kindCLI, Allow: svcrole.Exactly(svcrole.Run), Handler: (*Server).handleAPIRunGet},
	{Pattern: "POST /api/cli/apps/{account}/{app}/instances/{host}/runs/{id}/cancel", Kind: kindCLI, Allow: svcrole.Exactly(svcrole.Run), Handler: (*Server).handleAPIRunCancel},
	{Pattern: "POST /api/cli/apps/{account}/{app}/instances/{host}/runs/{id}/expire", Kind: kindCLI, Allow: svcrole.Exactly(svcrole.Run), Handler: (*Server).handleAPIRunExpire},
	{Pattern: "POST /api/cli/apps/{account}/{app}/instances/{host}/runs/{id}/ack", Kind: kindCLI, Allow: svcrole.Exactly(svcrole.Run), Handler: (*Server).handleAPIRunAck},
	// The interactive session door (rootfs apps spec §5.10, apiinteractive.go):
	// a WebSocket for `carlos run -it` and `carlos console`. The ZERO Set: a
	// session is a live shell into production data, so no credential reaches
	// it, the run role included; the handler answers anything but a person
	// with the byte-identical 404.
	// A service credential the gate refuses gets the door's journal line
	// (journalUnplaced, once per caller per minute) beside its 403.
	{Pattern: "GET /api/cli/apps/{account}/{app}/instances/{host}/interactive", Off: offRefuse, Kind: kindCLIJournaled, Allow: svcrole.Set{}, Refused: (*Server).journalUnplaced, Handler: (*Server).handleAPIInteractive},
	// `carlos instances retry <host>` (apiretry.go): the operate family's, as
	// restart is. The {host} wildcard and the 404 are the instance family's.
	{Pattern: "POST /api/cli/apps/{account}/{app}/instances/{host}/retry", Kind: kindCLIScoped, Allow: svcrole.Allow(svcrole.Operate), Target: scopeHost, Handler: (*Server).handleAPIInstanceRetry},
	// The owner's first label (fleet record labels spec §5, instancelabel.go):
	// ties an unlabelled fleet record to the box serving it now. Owner-gated
	// inside, and closed to every service role, as the fleet doors.
	{Pattern: "POST /api/cli/apps/{account}/{app}/instances/{host}/label", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIInstanceLabel},
	// The `carlos db` replica door (apidb.go; spec 2026-09-02 §6): an
	// instance's replicated LTX files, by coordinate, for a member to
	// restore on their own machine. The zero Set, deliberately: the payload
	// is the whole customer database, and no legitimate credential needs it
	// (an app reads its own database live, and CI has no business pulling
	// production data). admin is refused with the rest.
	{Pattern: "GET /api/cli/apps/{account}/{app}/db/{host}/ltx/{level}", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIDBList},
	{Pattern: "GET /api/cli/apps/{account}/{app}/db/{host}/ltx/{level}/{span}", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIDBGet},
	// The forwarded read (db region forward spec §9.1): people only, the db
	// door's whole gate once, then the read inside the same request.
	{Pattern: "POST /api/cli/apps/{account}/{app}/db/{host}/reads", Off: offAllow, Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIDBRead},
	// The zero Set, deliberately: a credential may never mint a credential,
	// including itself (the one exception and its limits: AGENTS.md, "Rules
	// this repo has paid for"). This is the escalation cut (spec §3). It takes no
	// authority away — handleAPIInstanceToken gates on apiAccountApp, which
	// has never been able to see a non-person at all — it moves the refusal
	// out to the wrapper, where it is structural, and changes the ANSWER a
	// credential gets here from 401 to 403. Pinned by
	// TestNoRoleReachesAMintFleetOrPolicyDoor and TestAdminIsRefusedAtAClosedDoor.
	{Pattern: "POST /api/cli/apps/{account}/{app}/instance-token", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIInstanceToken},
	// Door keys (#175 P7): person-only, the instance-token rule. A door key
	// reaches every instance of the app through every box's edge-local door.
	{Pattern: "GET /api/cli/apps/{account}/{app}/door-keys", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIDoorKeyList},
	{Pattern: "POST /api/cli/apps/{account}/{app}/door-keys", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIDoorKeyMint},
	{Pattern: "POST /api/cli/apps/{account}/{app}/door-keys/{id}/revoke", Off: offAllow, Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIDoorKeyRevoke},
	// The sidecar API (apisidecars.go) — the only door onto sidecars/ from
	// outside a box, sharing the instance family's gate exactly
	// (instanceGate) and, since the role gate landed, its Allow sets too:
	// an app process provisions a sidecar per enrolled member with the
	// CARLOS_INSTANCE_TOKEN it already holds, which is the Instance role.
	//
	// `sidecars-manifest` is the member-facing half of `carlos sidecars
	// enable`: a literal sibling of sidecars/, never under it, so a sidecar
	// named "sidecars-manifest" could still never reach it. It takes the
	// ZERO Set for `instances-manifest`'s reason, and the reason is sharper
	// here: this manifest carries `args` — the argv the platform execs
	// after the release binary — plus the placement the workload is held
	// to. A credential the app holds must not be able to rewrite what its
	// own boxes will exec on its behalf. handleAPISidecarEnable has always
	// gated on apiAccountApp, which cannot see a non-person at all, so this
	// takes no authority away; it moves the refusal out to the registration
	// and the answer from 401 to 403.
	//
	// `wake` is a literal segment UNDER {name}; the mux prefers a literal
	// regardless of registration order, and provision.ValidSidecarName is
	// one DNS label, so no sidecar name can ever be "wake"'s path either.
	{Pattern: "PUT /api/cli/apps/{account}/{app}/sidecars-manifest", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPISidecarEnable},
	{Pattern: "GET /api/cli/apps/{account}/{app}/sidecars", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Instance), Handler: (*Server).handleAPISidecarList},
	{Pattern: "POST /api/cli/apps/{account}/{app}/sidecars", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Instance), Handler: (*Server).handleAPISidecarCreate},
	{Pattern: "GET /api/cli/apps/{account}/{app}/sidecars/{name}", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Instance), Handler: (*Server).handleAPISidecarGet},
	{Pattern: "DELETE /api/cli/apps/{account}/{app}/sidecars/{name}", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Instance), Handler: (*Server).handleAPISidecarDelete},
	// No PATCH: a sidecar has no upstream set to repoint, which is the one
	// thing an instance record's update verb exists for. The family is
	// create-only plus delete.
	{Pattern: "POST /api/cli/apps/{account}/{app}/sidecars/{name}/wake", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Instance), Handler: (*Server).handleAPISidecarWake},
	// The extra-hostname API (apidomains.go, issue #151) — the only door onto
	// domains/ from outside a box, sharing the instance family's gate exactly
	// (instanceGate), so titogo's router attaches its customers' hostnames
	// with the CARLOS_INSTANCE_TOKEN it already holds.
	//
	// Domains carries `Instance` for COMPATIBILITY, not because it belongs
	// there: that router re-attaches every hostname on every reload pass with
	// its CARLOS_INSTANCE_TOKEN, which is a kind='app' row and so holds role
	// instance. Dropping it here 403s that router on the next console deploy.
	// Same for logs, above. Pinned by
	// TestInstanceRoleMatchesTodaysAppTokenReach; spec §5.
	{Pattern: "GET /api/cli/apps/{account}/{app}/domains", Kind: kindCLIScoped, Allow: svcrole.Allow(svcrole.Publish, svcrole.Instance), Target: scopeList, Handler: (*Server).handleAPIDomainList},
	// The per-host read (#299): same roles as the list it narrows — it
	// discloses strictly less (one hostname the caller already owns), so it
	// cannot need a role the list does not.
	{Pattern: "GET /api/cli/apps/{account}/{app}/domains/{host}", Kind: kindCLIScoped, Allow: svcrole.Allow(svcrole.Publish, svcrole.Instance), Target: scopeDomainHost, Handler: (*Server).handleAPIDomainGet},
	// The placements read (#447, apiplacements.go): which boxes serve the
	// claim's target, where, and whether it is ready. The per-host read's
	// roles and team scope exactly; it discloses no more about the claim.
	{Pattern: "GET /api/cli/apps/{account}/{app}/domains/{host}/placements", Kind: kindCLIScoped, Allow: svcrole.Allow(svcrole.Publish, svcrole.Instance), Target: scopeDomainHost, Handler: (*Server).handleAPIDomainPlacementsGet},
	// The placements write (#447, spec §6.2): the only way into regional
	// mode. A person's act and no service role's: it fixes where a name is
	// served in every region and its capabilities for the claim's life, and
	// a team credential (no team set here) cannot reach it either.
	{Pattern: "PUT /api/cli/apps/{account}/{app}/domains/{host}/placements", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIDomainPlacementsPut},
	// Imported certificates (#1429, apidomaincert.go): a platform
	// operator's act on a hostname their account holds, before its DNS
	// moves. A person only: no service role, and no team set. Not on a
	// host-claim console, which cannot detach an alias either: an import
	// is bound to a claim acquisition that console does not manage.
	{Pattern: "PUT /api/cli/apps/{account}/{app}/domains/{host}/cert", Kind: kindCLI, Gate: gateNoHostClaim, Allow: svcrole.Set{}, Handler: (*Server).handleAPIDomainCertImport},
	{Pattern: "DELETE /api/cli/apps/{account}/{app}/domains/{host}/cert", Kind: kindCLI, Gate: gateNoHostClaim, Allow: svcrole.Set{}, Handler: (*Server).handleAPIDomainCertRemove},
	{Pattern: "POST /api/cli/apps/{account}/{app}/domains", Kind: kindCLIScoped, Allow: svcrole.Allow(svcrole.Publish, svcrole.Instance), Target: scopeDomainBody, Handler: (*Server).handleAPIDomainAttach},
	// The account's domains (apidomainbuy.go, Plan 2a): a person who is any
	// member, not gated on buying, since a domain registered elsewhere needs
	// nothing bought. Every door below it is the owner's and not
	// registered on a host-claim console: the saved contacts behind
	// domainContactsAPIGate (no domainBuyReady, as the browser's contact
	// doors), the rest behind domainBuyAPIGate.
	{Pattern: "GET /api/cli/accounts/{account}/domains", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIAccountDomains},
	{Pattern: "GET /api/cli/accounts/{account}/domains/contacts", Kind: kindCLI, Gate: gateNoHostClaim, Allow: svcrole.Set{}, Handler: (*Server).handleAPIDomainContacts},
	{Pattern: "POST /api/cli/accounts/{account}/domains/contacts", Kind: kindCLI, Gate: gateNoHostClaim, Allow: svcrole.Set{}, Handler: (*Server).handleAPIDomainContactAdd},
	{Pattern: "PUT /api/cli/accounts/{account}/domains/contacts/{id}", Kind: kindCLI, Gate: gateNoHostClaim, Allow: svcrole.Set{}, Handler: (*Server).handleAPIDomainContactEdit},
	{Pattern: "DELETE /api/cli/accounts/{account}/domains/contacts/{id}", Kind: kindCLI, Gate: gateNoHostClaim, Allow: svcrole.Set{}, Handler: (*Server).handleAPIDomainContactRemove},
	{Pattern: "POST /api/cli/accounts/{account}/domains/check", Off: offAllow, Kind: kindCLI, Gate: gateNoHostClaim, Allow: svcrole.Set{}, Handler: (*Server).handleAPIDomainCheck},
	{Pattern: "POST /api/cli/accounts/{account}/domains/purchases", Kind: kindCLI, Gate: gateNoHostClaim, Allow: svcrole.Set{}, Handler: (*Server).handleAPIDomainPurchase},
	{Pattern: "GET /api/cli/accounts/{account}/domains/purchases/{id}", Kind: kindCLI, Gate: gateNoHostClaim, Allow: svcrole.Set{}, Handler: (*Server).handleAPIDomainPurchaseStatus},
	// Transfers in (transfers in, Task 10): the check and the start, by
	// name, behind the same gate; a transfer's status is the purchase
	// status door above.
	{Pattern: "POST /api/cli/accounts/{account}/domains/transfers/check", Off: offAllow, Kind: kindCLI, Gate: gateNoHostClaim, Allow: svcrole.Set{}, Handler: (*Server).handleAPIDomainTransferCheck},
	{Pattern: "POST /api/cli/accounts/{account}/domains/transfers", Kind: kindCLI, Gate: gateNoHostClaim, Allow: svcrole.Set{}, Handler: (*Server).handleAPIDomainTransferStart},
	// The point door's CLI twin (domainpoint.go): a person and the owner
	// only, unlike the attach API it sits beside, so no service role.
	{Pattern: "POST /api/cli/apps/{account}/{app}/domains/point", Kind: kindCLI, Gate: gateNoHostClaim, Allow: svcrole.Set{}, Handler: (*Server).handleAPIDomainPoint},
	{Pattern: "DELETE /api/cli/apps/{account}/{app}/domains/{host}", Kind: kindCLIScoped, Allow: svcrole.Allow(svcrole.Publish, svcrole.Instance), Target: scopeDomainHost, Handler: (*Server).handleAPIDomainDetach},
	// The prefix-map publish (path-based routing): replace the WHOLE map of
	// leading path segments a claimed hostname splits its traffic by. The
	// tenant's own platform is the writer and the source of truth — it
	// regenerates the map from its database and republishes it — which is
	// why there is no per-prefix verb and no CLI writer at all.
	//
	// `Publish` AND `Instance`, matching the READ of the same state on
	// handleAPIDomainGet above. An earlier revision made this Publish-only on
	// the reasoning that a flip is deployment-shaped; the objection that
	// carried is internal coherence — as Publish-only, an Instance credential
	// could read a hostname's published prefix map and not write it, and this
	// file's own header names titogo's router, calling the domains family
	// with its CARLOS_INSTANCE_TOKEN, as the caller this door exists for.
	//
	// Widening crosses no tenancy boundary. The door is already owner-gated
	// on account and app (domainsGate) and guarded by
	// refuseServiceControlPlane, so an Instance token can only ever publish
	// its OWN app's map, naming targets the reconcile pass then re-checks
	// against the same account (aliases.go). It is not in
	// TestInstanceRoleMatchesTodaysAppTokenReach's legacy map, because
	// nothing reached it before service principals existed — see
	// exemptFromLegacyPin, where the deliberate grant is recorded. Design
	// spec §7.
	{Pattern: "PUT /api/cli/apps/{account}/{app}/domains/{host}/paths", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Publish, svcrole.Instance), Handler: (*Server).handleAPIDomainPaths},
	// App feature flags (apifeatures.go, #347). The read carries Instance
	// because the app IS the consumer — its router reads its own switches
	// with the CARLOS_INSTANCE_TOKEN, the same credential and the same
	// answer (the domains deployment block) it already uses. The write is
	// Admin only: these are production switches, and the register is
	// `pipeline` PUT's and `apps place`'s, not promote's. An app's own
	// credential must never reach the write — a switch an app could flip
	// on itself is a root env flag by another name.
	{Pattern: "GET /api/cli/apps/{account}/{app}/features", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Publish, svcrole.Instance), Handler: (*Server).handleAPIFeaturesGet},
	{Pattern: "POST /api/cli/apps/{account}/{app}/features", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Admin), Handler: (*Server).handleAPIFeaturesSet},
	// The config API (apiconfig.go) — `carlos env` and `carlos secrets`
	// through the same gate as ship/promote, so deploy access no longer
	// means bucket credentials (issue #43). Secrets arrive already sealed;
	// the console relays an opaque envelope and holds no key to open it.
	{Pattern: "GET /api/cli/apps/{account}/{app}/config", Kind: kindCLIScoped, Allow: svcrole.Allow(svcrole.Operate), Target: scopeEnvironmentQuery, Handler: (*Server).handleAPIConfigGet},
	{Pattern: "PUT /api/cli/apps/{account}/{app}/config", Kind: kindCLIScoped, Allow: svcrole.Allow(svcrole.Operate), Target: scopeEnvironmentBody, Handler: (*Server).handleAPIConfigPut},
	{Pattern: "POST /api/cli/apps/{account}/{app}/config/sync", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Operate), Handler: (*Server).handleAPIConfigSync},
	// The effective view of one route (apiconfigeffective.go, #522): which
	// layer each key comes from. A plain CLI door, not a scoped one, so a
	// team credential is refused here as on sync: a team never sees the
	// default bundle or an overlay, not even their versions.
	{Pattern: "GET /api/cli/apps/{account}/{app}/config/effective", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Operate), Handler: (*Server).handleAPIConfigEffective},
	// The routes read (apiroutes.go, issue #64) — the member-only door onto
	// this box's registry rows for one app, so a route's environment
	// binding can be read back without a box shell.
	//
	// The ZERO Set, and the reasoning is that file's own: "An app token is
	// a machine credential minted for one instance to register itself; this
	// answer describes every route of the app, with upstream addresses,
	// owning units and environment bindings, which is an operator's view
	// rather than a workload's." A service credential is the same kind of
	// caller an app token is, so the door that refuses one refuses all of
	// them. It joins policyDoors for that reason — person-only by intent,
	// not merely by bookkeeping.
	{Pattern: "GET /api/cli/apps/{account}/{app}/routes", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIRoutes},
	// The customer fleets API (fleets.go) — account-owned remote-box groups
	// and where an app's routes/instances place onto them. `new` is a
	// literal beside the {fleet} wildcard for the same reason apps/new is:
	// the mux prefers a literal regardless of registration order, so there
	// is no ambiguity with a fleet that happened to be named "new".
	//
	// Every one of them is the zero Set, deliberately: enrolling a box into a
	// fleet, and rotating or detaching one, hands out a MACHINE's credentials
	// and changes where a whole account's apps can be placed. That is a human
	// act, and no service role reaches it — the same escalation cut as the
	// mint door above. Pinned by TestNoRoleReachesAMintFleetOrPolicyDoor.
	{Pattern: "POST /api/cli/fleets/{account}/new", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIFleetNew},
	{Pattern: "POST /api/cli/fleets/{account}/managed-plan", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIManagedFleetPlan},
	{Pattern: "POST /api/cli/fleets/{account}/{fleet}/managed-boxes", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIManagedFleetAdd},
	{Pattern: "GET /api/cli/fleets/{account}", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIFleetList},
	// Linked deployments for a person (accountlinks.go): the Fleet tab's
	// list (any member) and its Unlink (the owner).
	// Public shares (shares.go): a person mints a share. A credential mint,
	// so no role reaches it (closedDoors and mintDoors, svcroutes_test.go).
	{Pattern: "POST /api/cli/shares/{account}", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIShareCreate},
	{Pattern: "GET /api/cli/links/{account}", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPILinksList},
	{Pattern: "DELETE /api/cli/links/{account}/{id}", Off: offAllow, Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPILinkUnlinkPerson},
	// The home side of a link (homelink.go): this deployment's own link to
	// a serving console, behind apiSystemRoller (the gate carlos system
	// uses). No account segment: the link speaks for the deployment.
	{Pattern: "POST /api/cli/link/start", Off: offAllow, Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIHomeLinkStart},
	{Pattern: "GET /api/cli/link", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIHomeLinkStatus},
	{Pattern: "POST /api/cli/link/publications", Off: offOwn, Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIHomeLinkPublish},
	{Pattern: "DELETE /api/cli/link/publications/{name}", Off: offAllow, Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIHomeLinkUnpublish},
	{Pattern: "POST /api/cli/link/rotate", Off: offAllow, Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIHomeLinkRotate},
	{Pattern: "DELETE /api/cli/link", Off: offAllow, Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIHomeLinkRemove},
	{Pattern: "GET /api/cli/fleets/{account}/{fleet}", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIFleetShow},
	{Pattern: "POST /api/cli/fleets/{account}/{fleet}/boxes", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIFleetAddBox},
	{Pattern: "POST /api/cli/fleets/{account}/{fleet}/boxes/{label}/rotate", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIFleetRotateBox},
	{Pattern: "POST /api/cli/fleets/{account}/{fleet}/boxes/{label}/detach", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIFleetDetachBox},
	{Pattern: "POST /api/cli/fleets/{account}/{fleet}/boxes/{label}/drain", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIFleetDrainBox},
	{Pattern: "POST /api/cli/fleets/{account}/{fleet}/boxes/{label}/maintenance/start", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIFleetMaintenanceStart},
	{Pattern: "POST /api/cli/fleets/{account}/{fleet}/boxes/{label}/maintenance/end", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIFleetMaintenanceEnd},
	// Removing a managed box (managedremove.go) drains it and, once it
	// proves nothing runs, terminates its machine: a human act like drain.
	{Pattern: "POST /api/cli/fleets/{account}/{fleet}/boxes/{label}/remove", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIManagedBoxRemove},
	{Pattern: "POST /api/cli/fleets/{account}/{fleet}/boxes/{label}/tags", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIFleetTagBox},
	// Removing a managed fleet (managedremove.go) removes every box of it,
	// refused while any app is placed on it: a human act like drain.
	{Pattern: "POST /api/cli/fleets/{account}/{fleet}/remove", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIManagedFleetRemove},
	// The fleet's secrets key (fleetsecretskey.go): whoever sets it decides
	// who can read the fleet's future secrets, so the zero Set here too, and
	// an owner check inside.
	{Pattern: "PUT /api/cli/fleets/{account}/{fleet}/secrets-key", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIFleetSecretsKey},
	// The service-credential API (apiservices.go, issue #220) — the
	// principal that is not an address. Every door here takes the ZERO role
	// set: a credential may never mint, rotate or revoke a credential,
	// including itself (the one exception, the platform door's per-customer
	// mint, and its limits: AGENTS.md, "Rules this repo has paid for"),
	// which is what keeps a publish credential from
	// quietly becoming an admin one. Owner-gated inside, because minting is
	// an authority grant that outlives its minter.
	//
	// {name} is a wildcard with rotate and revoke as literal segments
	// beneath it — the mux prefers a literal regardless of registration
	// order, the same property the fleets and store families already rely
	// on, so a credential named "rotate" cannot shadow the verb.
	{Pattern: "POST /api/cli/services/{account}", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIServiceCreate},
	{Pattern: "GET /api/cli/services/{account}", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIServiceList},
	{Pattern: "POST /api/cli/services/{account}/{name}/rotate", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIServiceRotate},
	{Pattern: "POST /api/cli/services/{account}/{name}/revoke", Off: offAllow, Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIServiceRevoke},
	// The platform doors (apiplatformcustomers.go, platform accounts spec
	// §6.1): a platform account creates, lists, shows and updates its
	// customer accounts. Exactly(Platform): the platform credential is the only
	// service credential that reaches them, and Admin is out on purpose (an
	// administrator of an account is not its platform). A person reaches
	// them too, and platformGate admits an owner only. The segment is
	// {account}, not the spec's {platform}, so apiPrincipalAccount binds it
	// unchanged (decision D1).
	{Pattern: "POST /api/cli/platform/{account}/customers", Kind: kindCLI, Allow: svcrole.Exactly(svcrole.Platform), Handler: (*Server).handlePlatformCustomerCreate},
	{Pattern: "GET /api/cli/platform/{account}/customers", Kind: kindCLI, Allow: svcrole.Exactly(svcrole.Platform), Handler: (*Server).handlePlatformCustomerList},
	{Pattern: "GET /api/cli/platform/{account}/customers/{customer}", Kind: kindCLI, Allow: svcrole.Exactly(svcrole.Platform), Handler: (*Server).handlePlatformCustomerShow},
	{Pattern: "PATCH /api/cli/platform/{account}/customers/{customer}", Kind: kindCLI, Allow: svcrole.Exactly(svcrole.Platform), Handler: (*Server).handlePlatformCustomerUpdate},
	// A per-customer credential (apiplatformcredentials.go, platform
	// accounts spec §6.2): a credential mint reached by a credential, the
	// one exception to "a credential may never mint a credential" (AGENTS.md,
	// "Rules this repo has paid for"). What it mints is bounded, though not
	// narrower than its minter: it can create apps and deploy in that
	// account, which the platform role cannot. Its bounds: one
	// customer account linked to this platform; Publish on it, or Deploy on
	// one of its apps; at most 24 hours; refused on every request once the
	// link or the grant generation ends; and its roles reach no mint door,
	// this one included (TestCustomerCredentialNeverReachesPersonOrMintDoors).
	{Pattern: "POST /api/cli/platform/{account}/customers/{customer}/credentials", Kind: kindCLI, Allow: svcrole.Exactly(svcrole.Platform), Handler: (*Server).handlePlatformCredentialMint},
	// Placement lives under the apps family, not fleets: its subject is an
	// APP, and a target fleet name is only ever the request body's data.
	{Pattern: "POST /api/cli/apps/{account}/{app}/place", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Admin), Handler: (*Server).handleAPIPlace},
	// The build probe on an EXISTING app (discussion #13). An empty role set:
	// the probe is what the deploy watch trusts instead of the header, so a
	// credential that could rewrite it could make its own deploys report
	// success over a process that never restarted — which is the exact bug
	// the probe exists to prevent, handed to the wrong caller.
	{Pattern: "POST /api/cli/apps/{account}/{app}/build-probe", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIBuildProbe},
	// The swap policy (zero-downtime spec §4.1, apiswap.go). The ZERO Set:
	// §11 says only app members change it, and a credential the app holds
	// must not choose what its own migrations run beside.
	{Pattern: "PUT /api/cli/apps/{account}/{app}/copies", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPICopies},
	{Pattern: "PUT /api/cli/apps/{account}/{app}/swap", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPISwapPut},
	// `carlos apps icon` (appicon.go). The ZERO Set, like the other settings
	// a person changes: a deploy credential has no business with it.
	{Pattern: "PUT /api/cli/apps/{account}/{app}/icon", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIIconSet},
	{Pattern: "DELETE /api/cli/apps/{account}/{app}/icon", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIIconRemove},
	// The interactive sessions setting (rootfs apps spec §5.10,
	// apiinteractivesetting.go). The ZERO Set: a session is a live shell
	// into production data, and a credential the app holds must not open
	// that door for itself. Turning it on is an owner's act, in the handler.
	{Pattern: "PUT /api/cli/apps/{account}/{app}/interactive", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIInteractivePut},
	// Its read, `carlos apps interactive` (passkey gate spec §6.4): any
	// member, person only like the PUT. On a host-claim console it answers
	// interactive alone: that console refuses every session and every
	// policy write, so it holds no policy to report.
	{Pattern: "GET /api/cli/apps/{account}/{app}/interactive", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIInteractiveGet},
	// The poll door of a settings approval the PUT made (interactive
	// passkey gate spec §6.3): GET its state, DELETE cancels it. Person
	// only, and answering only the credential that asked, by the hash on
	// the row. Not on a host-claim console, which refuses the policy and so
	// never makes one.
	{Pattern: "GET /api/cli/apps/{account}/{app}/interactive/approvals/{id}", Kind: kindCLI, Gate: gateNoHostClaim, Allow: svcrole.Set{}, Handler: (*Server).handleAPIInteractiveApproval},
	{Pattern: "DELETE /api/cli/apps/{account}/{app}/interactive/approvals/{id}", Off: offAllow, Kind: kindCLI, Gate: gateNoHostClaim, Allow: svcrole.Set{}, Handler: (*Server).handleAPIInteractiveApproval},
	// The app policy (instance sizes and egress spec §6, apipolicy.go): the
	// private addresses an app's instances may reach and the sizes they run
	// at. The ZERO Set at the mux, so no service credential reaches either
	// door, an app's own included: a credential must not widen what its own
	// instances may reach. The operator gate (apiSystemRoller: an ops account
	// owner or CARLOS_SYSTEM_OPERATORS) is in the handlers, because a person
	// always passes cliRoute's Set.
	{Pattern: "GET /api/cli/apps/{account}/{app}/policy", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIPolicyGet},
	{Pattern: "PUT /api/cli/apps/{account}/{app}/policy", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIPolicyPut},
	// One worker's process size (#1743, apiprocesssize.go): the policy
	// door's gate and its ZERO Set. Its own route, so a console from before
	// process sizes answers 404.
	{Pattern: "PUT /api/cli/apps/{account}/{app}/policy/process-size", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIProcessSizePut},
	// The object-storage API (apistore.go, issue #55) — declare a store, read
	// what became of it, and drive the walks that make it real. Beside the
	// config routes on purpose: a store's credentials are DELIVERED as config,
	// so these doors are halves of the same story for whoever reads this list.
	//
	// `grant` is the deployment's first operator-identity door: same member
	// 404 as its siblings, then an address on CARLOS_STORE_OPERATORS. Rotate
	// and finish are MEMBER verbs (spec §8) — they cycle a credential inside an
	// estate a grant already paid for. All three are literal segments under
	// .../store, never {wildcards}, so no app or host name can reach them.
	{Pattern: "POST /api/cli/apps/{account}/{app}/store", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Admin), Handler: (*Server).handleAPIStoreCreate},
	{Pattern: "GET /api/cli/apps/{account}/{app}/store", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Admin), Handler: (*Server).handleAPIStoreGet},
	{Pattern: "POST /api/cli/apps/{account}/{app}/store/provision", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Admin), Handler: (*Server).handleAPIStoreProvision},
	{Pattern: "POST /api/cli/apps/{account}/{app}/store/grant", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Admin), Handler: (*Server).handleAPIStoreGrant},
	{Pattern: "POST /api/cli/apps/{account}/{app}/store/rotate", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Admin), Handler: (*Server).handleAPIStoreRotate},
	{Pattern: "POST /api/cli/apps/{account}/{app}/store/rotate/finish", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Admin), Handler: (*Server).handleAPIStoreRotateFinish},
	// Browser uploads (apistoreuploads.go, media conversion spec §5.6): a
	// member verb that writes the platform's CORS and multipart-cleanup rules
	// onto the store's bucket, never over a rule the platform did not write.
	// Admin, as every member store verb; refused on a host-claim console.
	{Pattern: "POST /api/cli/apps/{account}/{app}/store/uploads", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Admin), Handler: (*Server).handleAPIStoreUploadsSet},
	{Pattern: "GET /api/cli/apps/{account}/{app}/store/uploads", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Admin), Handler: (*Server).handleAPIStoreUploadsGet},
	// Write credentials (apistorecredentials.go): Service as well, because
	// an app's backend mints one per recording (Paul, 2026-11-25).
	{Pattern: "POST /api/cli/apps/{account}/{app}/store/credentials", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Service), Handler: (*Server).handleAPIStoreCredentials},
	{Pattern: "POST /api/cli/apps/{account}/{app}/store/credentials/revoke", Off: offAllow, Kind: kindCLI, Allow: svcrole.Allow(svcrole.Service), Handler: (*Server).handleAPIStoreCredentialsRevoke},
	// Store versioning (apistoreversioning.go, store versioning spec §10.2).
	// Turning it on is a person's act: the zero Set, so an app's own Admin
	// service credential cannot choose its store's history policy. There is
	// no off. Status, the version listing and restore take Admin like every
	// store verb; none of them removes anything.
	{Pattern: "POST /api/cli/apps/{account}/{app}/store/versioning", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIStoreVersioningSet},
	{Pattern: "GET /api/cli/apps/{account}/{app}/store/versioning", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Admin), Handler: (*Server).handleAPIStoreVersioningGet},
	{Pattern: "GET /api/cli/apps/{account}/{app}/store/versions", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Admin), Handler: (*Server).handleAPIStoreVersions},
	{Pattern: "POST /api/cli/apps/{account}/{app}/store/restore", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Admin), Handler: (*Server).handleAPIStoreRestore},
	// Account-level storage entitlement doors are person-only. Applying speaks
	// for an account owner; approvals spend deployment money and deliberately
	// resolve their target without requiring operator membership in it.
	{Pattern: "POST /api/cli/accounts/{account}/store/apply", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIStoreApply},
	{Pattern: "POST /api/cli/accounts/{account}/store/approve", Off: offAllow, Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIStoreApprove},
	{Pattern: "GET /api/cli/accounts/{account}/plan", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIAccountPlanGet},
	{Pattern: "POST /api/cli/accounts/{account}/plan", Off: offAllow, Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIAccountPlanSet},
	// An operator finds a person's accounts and apps by their address
	// (apiperson.go). A person's act: no service credential reaches it.
	{Pattern: "GET /api/cli/ops/people/{address}", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIPerson},
	// The platform grant (apiplatformgrant.go, platform accounts spec §5.1):
	// a fleet operator, as a person, shows, grants and revokes an account's
	// platform status. Closed to every service credential, the platform
	// credential and Admin included; the handler admits operators only.
	{Pattern: "GET /api/cli/accounts/{account}/platform", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIPlatformGrantGet},
	{Pattern: "PUT /api/cli/accounts/{account}/platform", Off: offAllow, Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIPlatformGrantPut},
	{Pattern: "POST /api/cli/accounts/{account}/platform/revoke", Off: offAllow, Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIPlatformGrantRevoke},
	// Account subdomains (apisubdomain.go, spec §4.3): a platform operator,
	// as a person, sets, shows and removes an account's subdomain, and
	// lists the hosts under labels no account holds. Closed to every
	// service credential; the handler admits platformOperator only.
	{Pattern: "GET /api/cli/accounts/{account}/subdomain", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPISubdomainGet},
	{Pattern: "POST /api/cli/accounts/{account}/subdomain", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPISubdomainSet},
	{Pattern: "DELETE /api/cli/accounts/{account}/subdomain", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPISubdomainDelete},
	{Pattern: "GET /api/cli/system/subdomain-inventory", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPISubdomainInventory},
	{Pattern: "GET /api/cli/billing/problems", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIBillingProblems},
	{Pattern: "GET /api/cli/billing/revenue", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIBillingRevenue},
	{Pattern: "GET /api/cli/billing/payments", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIBillingPayments},
	{Pattern: "POST /api/cli/billing/problems/{id}/close", Off: offAllow, Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIBillingProblemClose},
	// Plans 6b (Task 14): an operator marks an account as a house account.
	{Pattern: "POST /api/cli/billing/house", Off: offAllow, Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIBillingHouse},
	{Pattern: "POST /api/cli/accounts/{account}/store/decline", Off: offAllow, Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIStoreDecline},
	{Pattern: "GET /api/cli/store/approvals", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIStoreApprovals},
	// The scan family (internal/console/apiscan.go). `scan` itself is the
	// member's request-and-status pair; grant, revoke, sweep and enforce are
	// operator verbs. Literal segments again, so no app or host name reaches
	// them.
	{Pattern: "POST /api/cli/apps/{account}/{app}/store/scan", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Admin), Handler: (*Server).handleAPIScanRequest},
	{Pattern: "GET /api/cli/apps/{account}/{app}/store/scan", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Admin), Handler: (*Server).handleAPIScanStatus},
	{Pattern: "POST /api/cli/apps/{account}/{app}/store/scan/grant", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Admin), Handler: (*Server).handleAPIScanGrant},
	{Pattern: "POST /api/cli/apps/{account}/{app}/store/scan/revoke", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Admin), Handler: (*Server).handleAPIScanRevoke},
	{Pattern: "POST /api/cli/apps/{account}/{app}/store/scan/sweep", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Admin), Handler: (*Server).handleAPIScanSweep},
	{Pattern: "POST /api/cli/apps/{account}/{app}/store/scan/enforce", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Admin), Handler: (*Server).handleAPIScanEnforce},
	{Pattern: "POST /api/cli/apps/{account}/{app}/store/scan/callback-key/rotate", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Admin), Handler: (*Server).handleAPIScanCallbackRotate},
	// The ONE scan door an app's own credential reaches: "scan this object
	// now" (spec §5.1). Service, not Admin, and the difference is the point —
	// every verb above decides POLICY (who may scan, whether enforcement is
	// on) and belongs to a person, while this one asks for work inside a
	// policy somebody already set. It can add nothing an operator has not
	// already granted: the consent chain in the handler refuses unless the
	// store was requested, granted and enabled, so the worst a stolen service
	// token achieves is queueing scans of its own app's objects.
	{Pattern: "POST /api/cli/apps/{account}/{app}/store/scan/object", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Service), Handler: (*Server).handleAPIScanEnqueue},
	// And reading the answer back (spec §5.2), same role and same reasoning:
	// an app asking about its own object.
	{Pattern: "GET /api/cli/apps/{account}/{app}/store/scan/object", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Service), Handler: (*Server).handleAPIScanObject},
	{Pattern: "POST /api/cli/apps/{account}/{app}/pdf/{route...}", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Service), Handler: (*Server).handleAPIPDF},
	// The PDF door's own health check (#1870): the same credential as a
	// render, but no render, admission slot, rate token, allowance or
	// pdf_renders row. POST too, because Tito Go's start-up probe POSTs.
	// More specific than {route...}, so the mux sends .../pdf/health here.
	{Pattern: "GET /api/cli/apps/{account}/{app}/pdf/health", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Service), Handler: (*Server).handleAPIPDFHealth},
	{Pattern: "POST /api/cli/apps/{account}/{app}/pdf/health", Off: offAllow, Kind: kindCLI, Allow: svcrole.Allow(svcrole.Service), Handler: (*Server).handleAPIPDFHealth},
	// The media conversion door (media conversion spec §5.2): an app asks
	// for one of its own store's objects to be converted, and reads the job
	// back. Service, as PDF and scan/object: work inside the app's own
	// store, which a person or the app's credential may ask for alike.
	{Pattern: "POST /api/cli/apps/{account}/{app}/media/conversions", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Service), Handler: (*Server).handleAPIMediaSubmit},
	{Pattern: "GET /api/cli/apps/{account}/{app}/media/conversions/{id}", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Service), Handler: (*Server).handleAPIMediaGet},
	// The relay family (internal/console/apirelay.go, relay spec §5): the
	// platform STUN/TURN relay's app-facing doors. enable/status/disable are
	// the member's own verbs — declaring, inspecting and ending the app's own
	// relay estate is not an authority over anything but that app, unlike the
	// object store's grant. adopted is the member's cutover ack for a
	// TCP-address route this platform cannot restart. Literal segments under
	// .../relay, same as store's, so no app or host name can reach them.
	{Pattern: "POST /api/cli/apps/{account}/{app}/relay", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Admin), Handler: (*Server).handleAPIRelayEnable},
	{Pattern: "GET /api/cli/apps/{account}/{app}/relay", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Admin), Handler: (*Server).handleAPIRelayGet},
	{Pattern: "POST /api/cli/apps/{account}/{app}/relay/disable", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Admin), Handler: (*Server).handleAPIRelayDisable},
	{Pattern: "POST /api/cli/apps/{account}/{app}/relay/adopted", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Admin), Handler: (*Server).handleAPIRelayAdopted},
	// rotate is the ONE relay door with no {account} segment: it moves a
	// REGION's issuer pointer and re-issues every app enabled there, an
	// authority over the deployment's key material (RelayOperators, server.go)
	// rather than over any one tenant's app. apiRelayOperator is its whole
	// gate.
	{Pattern: "POST /api/cli/relay/rotate", Off: offAllow, Kind: kindCLI, Allow: svcrole.Allow(svcrole.Admin), Handler: (*Server).handleAPIRelayRotate},
	// The inference operator doors (apiinference_ops.go, inference plan 4
	// Task 6): credits, the credit wait, aliases and prices. Deployment-wide
	// money and model settings, so the zero Set: no credential reaches them,
	// and apiInferenceOperator admits only a person on
	// CARLOS_SYSTEM_OPERATORS. Off on a host-claim console (R16): the claim
	// boundary does not classify the signed authority object they publish.
	{Pattern: "POST /api/cli/system/inference/credits", Off: offAllow, Kind: kindCLI, Gate: gateNoHostClaim, Allow: svcrole.Set{}, Handler: (*Server).handleAPIInferenceCredit},
	{Pattern: "GET /api/cli/system/inference/credits/{id}", Kind: kindCLI, Gate: gateNoHostClaim, Allow: svcrole.Set{}, Handler: (*Server).handleAPIInferenceCreditGet},
	{Pattern: "PUT /api/cli/system/inference/aliases/{name}", Off: offAllow, Kind: kindCLI, Gate: gateNoHostClaim, Allow: svcrole.Set{}, Handler: (*Server).handleAPIInferenceAliasSet},
	{Pattern: "PUT /api/cli/system/inference/prices/{alias}", Off: offAllow, Kind: kindCLI, Gate: gateNoHostClaim, Allow: svcrole.Set{}, Handler: (*Server).handleAPIInferencePriceSet},
	// carlos inference authority recover (inference plan 4 Task 7, spec
	// §6.3): retires every app key and re-signs the authority object past
	// the bucket's revision after a console.db restore or move. The same
	// operator wall and host-claim gate as the doors above.
	{Pattern: "POST /api/cli/system/inference/authority/recover", Off: offAllow, Kind: kindCLI, Gate: gateNoHostClaim, Allow: svcrole.Set{}, Handler: (*Server).handleAPIInferenceRecover},
	// The inference customer doors (apiinference.go, inference plan 4 Task
	// 8). enable and disable mint and retire a key that spends the
	// account's money, so they are person-only (R5), unlike the relay's
	// Allow(Admin): the zero Set, and apiInferencePerson inside. Account
	// status and models read the caller's own account's money, person-only
	// too. App status keeps the relay's Allow(Admin) (decision 1). Off on a
	// host-claim console (R16), as the operator doors above.
	{Pattern: "POST /api/cli/apps/{account}/{app}/inference/enable", Kind: kindCLI, Gate: gateNoHostClaim, Allow: svcrole.Set{}, Handler: (*Server).handleAPIInferenceEnable},
	{Pattern: "POST /api/cli/apps/{account}/{app}/inference/disable", Kind: kindCLI, Gate: gateNoHostClaim, Allow: svcrole.Set{}, Handler: (*Server).handleAPIInferenceDisable},
	{Pattern: "GET /api/cli/apps/{account}/{app}/inference", Kind: kindCLI, Gate: gateNoHostClaim, Allow: svcrole.Allow(svcrole.Admin), Handler: (*Server).handleAPIInferenceAppStatus},
	{Pattern: "GET /api/cli/accounts/{account}/inference", Kind: kindCLI, Gate: gateNoHostClaim, Allow: svcrole.Set{}, Handler: (*Server).handleAPIInferenceAccountStatus},
	{Pattern: "GET /api/cli/accounts/{account}/inference/models", Kind: kindCLI, Gate: gateNoHostClaim, Allow: svcrole.Set{}, Handler: (*Server).handleAPIInferenceModels},
	// `carlos system` (apisystemupdate.go and apisystem.go, spec §5) — the
	// deployment-wide doors. No {account} segment, so no service credential
	// can be scoped to them at all. Two families sit here: the operator's
	// promote of the PLATFORM's own binary (what is running where, roll the
	// fleet forward onto a signed public release or a local build, and roll
	// it back), and the deployment-wide antivirus policy.
	//
	// Every one of them is the ZERO Set, and for the sharpest version of the
	// escalation cut in this file: the subject is the substrate every tenant
	// runs inside. A credential that reached the update doors could point
	// every box in the deployment at a binary of its choosing, which is not a
	// widening of any workload's authority — it is the end of the boundary
	// the roles are drawn inside. An empty Set shuts them to every
	// credential, and closedDoors pins that shut.
	//
	// The person check itself is in the handlers, because cliRoute's Set can
	// only narrow SERVICE principals and a person always passes through it.
	// The update doors want an OWNER of the ops account or an address on
	// CARLOS_SYSTEM_OPERATORS, with upload the owner's alone
	// (apiSystemRoller); the antivirus doors want an address on
	// CARLOS_STORE_OPERATORS (apiSystemOperator). Managed fleet settings require
	// a configured system operator, without the ops-owner exception.
	{Pattern: "GET /api/cli/system/managed-fleets", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPISystemManagedGet},
	{Pattern: "PUT /api/cli/system/managed-fleets", Off: offAllow, Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPISystemManagedSet},
	// Confirming a lost managed box's machine is gone (managedlost.go,
	// Paul's rule 18) releases its quota and detaches it: the same gate.
	{Pattern: "POST /api/cli/system/managed-fleets/confirm-gone", Off: offAllow, Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPISystemManagedConfirmGone},
	// The operator doors (apioperator.go): the operator pages' reads, for a
	// fleet operator or the moderator credential, which no other role is.
	{Pattern: "GET /api/cli/operator/people", Kind: kindCLI, Allow: svcrole.Exactly(svcrole.Moderator), Handler: (*Server).handleAPIOperatorPeople},
	{Pattern: "GET /api/cli/operator/people/{address}", Kind: kindCLI, Allow: svcrole.Exactly(svcrole.Moderator), Handler: (*Server).handleAPIOperatorPerson},
	{Pattern: "GET /api/cli/operator/accounts/{account}", Kind: kindCLI, Allow: svcrole.Exactly(svcrole.Moderator), Handler: (*Server).handleAPIOperatorAccount},
	{Pattern: "GET /api/cli/operator/activity", Kind: kindCLI, Allow: svcrole.Exactly(svcrole.Moderator), Handler: (*Server).handleAPIOperatorActivity},
	// The operator doors that act (apioperatoract.go): an ops owner, or a
	// moderator within CONSOLE_MODERATOR_POLICY. Off on a host-claim
	// console, whose stores and mail records take writes from one app's own
	// operation at a time.
	{Pattern: "POST /api/cli/operator/accounts/{account}/suspend", Off: offAllow, Gate: gateNoHostClaim, Kind: kindCLI, Allow: svcrole.Exactly(svcrole.Moderator), Handler: (*Server).handleAPIOperatorSuspendAccount},
	{Pattern: "POST /api/cli/operator/people/{address}/suspend", Off: offAllow, Gate: gateNoHostClaim, Kind: kindCLI, Allow: svcrole.Exactly(svcrole.Moderator), Handler: (*Server).handleAPIOperatorSuspendPerson},
	{Pattern: "POST /api/cli/operator/accounts/{account}/apps/{app}/takedown", Off: offAllow, Gate: gateNoHostClaim, Kind: kindCLI, Allow: svcrole.Exactly(svcrole.Moderator), Handler: (*Server).handleAPIOperatorTakedown},
	{Pattern: "POST /api/cli/operator/actions/{id}/restore", Off: offAllow, Gate: gateNoHostClaim, Kind: kindCLI, Allow: svcrole.Exactly(svcrole.Moderator), Handler: (*Server).handleAPIOperatorRestore},
	{Pattern: "GET /api/cli/operator/actions", Gate: gateNoHostClaim, Kind: kindCLI, Allow: svcrole.Exactly(svcrole.Moderator), Handler: (*Server).handleAPIOperatorActions},
	{Pattern: "GET /api/cli/operator/actions/{id}", Gate: gateNoHostClaim, Kind: kindCLI, Allow: svcrole.Exactly(svcrole.Moderator), Handler: (*Server).handleAPIOperatorAction},
	// Telling the owner is a person's decision: no credential.
	{Pattern: "POST /api/cli/operator/actions/{id}/notice", Off: offAllow, Gate: gateNoHostClaim, Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIOperatorNotice},
	{Pattern: "GET /api/cli/system/status", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPISystemStatus},
	// /fleet/backups as JSON (fleetbackups_page.go): apiSystemRoller,
	// the status door's gate (member backups 2b, B-2).
	{Pattern: "GET /api/cli/system/backups", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPISystemBackups},
	// The fleet's alert incidents as JSON (apisystemincidents.go):
	// apiSystemRoller, the status door's gate.
	{Pattern: "GET /api/cli/system/incidents", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPISystemIncidents},
	// Which instances could convert to HA, and what stops the rest
	// (apisystemhareadiness.go): apiSystemRoller. It writes nothing.
	{Pattern: "GET /api/cli/system/ha-readiness", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPISystemHAReadiness},
	{Pattern: "POST /api/cli/system/update", Off: offAllow, Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPISystemUpdate},
	{Pattern: "GET /api/cli/system/jobs/{id}", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPISystemJob},
	{Pattern: "PUT /api/cli/system/upload", Off: offAllow, Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPISystemUpload},
	{Pattern: "POST /api/cli/system/rollback", Off: offAllow, Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPISystemRollback},
	// Per-box update holds (#1442): the update doors' gate (apiSystemRoller).
	{Pattern: "POST /api/cli/system/hold", Off: offAllow, Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPISystemHold},
	{Pattern: "POST /api/cli/system/hold/release", Off: offAllow, Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPISystemRelease},
	// I-4: releasing an executable activation reservation that was never
	// published. The same person gate as rollback (apiSystemRoller).
	{Pattern: "POST /api/cli/system/activation/cancel", Off: offAllow, Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPISystemActivationCancel},
	{Pattern: "GET /api/cli/system/layout", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPISystemLayoutGet},
	{Pattern: "POST /api/cli/system/layout", Off: offAllow, Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPISystemLayoutSet},
	{Pattern: "GET /api/cli/system/antivirus", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPISystemAntivirusGet},
	{Pattern: "GET /api/cli/system/pdf", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPISystemPDFGet},
	{Pattern: "GET /api/cli/system/media", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPISystemMediaGet},
	{Pattern: "POST /api/cli/system/antivirus", Off: offAllow, Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPISystemAntivirusSet},
	{Pattern: "POST /api/cli/system/antivirus/rotate-webhook-key", Off: offAllow, Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPISystemWebhookRotate},
	// Resolving a transfer in whose outcome the registrar never made
	// definite (domaintransfer_resolve.go): apiSystemOperator, a person on
	// CARLOS_STORE_OPERATORS only. Transfers ride the buy door's switch, so
	// it is not registered on a host-claim console.
	{Pattern: "POST /api/cli/system/domains/purchases/{id}/resolve", Off: offAllow, Kind: kindCLI, Gate: gateNoHostClaim, Allow: svcrole.Set{}, Handler: (*Server).handleAPITransferResolve},
	// Platform GeoIP (geoip spec §4.2): apiSystemRoller, like the update
	// doors, never CARLOS_STORE_OPERATORS.
	{Pattern: "PUT /api/cli/system/geoip", Off: offAllow, Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPISystemGeoipPut},
	{Pattern: "GET /api/cli/system/geoip", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPISystemGeoipGet},
	{Pattern: "DELETE /api/cli/system/geoip", Off: offAllow, Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPISystemGeoipDelete},
	// The seeds floor (seeded-instances spec §3.3): apiSystemRoller.
	{Pattern: "POST /api/cli/system/seeds-floor", Off: offAllow, Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPISystemSeedsFloor},
	// Legacy route assignments (seeded-instances spec §6.4): apiSystemRoller.
	{Pattern: "POST /api/cli/system/legacy-routes", Off: offAllow, Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPISystemLegacyRoutes},
	// The lifetimes cutover (lifetimes_cutover.go): an operator's own CLI
	// token, else the move family's 404; closed to every service
	// credential. A host-claim console answers its 409.
	{Pattern: "POST /api/cli/system/lifetimes/cutover", Off: offAllow, Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPILifetimesCutover},
	// Pointer digests (#253, spec §4.6): each account's emission marker and
	// the channels still without digests. apiSystemRoller, like the update
	// doors.
	// The hostname history's status (nearest-region never-reuse, plan Task
	// 4, hostsused.go): apiSystemRoller, read-only.
	{Pattern: "GET /api/cli/system/hosts-used/status", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIHostsUsedStatus},
	{Pattern: "GET /api/cli/system/pointer-digests", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPISystemPointerDigests},
	{Pattern: "POST /api/cli/system/pointer-digests", Off: offAllow, Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPISystemPointerDigests},

	// The anonymous demos (apidemo.go): registered on a console with demos
	// on or one in demo box mode (gateDemo).
	{Pattern: "GET /demo/report", Gate: gateDemo, Handler: (*Server).handleDemoReport},
	{Pattern: "POST /demo/report", Off: offAllow, Gate: gateDemo, Handler: (*Server).handleDemoReport},
	{Pattern: "POST /api/box/demo-retirements/ack", Off: offAllow, Gate: gateDemo, Handler: (*Server).handleDemoRetirementAck},
	{Pattern: "POST /api/demo/apps", Off: offAllow, Gate: gateDemo, Handler: (*Server).handleDemoPublish},
	{Pattern: "GET /api/box/demo-builds", Gate: gateDemo, Handler: (*Server).handleDemoBuildStream},
	{Pattern: "POST /api/box/demo-builds/{jobID}/pickup", Off: offAllow, Gate: gateDemo, Handler: (*Server).handleDemoPickup},
	{Pattern: "POST /api/box/demo-builds/{jobID}/result", Off: offAllow, Gate: gateDemo, Handler: (*Server).handleDemoResult},
	{Pattern: "GET /api/demo/jobs/{jobID}", Gate: gateDemo, Handler: (*Server).handleDemoStatus},
	{Pattern: "POST /api/demo/claims", Off: offAllow, Gate: gateDemo, Handler: (*Server).handleDemoClaimStart},
	{Pattern: "POST /api/demo/claims/verify", Off: offOwn, Gate: gateDemo, Handler: (*Server).handleDemoClaimVerify},
	{Pattern: "POST /api/demo/claims/select", Off: offOwn, Gate: gateDemo, Handler: (*Server).handleDemoClaimSelect},
	{Pattern: "GET /api/demo/claims/status", Gate: gateDemo, Handler: (*Server).handleDemoClaimStatus},
	{Pattern: "POST /api/box/demo-claims/{operationID}/pickup", Off: offAllow, Gate: gateDemo, Handler: (*Server).handleDemoClaimPickup},
	{Pattern: "POST /api/box/demo-claims/{operationID}/snapshot", Off: offAllow, Gate: gateDemo, Handler: (*Server).handleDemoClaimSnapshot},
	{Pattern: "POST /api/box/demo-claims/{operationID}/ack", Off: offAllow, Gate: gateDemo, Handler: (*Server).handleDemoClaimAck},
	{Pattern: "GET /demo/claim", Gate: gateDemo, Handler: (*Server).handleDemoClaimPage},
	{Pattern: "GET /demo/claim/kept", Gate: gateDemo, Handler: (*Server).handleDemoClaimKeptPage},
	{Pattern: "POST /demo/claim/kept", Off: offAllow, Gate: gateDemo, Handler: (*Server).handleDemoClaimKept},
	{Pattern: "GET /demo/claim/status", Gate: gateDemo, Handler: (*Server).handleDemoClaimBrowserStatus},
	{Pattern: "POST /demo/claim/intent", Off: offAllow, Gate: gateDemo, Handler: (*Server).handleDemoClaimBrowserIntent},
	{Pattern: "POST /demo/claim/prove", Off: offAllow, Gate: gateDemo, Handler: (*Server).handleDemoClaimBrowserProof},
	{Pattern: "POST /demo/claim/select", Off: offOwn, Gate: gateDemo, Handler: (*Server).handleDemoClaimBrowserSelect},

	// The demo report queue's operator doors (apidemoreports.go): closed
	// doors, on a console without host claims (gateNoHostClaim).
	{Pattern: "GET /api/cli/system/demos/reports", Kind: kindCLI, Gate: gateNoHostClaim, Allow: svcrole.Set{}, Handler: (*Server).handleAPIDemoReports},
	{Pattern: "POST /api/cli/system/demos/reports/{id}/resolve", Off: offAllow, Kind: kindCLI, Gate: gateNoHostClaim, Allow: svcrole.Set{}, Handler: (*Server).handleAPIDemoReportResolve},

	// The demo operator doors (apidemooperator.go): closed doors, on a
	// console without host claims (gateNoHostClaim), which cannot run demos.
	{Pattern: "GET /api/cli/system/demos", Kind: kindCLI, Gate: gateNoHostClaim, Allow: svcrole.Set{}, Handler: (*Server).handleAPIDemosStatus},
	{Pattern: "PUT /api/cli/system/demos/serving", Off: offAllow, Kind: kindCLI, Gate: gateNoHostClaim, Allow: svcrole.Set{}, Handler: (*Server).handleAPIDemosServing},
	// The demo boxes' sandbox intent (demo_sandbox_intent.go): ops owners
	// only, from a fresh sign-in.
	{Pattern: "PUT /api/cli/system/demos/sandbox-intent", Off: offAllow, Kind: kindCLI, Gate: gateNoHostClaim, Allow: svcrole.Set{}, Handler: (*Server).handleAPIDemosSandboxIntent},
	// Public shares (shares.go): an operator ends a share. Ungated: a
	// host-claim console holds no shares, so it simply finds none.
	{Pattern: "POST /api/cli/system/shares/stop", Off: offAllow, Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPISystemShareStop},
	{Pattern: "POST /api/cli/system/demos/takedown", Off: offAllow, Kind: kindCLI, Gate: gateNoHostClaim, Allow: svcrole.Set{}, Handler: (*Server).handleAPIDemosTakedown},
	{Pattern: "GET /api/cli/system/demos/takedown", Kind: kindCLI, Gate: gateNoHostClaim, Allow: svcrole.Set{}, Handler: (*Server).handleAPIDemosTakedownStatus},

	// The owner's doors onto owned environments (apienv.go): adopt, release
	// and fork. Closed to every service role, owner-gated inside.
	{Pattern: "POST /api/cli/apps/{account}/{app}/environments/{name}/adopt", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIEnvironmentAdopt},
	{Pattern: "POST /api/cli/apps/{account}/{app}/environments/{name}/release", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIEnvironmentRelease},
	{Pattern: "POST /api/cli/apps/{account}/{app}/environments/fork", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIEnvironmentFork},

	// The moves Phase 1 doors (apiinstancemove.go), registered only with
	// CARLOS_MOVES_PHASE1 on (gateMoves). With it on, the three move
	// mutations declared above (request, cut and abort) are operator-only
	// (moveOperatorGate) and a resolve door joins them. Off, that route is never registered, so every request to it
	// answers exactly as it did before Phase 1 (index D13). The Instance role
	// stays on resolve only so a service token meets the family's 404 rather
	// than the role gate's 403.
	{Pattern: "POST /api/cli/apps/{account}/{app}/instances/{host}/move/resolve", Kind: kindCLI, Gate: gateMoves, Allow: svcrole.Allow(svcrole.Instance), Handler: (*Server).handleAPIInstanceMoveResolve},

	// The email API's doors (apimail.go, tenant-email task 17), through the
	// role gate like every other /api/cli/ door.
	//
	// THE ROLE TABLE, and why each door reads as it does.
	//
	// The seven OPEN doors take Allow(Admin), matching the store family verb
	// for verb — declare, ensure, verify, REMOVE, enable, rotate all move an
	// account's backend estate, and `enable` mints a path-scoped IAM user
	// exactly as `store grant` does. Admin is the union role, so
	// Publish/Instance/Operate are refused: a credential that may deploy an app
	// must not thereby be able to give it a sending identity on a domain the
	// account owns.
	//
	// `domains rm` is Admin because `domains add` is: the same authority, run
	// backwards. It is deliberately NOT closed or operator-gated — the whole
	// defect it exists to fix is that releasing a claim required an authority
	// (permanent app deletion) far larger than claiming one ever did, which is
	// what left real deployments with a domain nobody could ever free.
	//
	// GET .../email is Admin rather than a read role for the same reason GET
	// .../store is: the status reply names the IAM user, the key id and the
	// verified domains — the estate, not just the app.
	//
	// GET .../email/events is Admin too, and for a different reason: it names
	// the people the app wrote to. A credential that may read an app's routes
	// or deploy it has no need of its recipients' addresses.
	//
	// The three .../email/events/push doors are Admin for the same reason: turning
	// the push on is what starts recipients' addresses leaving the console, and
	// the status names them in its last failure. The addresses only ever go to
	// the app's own platform host (mailpush.go), so this is not a grant to send
	// them anywhere — but it is a decision about them, and Admin makes it.
	//
	// The three CLOSED doors (svcrole.Set{} — closed to every role, admin
	// included) are each closed for their own reason:
	//
	//   - credentials create is the ONLY door in either family that hands a
	//     plaintext sending secret back to its caller. Store never does: its
	//     secret goes into sealed config and the console keeps no key to open
	//     it. This one must, because the whole point of a standalone credential
	//     is a human copying it into an off-platform MTA (spec §6b). An
	//     on-platform app never needs this door — it is delivered its own
	//     credentials as env by `enable`. So the one caller this door exists
	//     for is a person, and a service credential reaching it would turn
	//     "may deploy" into "may send as this domain, indefinitely".
	//   - credentials revoke is closed with it. Nothing a service could have
	//     minted here exists for it to clean up, and the services family closes
	//     create and revoke together for the same symmetry.
	//   - pause already resolves an ADDRESS against CARLOS_MAIL_OPERATORS
	//     (mailOperator), which no service principal can ever hold. Naming a
	//     role here would be a registration that lies about who gets in — the
	//     objection authcli.go raises against exactly that shape. It also
	//     RAISES THE CAP, which is an authority grant, not a runtime toggle.
	//
	// All three are pinned at the intent level too (mintDoors, policyDoors in
	// svcroutes_test.go), so reopening one takes an edit that argues with the
	// words next to it, not just a line moved in closedDoors.
	{Pattern: "POST /api/cli/apps/{account}/{app}/email", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Admin), Handler: (*Server).handleAPIEmailDeclare},
	{Pattern: "DELETE /api/cli/apps/{account}/{app}/email", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Admin), Handler: (*Server).handleAPIEmailUndeclare},
	{Pattern: "GET /api/cli/apps/{account}/{app}/email", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Admin), Handler: (*Server).handleAPIEmailStatus},
	{Pattern: "GET /api/cli/apps/{account}/{app}/email/events", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Admin), Handler: (*Server).handleAPIEmailEvents},
	{Pattern: "GET /api/cli/apps/{account}/{app}/email/events/push", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Admin), Handler: (*Server).handleAPIEmailPushStatus},
	{Pattern: "PUT /api/cli/apps/{account}/{app}/email/events/push", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Admin), Handler: (*Server).handleAPIEmailPushSet},
	{Pattern: "DELETE /api/cli/apps/{account}/{app}/email/events/push", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Admin), Handler: (*Server).handleAPIEmailPushOff},
	{Pattern: "POST /api/cli/apps/{account}/{app}/email/domains", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Admin), Handler: (*Server).handleAPIEmailDomainEnsure},
	{Pattern: "POST /api/cli/apps/{account}/{app}/email/domains/{domain}/verify", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Admin), Handler: (*Server).handleAPIEmailDomainVerify},
	{Pattern: "DELETE /api/cli/apps/{account}/{app}/email/domains/{domain}", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Admin), Handler: (*Server).handleAPIEmailDomainRemove},
	{Pattern: "POST /api/cli/apps/{account}/{app}/email/enable", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Admin), Handler: (*Server).handleAPIEmailEnable},
	{Pattern: "POST /api/cli/apps/{account}/{app}/email/submission", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Admin), Handler: (*Server).handleAPIEmailSubmission},
	{Pattern: "POST /api/cli/apps/{account}/{app}/email/rotate", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Admin), Handler: (*Server).handleAPIEmailRotate},
	{Pattern: "POST /api/cli/apps/{account}/{app}/email/credentials", Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIEmailCredentialsCreate},
	{Pattern: "DELETE /api/cli/apps/{account}/{app}/email/credentials/{name}", Off: offAllow, Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIEmailCredentialsRevoke},
	{Pattern: "POST /api/cli/apps/{account}/{app}/email/pause", Off: offAllow, Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIEmailPause},
	// The push doors (apipush.go, platform push submission Task 5). Status
	// is a member's read, Admin as email's status is. The pause is the
	// operator's brake on an app's push, and like email's it is closed to
	// every service role: it checks for a person who is a platform
	// operator, which no service principal can be.
	{Pattern: "GET /api/cli/apps/{account}/{app}/push", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Admin), Handler: (*Server).handleAPIPushStatus},
	{Pattern: "POST /api/cli/apps/{account}/{app}/push/pause", Off: offAllow, Kind: kindCLI, Allow: svcrole.Set{}, Handler: (*Server).handleAPIPushPause},
	// The instance-sender doors (instance senders design §5, decision 12):
	// the mail role, which an app's backend holds to onboard its
	// instances' senders and addresses without Admin (which can deploy).
	// Per-instance mode changes how every instance sends, so it is Admin's.
	{Pattern: "POST /api/cli/apps/{account}/{app}/instances/{host}/email", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Mail), Handler: (*Server).handleAPIInstanceSenderCreate},
	{Pattern: "GET /api/cli/apps/{account}/{app}/instances/{host}/email", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Mail), Handler: (*Server).handleAPIInstanceSenderStatus},
	{Pattern: "DELETE /api/cli/apps/{account}/{app}/instances/{host}/email", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Mail), Handler: (*Server).handleAPIInstanceSenderRemove},
	{Pattern: "PUT /api/cli/apps/{account}/{app}/instances/{host}/email/addresses/{address}", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Mail), Handler: (*Server).handleAPIInstanceAddressGrant},
	{Pattern: "DELETE /api/cli/apps/{account}/{app}/instances/{host}/email/addresses/{address}", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Mail), Handler: (*Server).handleAPIInstanceAddressRevoke},
	{Pattern: "POST /api/cli/apps/{account}/{app}/email/per-instance", Kind: kindCLI, Allow: svcrole.Allow(svcrole.Admin), Handler: (*Server).handleAPIEmailPerInstance},
}

// registerDecls is THE loop: every declaration match accepts and whose gate
// holds for s.cfg is passed to its kind's helper. NewServer calls it once
// with a match-all; tests that re-register a group after flipping config
// call it with a gate match.
func (s *Server) registerDecls(match func(routeDecl) bool) {
	for _, d := range routeDecls {
		if d.Gate != nil && !d.Gate.holds(s.cfg) {
			continue
		}
		if !match(d) {
			continue
		}
		if (d.Handler == nil) == (d.Build == nil) {
			panic("console: route " + d.Pattern + " must set exactly one of Handler and Build")
		}
		var h http.HandlerFunc
		if d.Handler != nil {
			handler := d.Handler
			h = func(w http.ResponseWriter, r *http.Request) { handler(s, w, r) }
		} else {
			h = d.Build(s)
		}
		if c, _ := d.offClass(); c == offRefuse {
			h = s.suspendGate(h)
		}
		switch d.Kind {
		case kindPlain:
			s.registerRoute(d, h)
		case kindCLI:
			s.cliRoute(d, h)
		case kindCLIJournaled:
			s.cliRouteJournaled(d, h)
		case kindCLIScoped:
			s.cliScopedRoute(d, h)
		case kindLink:
			s.registerRoute(d, s.linkRoute(h))
		default:
			panic(fmt.Sprintf("console: route %s has unknown kind %d", d.Pattern, d.Kind))
		}
	}
}
