package console

// The G6 pool path's member-facing strings, approved verbatim in Paul's G6
// copy review (wlbznpwwh6cd7eo3ginvljcveu) and pinned by
// approved_ha_pool_copy_test.go; haCopyPoolMismatch in the supplementary
// review (m4znh5chevof75qxxjtppkv5ja). Tests assert on the constants, never
// on a literal.
const (
	// haCopyLabel is the app create form's checkbox label.
	haCopyLabel = "High availability"
	// haCopyExplainer is the sentence under that checkbox.
	haCopyExplainer = "Keeps a second server in this region ready to take over this app. During releases and server maintenance most requests wait a few seconds instead of failing. If a server fails without warning, the app can be unavailable for up to 15 minutes while another server takes over."
	// haCopyDocsLink is the checkbox's link text to the docs page.
	haCopyDocsLink = "What high availability covers"
	// haCopyStatus is the Settings status line; %s is the region's label.
	haCopyStatus = "High availability is on in %s."
	// haCopyNotAllowed is the refusal for an account not on
	// CONSOLE_HA_POOL_ACCOUNTS (hapool.go).
	haCopyNotAllowed = "high availability isn't available for this account yet."
	// haCopyRegion is the refusal for a region the app is not bound to;
	// %s is the region.
	haCopyRegion = "high availability isn't available in %s."
	// haCopyNeedsRegion is the refusal for an HA create in no HA region.
	haCopyNeedsRegion = "choose a region to turn on high availability."
	// haCopyRegionLocked is the refusal at the region and place doors for
	// a born-HA app.
	haCopyRegionLocked = "this app has high availability on, so its region can't be changed."
	// haCopySwapConcurrency is the refusal at the swap door for a born-HA
	// app asking for more than one concurrent swap.
	haCopySwapConcurrency = "apps with high availability on swap one instance at a time."
	// haCopyPoolMismatch is the enable door's 409 when an existing
	// manifest names another pool (only an operator's store-mode write can
	// cause it).
	haCopyPoolMismatch = "this app's instance setup doesn't match its high availability setting. Contact support."
)

// haPoolNotAllowedCode is the pool gate's machine-readable code, beside the
// sentence the way the sidecar pause carries "sidecars-paused". Not copy:
// fixed now.
const haPoolNotAllowedCode = "ha-pool-not-allowed"

// haDocsURL is the high availability docs page the create form links to.
const haDocsURL = "https://carlosframework.com/docs/high-availability"
