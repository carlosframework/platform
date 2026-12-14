package edge

import "time"

// HostAssets is one hostname's asset-cache answer (edge asset cache design
// §4.1, §4.2): the one app that owns everything served under the name, the
// URL path prefixes its serving builds declare, the instance's asset
// generation, and the host's authority time. At is the last moment the home
// box knew every input of the catch decision for the host was complete and
// applied; a reader serves nothing for a host whose At is over an hour old.
//
// Primary is the primary route hostname the decision was made for: the host
// itself for a route's own name, the alias's target for an alias. The home
// box compares it with the route its own route snapshot serves the request
// with, so a policy snapshot and a route snapshot that disagree about which
// route a name belongs to fill nothing (design §5.3, plan 3 drift D4). It is
// published as the block's additive "primary" field; a block from an older
// publisher leaves it empty.
//
// Sizes are the image sizes a page may ask for without a signature (edge
// image resize spec §4): the sorted union over the same builds as Paths.
// Only the box with the route fills them, from its own policy; they are not
// in the edges files, so a far edge's are always empty.
//
// A far edge builds these from the edges files it folds; the home box builds
// them from its own registry through LocalAssets.
type HostAssets struct {
	Account, App string
	Paths        []string
	Sizes        []int
	Gen          string
	At           time.Time
	Primary      string
}

// LocalAssets is the home box's own view (design §4.2: "a box serves and
// fills its own routes' caught paths under the same rule, against its own
// confirmed time"). It is declared here for the reason Activator is:
// internal/host implements it and imports this package, never the reverse.
//
// For answers for a hostname this box serves, with the one-hour freshness
// rule already applied, so false means "catch nothing for this host now".
// Declared reports whether build's declared paths hold a prefix of path for
// the app host belongs to; it never reads the bucket, and a build whose
// declaration the box has not read answers false.
type LocalAssets interface {
	For(host string) (HostAssets, bool)
	Declared(host, build, path string) bool
}

// assetDeclarations is an optional LocalAssets method for the page cache
// (edge page cache plan 1 Task 7, P2-9 and R2-5): whether build of
// account/app (the serving route's owner and build, as the edge's route
// snapshot holds them) declares an asset prefix of path, whatever the
// route's AssetsOff says. known is false when the answer is not held yet;
// the page cache then bypasses. It never reads storage on the caller's goroutine.
// internal/host's policy implements it; a LocalAssets that does not leaves
// every declaration unknown, and so no page eligible.
type assetDeclarations interface {
	DeclaresPrefix(account, app, build, path string) (declared, known bool)
}
