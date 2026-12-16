package edge

// Task 2: the store door — the ACL is the whole security story, so it is
// tested as a matrix BEFORE any HTTP shape exists: every key class from the
// spec's #73 inventory × operation × own/other tenancy, with the exact keys a
// real box uses. A row that flips here is a tenancy breach, not a test nit.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/edgerules"
	"github.com/carlosframework/platform/internal/plans"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/seeds"
	"github.com/carlosframework/platform/internal/signin"
	"time"
)

// The two identities every row is judged against: fleet "pi" owned by account
// sqid "ab12". "OTHER"/"zz99" is any other tenant.
const (
	testSqid  = "ab12"
	testFleet = "pi"
)

type aclOp int

const (
	opRead aclOp = iota
	opWrite
	opDelete
)

func (o aclOp) String() string {
	switch o {
	case opRead:
		return "read"
	case opWrite:
		return "write"
	default:
		return "delete"
	}
}

// aclAllows is the door's decision for one (key, op), canonicalization
// included — exactly the order the handler runs it in: canonicalKey first, so
// a traversal key is refused before any ACL string ever sees it.
func aclAllows(key string, op aclOp) bool {
	k, ok := canonicalKey(key)
	if !ok {
		return false
	}
	if op == opRead {
		return aclRead(testSqid, testFleet, k)
	}
	return aclWrite(testSqid, testFleet, k)
}

func TestEntitlementsAreNotReadableThroughTheEdgeDoor(t *testing.T) {
	for _, key := range []string{
		"store/entitlements/" + testSqid + ".json",
		"store/entitlements/other.json",
		"accounts/" + testSqid + "/../../store/entitlements/" + testSqid + ".json",
		"apps/" + testSqid + "/../../store/entitlements/" + testSqid + ".json",
	} {
		for _, op := range []aclOp{opRead, opWrite, opDelete} {
			if aclAllows(key, op) {
				t.Errorf("%s allowed for %q", op, key)
			}
		}
	}
	for _, prefix := range []string{"store/", "store/entitlements/", "store/entitlements/" + testSqid} {
		if _, ok := aclListScope(testSqid, testFleet, prefix); ok {
			t.Errorf("listing allowed for %q", prefix)
		}
		if aclDir(testSqid, testFleet, prefix) {
			t.Errorf("directory visible: %q", prefix)
		}
	}
}

func TestStoreDoorACLMatrix(t *testing.T) {
	rows := []struct {
		key  string
		op   aclOp
		want bool
		why  string
	}{
		// --- the shared platform reads the spec allowlists (F3, F7) ---
		{"control/serial", opRead, true, "the 2s convergence poll"},
		{"control/serial", opWrite, false, "a box must never bump the platform serial"},
		{"control/serial", opDelete, false, "nor delete it"},
		{"bootstrap/carlos", opRead, true, "F7: the sanctioned self-update path"},
		{"bootstrap/carlos", opWrite, false, "a box must never publish the platform binary"},
		{"control/serial2", opRead, false, "the allowlist is exact, not a prefix"},
		{"control/", opRead, false, "no listing-shaped key stands in for the allowlist"},
		{"bootstrap/carlos.sig", opRead, false, "exact key only"},
		{"control/system/router/stable.json", opRead, true, "the platform channel pointer (system update spec §3)"},
		{"control/system/router/canary.json", opRead, true, "…and the canary one"},
		{"control/system/router/stable.json", opWrite, false, "a box never writes a pointer"},
		{"control/system/router", opRead, false, "the pointer shape is exactly three segments ending .json"},
		{"control/system/router/stable.json/x", opRead, false, "…not four"},
		{"control/system/router/stable.txt", opRead, false, "…and .json"},
		{"bootstrap/router/v0.18.0/carlos-linux-arm64", opRead, true, "a mirrored platform artifact"},
		{"bootstrap/router/v0.18.0/carlos-linux-arm64", opWrite, false, "a box must never publish the platform binary"},
		{"bootstrap/router/v0.18.0", opRead, false, "the artifact shape is exactly three segments"},
		{"bootstrap/router/v0.18.0/a/b", opRead, false, "…not four"},
		{"bootstrap/router.sig", opRead, false, "nothing else under bootstrap/"},
		{"bootstrap/router/../../x", opRead, false, "traversal is refused by canonicalKey before the ACL"},
		{"control/system/../serial", opRead, false, "…on both prefixes"},
		{release.LayoutIntentKey(), opRead, true, "every box needs the fleet's layout intent to converge"},
		{release.LayoutIntentKey(), opWrite, false, "a box must never author the fleet's layout intent"},
		{release.LayoutIntentKey(), opDelete, false, "nor delete it"},
		{"control/layout.json2", opRead, false, "the allowlist is exact, not a prefix"},

		// --- own account estate ---
		// The account manifest is accounts/<sqid>/account.json
		// (domains.AccountManifestKey), NOT accounts/<sqid>.json: a box that
		// cannot read it sees zero accounts, and provision.Reconcile then
		// retires every provisioned route on the box.
		{"accounts/ab12/account.json", opRead, true, "own account manifest"},
		{"accounts/zz99/account.json", opRead, false, "another tenant's account manifest"},
		{"accounts/ab12/account.json", opWrite, false, "reads only, even of its own account"},
		{"accounts/ab12.json", opRead, false, "the manifest is a directory deeper; this key is not the account"},
		{"accounts/ab12x/account.json", opRead, false, "sqid prefix must not match a longer sqid"},
		{"accounts/ab12", opRead, false, "the account prefix itself is not an object"},
		{"apps/ab12/web/channels/stable.json", opRead, true, "own app channel pointer"},
		{"apps/ab12/web/releases/v1.2.3/manifest.json", opRead, true, "own release manifest"},
		{"apps/ab12/web/releases/v1.2.3/app.tar.gz", opRead, true, "own artifact (F8: streamed, not presigned)"},
		{"apps/ab12/web/config/production.json", opRead, true, "own config bundle"},
		{"apps/ab12/web/restart-gen.json", opRead, true, "own restart generation"},
		{"apps/ab12/web/channels/stable.json", opWrite, false, "a box never promotes"},
		{"apps/ab12/web/releases/v1.2.3/app.tar.gz", opDelete, false, "retention is not a box's job (F6)"},

		// --- own account's app LOGS: the second (and only other) write scope ---
		// applog.ChunkKey's shape, which is what logshipLoop PUTs and what its
		// hourly prune DELETEs. The rows below the allows are the regression
		// pins that keep this from becoming a blanket apps/<sqid>/** grant.
		{"apps/ab12/web/logs/box-a/2026081108/0000000000000001-42.jsonl.gz", opWrite, true, "own app's log chunk"},
		{"apps/ab12/web/logs/box-a/2026081108/0000000000000001-42.jsonl.gz", opDelete, true, "logship prunes its own subtree hourly"},
		{"apps/ab12/web/logs/box-a/2026081108/0000000000000001-42.jsonl.gz", opRead, true, "reads already covered by the app estate"},
		{"apps/zz99/web/logs/box-a/2026081108/x.jsonl.gz", opWrite, false, "another account's app logs"},
		{"apps/zz99/web/logs/box-a/2026081108/x.jsonl.gz", opDelete, false, "nor delete them"},
		{"apps/ab12x/web/logs/box-a/x.jsonl.gz", opWrite, false, "sqid prefix must not match a longer sqid"},
		{"apps/ab12/web/instances/h.example.json", opWrite, false, "REGRESSION: the logs grant must not mint instance records"},
		{"apps/ab12/web/config/production.json", opWrite, false, "REGRESSION: nor rewrite config"},
		{"apps/ab12/web/restart-gen.json", opWrite, false, "REGRESSION: nor request its own restarts"},
		{"apps/ab12/web/releases/v1.2.3/manifest.json", opWrite, false, "REGRESSION: nor publish a release"},
		{"apps/ab12/logs/box-a/x.jsonl.gz", opWrite, false, "logs must sit under an app segment, not the account root"},
		{"apps/ab12/web/logs", opWrite, false, "the logs prefix itself is not an object"},
		{"apps/ab12/web/logs/", opWrite, false, "nor is the bare prefix with a slash"},
		{"apps/ab12/web/channels/logs/stable.json", opWrite, false, "\"logs\" deeper in the key grants nothing"},
		{"apps/ab12/weblogs/box-a/x.jsonl.gz", opWrite, false, "the segment is logs/, not a suffix of the app name"},
		{"apps/ab12/web/logs/../../zz99/web/logs/x.jsonl.gz", opWrite, false, "traversal out of the logs subtree"},
		{"apps/ab12/web/logs/../channels/stable.json", opWrite, false, "traversal out of logs into channels"},

		// --- sibling chunk families (errors-and-analytics spec §3.2) ---
		{"apps/ab12/web/errors/box-a/2026090710/0000000000000001-42.jsonl.gz", opWrite, true, "own app's error chunk"},
		{"apps/ab12/web/errors/box-a/2026090710/0000000000000001-42.jsonl.gz", opDelete, true, "errship prunes its own subtree hourly"},
		{"apps/ab12/web/analytics/box-a/days/2026-09-07.json", opWrite, true, "own app's analytics day file"},
		{"apps/zz99/web/errors/box-a/x.jsonl.gz", opWrite, false, "another account's error chunks"},
		{"apps/ab12/errors/box-a/x.jsonl.gz", opWrite, false, "errors must sit under an app segment"},
		{"apps/ab12/web/errors", opWrite, false, "the bare family segment is not a chunk"},
		{"apps/ab12/web/errors/", opWrite, false, "nor with a slash"},
		{"apps/ab12/web/other/box-a/x.jsonl.gz", opWrite, false, "the family list is exact: logs, errors, analytics"},
		{"apps/ab12/web/channels/errors/stable.json", opWrite, false, "\"errors\" deeper in the key grants nothing"},
		{"apps/ab12/web/errorsx/box-a/x.jsonl.gz", opWrite, false, "the segment is errors/, not a prefix of a longer name"},

		// --- own account's promotion records (settings spec §4.1, ruling R17) ---
		// Signed digests of the account's own builds, which HeldAuthorized
		// reads on a fleet box. One shape, exactly five segments; nothing else
		// under releases/ and never a write.
		{"releases/ab12/web/promoted/v1.2.3", opRead, true, "own account's promotion record"},
		{"releases/zz99/web/promoted/v1.2.3", opRead, false, "another account's promotion record"},
		{"releases/ab12x/web/promoted/v1.2.3", opRead, false, "sqid must match exactly, not as a prefix"},
		{"releases/ab12/web/promoted/v1.2.3/x", opRead, false, "a sixth segment"},
		{"releases/ab12/web/promoted", opRead, false, "a missing version"},
		{"releases/ab12/web/promoted/", opRead, false, "an empty version"},
		{"releases/ab12/pointer-digests", opRead, false, "the account's digest marker is not granted"},
		{"releases/ab12/web/other/v1.2.3", opRead, false, "segment 3 is exactly promoted"},
		{"releases/ab12/Web!/promoted/v1.2.3", opRead, false, "an invalid app"},
		{"releases/ab12/web/promoted/v1~bad", opRead, false, "an invalid version"},
		{"releases/ab12/web/promoted/v1.2.3", opWrite, false, "a box never writes a promotion record"},
		{"releases/ab12/web/promoted/v1.2.3", opDelete, false, "nor deletes one"},
		{"releases/ab12/web/promoted/../../zz99/web/promoted/v1", opRead, false, "traversal out of own account"},

		// --- own account's operator policy (instance sizes and egress spec
		// §4.3): exactly control/app-policy/<own sqid>/<valid app>.json, read
		// only. Console-only write: aclWrite never answers true for it ---
		{"control/app-policy/" + testSqid + "/web.json", opRead, true, "the box's own app's operator policy (spec §4.3)"},
		{"control/app-policy/" + testSqid + "/web.json", opWrite, false, "operator-only: a box never writes it"},
		{"control/app-policy/" + testSqid + "/web.json", opDelete, false, "nor deletes it"},
		{"control/app-policy/zzz/web.json", opRead, false, "another account's policy"},
		{"control/app-policy/zzz/web.json", opWrite, false, "nor writes another account's"},
		{"control/app-policy/" + testSqid + "/web.json/x", opRead, false, "exact shape only"},
		{"control/app-policy/" + testSqid + "/Web!.json", opRead, false, "a valid app name only"},
		{"control/app-policy/" + testSqid + "/web.txt", opRead, false, "a .json object only"},
		{"control/app-policy/" + testSqid + "/.json", opRead, false, "an empty app name"},
		{"control/app-policy/" + testSqid, opRead, false, "the account directory is not an object"},
		{"control/app-policy/" + testSqid + "x/web.json", opRead, false, "sqid must not prefix-match"},
		{"control/app-policy/" + testSqid + "/../zzz/web.json", opRead, false, "traversal out of own account"},

		// --- other tenants ---
		{"apps/zz99/web/channels/stable.json", opRead, false, "another account's app"},
		{"apps/ab12x/web/channels/stable.json", opRead, false, "sqid prefix must not match a longer sqid"},
		{"apps/ab1/web/channels/stable.json", opRead, false, "nor a shorter one"},
		{"apps/ab12", opRead, false, "the account prefix itself is not an object"},

		// --- own fleet corner: the only writable place there is ---
		{"fleets/pi/bindings/app.example.json", opRead, true, "the binding takeover guard reads before it CASes"},
		{"fleets/pi/bindings/app.example.json", opWrite, true, "fleet bindings are the box's own message"},
		{"fleets/pi/status/boxes/box-a.json", opWrite, true, "own heartbeat"},
		{"fleets/pi/metrics/boxes/box-a/raw/1699.json", opWrite, true, "own metrics"},
		{"fleets/pi/metrics/boxes/box-a/raw/1699.json", opDelete, true, "own 48h metrics prune"},
		{"fleets/other/status/boxes/box-a.json", opRead, false, "another fleet's corner"},
		{"fleets/other/status/boxes/box-a.json", opWrite, false, "and it cannot write there"},
		{"fleets/other/status/boxes/box-a.json", opDelete, false, "nor delete there"},
		{"fleets/pix/status/boxes/box-a.json", opWrite, false, "fleet prefix must not match a longer fleet name"},
		// #966: a door box's config acks go into its own corner; the
		// platform-root control/config-ack/ stays closed to every box (a
		// fleet credential there could forge another tenant's ack).
		{"fleets/pi/control/config-ack/box-a/app.example.com.json", opWrite, true, "own config ack, in the fleet corner"},
		{"fleets/pi/control/config-ack/box-a/app.example.com.json", opRead, true, "the ack writer reads before it CASes"},
		{"fleets/pi/control/config-ack/box-a/app.example.com.json", opDelete, true, "root's blind ack write deletes, then creates"},
		{"fleets/other/control/config-ack/box-a/app.example.com.json", opDelete, false, "nor deletes another fleet's ack"},
		{"control/config-ack/box-a/app.example.com.json", opWrite, false, "#966: never the platform-root ack"},
		{"control/config-ack/box-a/app.example.com.json", opRead, false, "#966: nor read one"},
		{"fleets/other/control/config-ack/box-a/app.example.com.json", opWrite, false, "nor another fleet's ack"},
		{"fleets/pi", opWrite, false, "the fleet prefix itself is not an object"},

		// --- domains/ claims: never through aclRead (#215) — serveClaim
		// decides per claim body, own account and verified only (see
		// TestStoreDoorClaimsAreOwnAccountAndRedacted); console-only write ---
		{"domains/app.example.com.json", opRead, false, "claims are served by serveClaim, not the prefix ACL"},
		{"domains/app.example.com.json", opWrite, false, "boxes read claims, only the console writes them"},
		{"domains/app.example.com.json", opDelete, false, "nor delete them"},
		{"domains", opRead, false, "an object AT the bare name, not the claims prefix"},

		// --- the self-serve storage entitlement is console-only (#381) ---
		// store/entitlements/<sqid>.json carries the applicant's note, the
		// deciding operator's address and the decline REASON — an operator's
		// commentary about a tenant. It lives outside accounts/ precisely so
		// that no fleet credential can read it; had it gone to the obvious
		// accounts/<sqid>/store.json, the account's own boxes could.
		{"store/entitlements/" + testSqid + ".json", opRead, false, "a box never reads its account's entitlement, own sqid or not"},
		{"store/entitlements/zz99.json", opRead, false, "still less another account's"},
		{"store/entitlements/" + testSqid + ".json", opWrite, false, "and never writes one"},
		{"store/entitlements/" + testSqid + ".json", opDelete, false, "nor deletes one"},
		{"store/", opRead, false, "no listing-shaped key reaches the prefix either"},
		{"store", opRead, false, "nor an object at the bare name"},

		// --- shapes canonicalKey must kill before the ACL is consulted ---
		{"apps/ab12/../zz99/web/channels/stable.json", opRead, false, "traversal out of own account"},
		{"fleets/pi/../other/status/boxes/box-a.json", opWrite, false, "traversal out of own fleet"},
		{"../etc/passwd", opRead, false, "traversal below the keyspace"},
		{"/control/serial", opRead, false, "leading slash"},
		{"apps//ab12/web/channels/stable.json", opRead, false, "empty segment"},
		{"apps/ab12/./web/channels/stable.json", opRead, false, "dot segment"},
		{"", opRead, false, "empty key"},
	}
	for _, row := range rows {
		got := aclAllows(row.key, row.op)
		if got != row.want {
			t.Errorf("acl %s %q = %v, want %v (%s)", row.op, row.key, got, row.want, row.why)
		}
	}
}

// TestAclReadLayoutIntentNeedsBothIdentities pins the same empty-sqid,
// empty-fleet guard aclRead already applies to every other key: an
// authenticated identity is required before the allowlist is even
// consulted, so a request that never resolved a fleet row cannot read the
// layout intent either.
func TestAclReadLayoutIntentNeedsBothIdentities(t *testing.T) {
	key := release.LayoutIntentKey()
	if !aclRead(testSqid, testFleet, key) {
		t.Errorf("aclRead(%q, %q, %q) = false, want true", testSqid, testFleet, key)
	}
	if aclRead("", testFleet, key) {
		t.Errorf("aclRead(\"\", %q, %q) = true, want false", testFleet, key)
	}
	if aclRead(testSqid, "", key) {
		t.Errorf("aclRead(%q, \"\", %q) = true, want false", testSqid, key)
	}
	if aclWrite(testSqid, testFleet, key) {
		t.Errorf("aclWrite(%q, %q, %q) = true, want false", testSqid, testFleet, key)
	}
}

// TestCanonicalKeyRefusesShapes pins the pre-ACL gate on its own: the ACL is
// prefix-string exact, which is only safe because nothing that could re-point
// a prefix ever reaches it.
func TestCanonicalKeyRefusesShapes(t *testing.T) {
	bad := []string{
		"",
		"/apps/ab12/x",
		"apps//ab12/x",
		"apps/ab12/../zz99/x",
		"..",
		"../x",
		"apps/ab12/x/..",
		"apps/./ab12/x",
		"apps/ab12/x/",
		"apps/ab12/\x00x",
		"apps/ab12/x\ny",
		strings.Repeat("a", 1025),
	}
	for _, k := range bad {
		if got, ok := canonicalKey(k); ok {
			t.Errorf("canonicalKey(%q) = (%q, true), want refused", k, got)
		}
	}
	good := []string{
		"control/serial",
		"bootstrap/carlos",
		"accounts/ab12.json",
		"apps/ab12/web/releases/v1.2.3/app.tar.gz",
		"fleets/pi/bindings/app.example.json",
		strings.Repeat("a", 1024),
	}
	for _, k := range good {
		got, ok := canonicalKey(k)
		if !ok || got != k {
			t.Errorf("canonicalKey(%q) = (%q, %v), want (%q, true)", k, got, ok, k)
		}
	}
}

// TestACLListScope: a listing is scope-MAPPED, never scope-checked — asking
// for "apps/" gets you your own account's subtree, not a refusal, because
// that is what makes an unmodified release.Store caller work through the door.
func TestACLListScope(t *testing.T) {
	cases := []struct {
		prefix string
		want   string
		ok     bool
	}{
		{"apps/", "apps/ab12/", true},
		{"apps", "apps/ab12/", true},
		{"apps/ab12", "apps/ab12/", true},
		{"apps/ab12/", "apps/ab12/", true},
		{"apps/ab12/web/releases/", "apps/ab12/web/releases/", true},
		{"apps/zz99/", "", false},
		{"apps/ab1", "", false},
		{"apps/ab12x/", "", false},
		{"accounts/", "accounts/", true},
		{"accounts", "accounts/", true},
		{"accounts/zz99.json", "", false},
		// DELIBERATE, and the trap worth naming: aclDir is STRICTER than
		// aclRead here. aclRead admits accounts/<own-sqid>/** as an object
		// read, but the listing scope map admits only the bare, SHARED
		// accounts/ prefix — a caller narrowing its listing to its own
		// account directory is refused. That is not an oversight to "fix":
		// every real caller of this prefix lists accounts/ whole
		// (provision.knownAccounts, domains.Reconcile, console.materialize)
		// and takes the per-tenant filter serveListing applies, so a
		// per-tenant mapping row here would widen the scope map for no
		// caller. If one ever appears, adding the row is the deliberate act
		// this pin makes visible.
		{"accounts/" + testSqid + "/", "", false},
		{"accounts/" + testSqid, "", false},
		// domains/ (#151): the OTHER shared scope — every claim is
		// cross-tenant-readable, so (unlike apps/ and fleets/) there is no
		// per-tenant subtree to narrow into; only the bare prefix maps.
		{"domains/", "domains/", true},
		{"domains", "domains/", true},
		{"domains/app.example.com.json", "", false},
		{"fleets/", "fleets/pi/", true},
		{"fleets/pi/status/boxes/", "fleets/pi/status/boxes/", true},
		{"fleets/other/", "", false},
		{"control/", "", false},
		{"bootstrap/", "", false},
		{"", "", false},
		{"status/", "", false},
		// #966: the platform-root snapshots are every platform box's
		// hostnames and backends; a fleet box never lists them.
		{"status/boxes/", "", false},
		{"status/boxes", "", false},
		{"control/config-ack/", "", false},
	}
	for _, c := range cases {
		got, ok := aclListScope(testSqid, testFleet, c.prefix)
		if got != c.want || ok != c.ok {
			t.Errorf("aclListScope(%q) = (%q, %v), want (%q, %v)", c.prefix, got, ok, c.want, c.ok)
		}
	}
}

// TestACLDirIsPerTenant pins the ListDirs predicate on its own. A child
// prefix cannot be judged by aclRead (it is a directory, not an object), and
// judging it by "is it under the prefix we listed" would enumerate every
// account on the platform the moment accounts/ is listed.
func TestACLDirIsPerTenant(t *testing.T) {
	cases := map[string]bool{
		"accounts/" + testSqid + "/":       true,
		"accounts/zz99/":                   false,
		"accounts/" + testSqid + "x/":      false,
		"accounts/":                        false,
		"apps/" + testSqid + "/web/":       true,
		"apps/zz99/web/":                   false,
		"apps/" + testSqid + "x/web/":      false,
		"fleets/" + testFleet + "/status/": true,
		"fleets/other/status/":             false,
		"fleets/" + testFleet + "x/y/":     false,
		"control/":                         false,
		// domains/ (#215): no longer a shared read scope; claims are flat
		// and serveClaimListing answers dirs with nothing.
		"domains/anything/": false,
	}
	for dir, want := range cases {
		if got := aclDir(testSqid, testFleet, dir); got != want {
			t.Errorf("aclDir(%q) = %v, want %v", dir, got, want)
		}
	}
}

// The promotion-record grant (ruling R17) is a read of one exact object
// shape: no prefix under releases/ maps to a listing scope or shows as a
// directory, the box's own account's included.
func TestPromotionRecordsAreNotListable(t *testing.T) {
	for _, prefix := range []string{
		"releases/",
		"releases",
		"releases/" + testSqid + "/",
		"releases/" + testSqid + "/web/",
		"releases/" + testSqid + "/web/promoted/",
		"releases/" + testSqid + "/web/promoted",
	} {
		if got, ok := aclListScope(testSqid, testFleet, prefix); ok {
			t.Errorf("aclListScope(%q) = (%q, true), want refused", prefix, got)
		}
		if aclDir(testSqid, testFleet, strings.TrimSuffix(prefix, "/")+"/") {
			t.Errorf("aclDir(%q) = true, want false", prefix)
		}
	}
	key := "releases/" + testSqid + "/web/promoted/v1"
	if aclRead("", testFleet, key) || aclRead(testSqid, "", key) {
		t.Errorf("aclRead(%q) without both identities = true, want false", key)
	}
}

// ---- handler tests ------------------------------------------------------

// The credentials every handler test runs with: a fleet channel
// "<fleet>/<label>" whose token hash sits in the hub's dynamic table (the
// registry-backed source), alongside a STATIC client which must never open
// this door.
const (
	testChannel     = testFleet + "/box-a"
	testToken       = "box-a-bearer-token"
	staticName      = "hq"
	staticToken     = "static-client-token"
	ownKey          = "apps/" + testSqid + "/web/channels/stable.json"
	ownFleetKey     = "fleets/" + testFleet + "/status/boxes/box-a.json"
	otherAccountKey = "apps/zz99/web/channels/stable.json"
)

// newTestDoor builds a door over a DirStore with the identities above — the
// same wiring edge.go does in production (hub + the edge's own store handle +
// the reload-time fleet→account snapshot).
func newTestDoor(t *testing.T) (*storeDoor, *release.DirStore) {
	t.Helper()
	hub := NewTunnelHub("tunnel.test", map[string]string{staticName: staticToken})
	hub.SetDynamicAuth(map[string]string{testChannel: sha256Hex(testToken)})
	store := release.NewDirStore(t.TempDir())
	return &storeDoor{hub: hub, store: store, fleetAccount: func(fleet string) (string, bool) {
		if fleet == testFleet {
			return testSqid, true
		}
		return "", false
	}}, store
}

// doorReq builds a request with the given credentials; an empty token sends
// no Authorization header at all, an empty name no Carlos-Tunnel-Name.
func doorReq(method, target, name, token, body string) *http.Request {
	var r *http.Request
	if body == "" {
		r = httptest.NewRequest(method, target, nil)
	} else {
		r = httptest.NewRequest(method, target, strings.NewReader(body))
	}
	if name != "" {
		r.Header.Set("Carlos-Tunnel-Name", name)
	}
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	return r
}

// doorDo runs one correctly authenticated request through the door.
func doorDo(d *storeDoor, method, target, body string, hdr map[string]string) *httptest.ResponseRecorder {
	r := doorReq(method, target, testChannel, testToken, body)
	for k, v := range hdr {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	d.ServeHTTP(w, r)
	return w
}

func seedObject(t *testing.T, s *release.DirStore, key, body string) string {
	t.Helper()
	etag, err := s.Put(context.Background(), key, []byte(body), "")
	if err != nil {
		t.Fatalf("seed %s: %v", key, err)
	}
	return etag
}

func TestStoreDoorGetServesOwnEstate(t *testing.T) {
	d, store := newTestDoor(t)
	etag := seedObject(t, store, ownKey, `{"version":"v1"}`)
	seedObject(t, store, "control/serial", "42")
	seedObject(t, store, "bootstrap/carlos", "ELF...")
	seedObject(t, store, "control/system/router/stable.json", `{"payload":"x"}`)
	seedObject(t, store, "bootstrap/router/v1/carlos-linux-arm64", "ELF")

	for _, key := range []string{ownKey, "control/serial", "bootstrap/carlos", "control/system/router/stable.json", "bootstrap/router/v1/carlos-linux-arm64"} {
		w := doorDo(d, "GET", "/store/o/"+key, "", nil)
		if w.Code != http.StatusOK {
			t.Fatalf("GET %s = %d, want 200", key, w.Code)
		}
	}
	w := doorDo(d, "GET", "/store/o/"+ownKey, "", nil)
	if got := w.Body.String(); got != `{"version":"v1"}` {
		t.Errorf("body = %q, want the stored object", got)
	}
	if got := w.Header().Get("ETag"); got != etag {
		t.Errorf("ETag = %q, want the backing store's %q (etags are opaque, passed through)", got, etag)
	}
}

// TestStoreDoorCASRoundTrip pins F4 on the wire: there is no unconditional
// Put, a lost race is 412, and a won race hands back the new etag.
func TestStoreDoorCASRoundTrip(t *testing.T) {
	d, store := newTestDoor(t)
	path := "/store/o/" + ownFleetKey

	if w := doorDo(d, "PUT", path, "first", nil); w.Code != http.StatusBadRequest {
		t.Fatalf("PUT with no precondition = %d, want 400 (the Store contract has no blind write)", w.Code)
	}
	if _, _, err := store.Get(context.Background(), ownFleetKey); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a refused PUT still created the object")
	}
	if w := doorDo(d, "PUT", path, "x", map[string]string{"If-Match": "abc", "If-None-Match": "*"}); w.Code != http.StatusBadRequest {
		t.Errorf("PUT with both preconditions = %d, want 400", w.Code)
	}

	w := doorDo(d, "PUT", path, "first", map[string]string{"If-None-Match": "*"})
	if w.Code != http.StatusOK {
		t.Fatalf("create-only PUT = %d, want 200", w.Code)
	}
	e1 := w.Header().Get("ETag")
	if e1 == "" {
		t.Fatal("create-only PUT returned no ETag")
	}
	if w := doorDo(d, "PUT", path, "again", map[string]string{"If-None-Match": "*"}); w.Code != http.StatusPreconditionFailed {
		t.Errorf("create-only PUT over an existing object = %d, want 412", w.Code)
	}
	if w := doorDo(d, "PUT", path, "stale", map[string]string{"If-Match": "0000"}); w.Code != http.StatusPreconditionFailed {
		t.Errorf("replace-only PUT with a stale etag = %d, want 412", w.Code)
	}
	w2 := doorDo(d, "PUT", path, "second", map[string]string{"If-Match": e1})
	if w2.Code != http.StatusOK {
		t.Fatalf("replace-only PUT with the fresh etag = %d, want 200", w2.Code)
	}
	if e2 := w2.Header().Get("ETag"); e2 == "" || e2 == e1 {
		t.Errorf("ETag after replace = %q, want a new one (was %q)", e2, e1)
	}
	body, _, err := store.Get(context.Background(), ownFleetKey)
	if err != nil || string(body) != "second" {
		t.Fatalf("stored body = %q, %v; want \"second\"", body, err)
	}
}

func TestStoreDoorDeleteIsScopedAndIdempotent(t *testing.T) {
	d, store := newTestDoor(t)
	seedObject(t, store, ownFleetKey, "{}")
	seedObject(t, store, ownKey, "{}")

	for i := 0; i < 2; i++ {
		if w := doorDo(d, "DELETE", "/store/o/"+ownFleetKey, "", nil); w.Code != http.StatusNoContent {
			t.Fatalf("DELETE own fleet key (attempt %d) = %d, want 204", i+1, w.Code)
		}
	}
	if w := doorDo(d, "DELETE", "/store/o/"+ownKey, "", nil); w.Code != http.StatusNotFound {
		t.Fatalf("DELETE a release object = %d, want 404 (retention is not a box's job)", w.Code)
	}
	if _, _, err := store.Get(context.Background(), ownKey); err != nil {
		t.Fatalf("the refused DELETE removed the object anyway: %v", err)
	}
}

// TestStoreDoorRefusalsAreByteIdentical is the spec's central security
// invariant: bad auth, a static (non-fleet) name, another tenant's key, a
// missing in-scope key and a malformed key must be INDISTINGUISHABLE — same
// status, same headers, same bytes — or the door becomes a keyspace oracle.
func TestStoreDoorRefusalsAreByteIdentical(t *testing.T) {
	d, store := newTestDoor(t)
	seedObject(t, store, otherAccountKey, "someone else's")
	seedObject(t, store, "fleets/other/status/boxes/box-a.json", "another fleet's")
	// Seeded so the account-manifest row below refuses a key that really
	// EXISTS: the refusal must not be distinguishable from the missing-key
	// one, which is only proved against an object that is actually there.
	seedObject(t, store, "accounts/zz99/account.json", "another tenant's account")

	req := func(name, token, method, target string) *http.Request {
		return doorReq(method, target, name, token, "")
	}
	cases := map[string]*http.Request{
		"wrong token":          req(testChannel, "not-the-token", "GET", "/store/o/"+ownKey),
		"no auth at all":       req("", "", "GET", "/store/o/"+ownKey),
		"static name + token":  req(staticName, staticToken, "GET", "/store/o/control/serial"),
		"unknown fleet":        req("nosuch/box", testToken, "GET", "/store/o/control/serial"),
		"other account's key":  req(testChannel, testToken, "GET", "/store/o/"+otherAccountKey),
		"other fleet's key":    req(testChannel, testToken, "GET", "/store/o/fleets/other/status/boxes/box-a.json"),
		"missing in-scope key": req(testChannel, testToken, "GET", "/store/o/apps/"+testSqid+"/web/nope.json"),
		"traversal key":        req(testChannel, testToken, "GET", "/store/o/apps/"+testSqid+"/../zz99/x"),
		"empty key":            req(testChannel, testToken, "GET", "/store/o/"),
		"write out of scope":   req(testChannel, testToken, "DELETE", "/store/o/"+otherAccountKey),
		"list out of scope":    req(testChannel, testToken, "GET", "/store/list?prefix=apps/zz99/"),
		"unknown path":         req(testChannel, testToken, "GET", "/store/nope"),
		"wrong method":         req(testChannel, testToken, "POST", "/store/o/"+ownKey),
		// The two classes Task 2 deferred. The account manifest is the key a
		// tenant-enumeration probe would reach for FIRST (accounts/<sqid>/
		// account.json is the one object whose presence answers "does this
		// account exist"), and /store/dirs is the whole second listing route
		// — its refusals were never pinned to the same shape as /store/list's.
		"other account's manifest": req(testChannel, testToken, "GET", "/store/o/accounts/zz99/account.json"),
		"dirs out of scope":        req(testChannel, testToken, "GET", "/store/dirs?prefix=accounts/zz99/"),
		"dirs of another fleet":    req(testChannel, testToken, "GET", "/store/dirs?prefix=fleets/other/"),
		"dirs unauthenticated":     req(testChannel, "not-the-token", "GET", "/store/dirs?prefix=fleets/"),
	}
	type shape struct {
		code   int
		header string
		body   string
	}
	var want *shape
	var wantName string
	for name, r := range cases {
		w := httptest.NewRecorder()
		d.ServeHTTP(w, r)
		got := shape{w.Code, fmt.Sprintf("%v", w.Header()), w.Body.String()}
		if got.code != http.StatusNotFound {
			t.Errorf("%s: status = %d, want 404", name, got.code)
		}
		if strings.Contains(got.body, testToken) || strings.Contains(got.header, testToken) {
			t.Errorf("%s: response echoes the bearer token", name)
		}
		if want == nil {
			g := got
			want, wantName = &g, name
			continue
		}
		if got != *want {
			t.Errorf("%q answers %+v but %q answers %+v — the two refusals are distinguishable", name, got, wantName, *want)
		}
	}
}

// TestDoorNeverServesCertMaterial is the permanent tripwire for the
// multi-region ingress design's central promise (bucket-writer-audit.md):
// control/certs/**, control/edge-mesh-key and the housekeeper's own lease
// object are NOT in aclRead's allowlist (compare the doc comment above
// aclRead — control/serial, bootstrap/carlos, domains/, accounts/<sqid>/,
// apps/<sqid>/, fleets/<fleet>/, control/system/<c>/<ch>.json,
// bootstrap/router/<v>/<asset>, and nothing else), so no fleet box can ever
// read a private key, an ACME account key, a challenge token or the
// housekeeper's coordination lock through this door, however it authenticates.
//
// It runs as an AUTHENTICATED fleet client (own sqid/fleet, real bearer
// token) — an unauthenticated 404 would prove nothing about the ACL — across
// all three verbs the door exposes on a single object (GET/PUT/DELETE) plus
// both listing verbs, and it proves the refusal is byte-identical whether the
// key exists in the backing store or not: two of the seven keys below are
// seeded with plausible cert bytes before the loop runs, the rest are left
// absent, and every response — seeded or not — is folded into the same
// byte-identical comparison TestStoreDoorRefusalsAreByteIdentical uses, so an
// existence oracle on cert material would fail exactly the same way a status
// mismatch would.
func TestDoorNeverServesCertMaterial(t *testing.T) {
	d, store := newTestDoor(t)

	// The real Task 4/5 key shapes (certsync.go's certKey naming: bare host,
	// the autocert account key, an HTTP-01 token response, a tls-alpn-01
	// token cert, a wildcard account key) plus the four other control/
	// entries the multi-region design reserves for the housekeeper alone
	// (bucket-writer-audit.md, "Not yet built" table): the mesh key, its
	// rotation successor (Task 2's dual-accept — control/edge-mesh-key.next,
	// mirrored only while a rotation is in flight, but readable through this
	// door at every other time too and refused just as hard), and the
	// housekeeper's own election lock.
	certKeys := []string{
		"control/certs/example.com",
		"control/certs/acme_account+key",
		"control/certs/wildcard-account.key",
		"control/certs/tok+http-01",
		"control/certs/example.com+token",
		"control/edge-mesh-key",
		"control/edge-mesh-key.next",
		"control/housekeeper-lease/lock.json",
		// The cert warm's outcome records (#299 §3e, internal/certwarm).
		// They carry no key material, so the leak they would be is not the
		// same one as the entries above — it is the EXISTENCE oracle this
		// test's identical-shape check is really about. A door that answered
		// differently for a record that exists would let anyone with a fleet
		// token enumerate which of the deployment's custom domains are
		// currently failing to get a certificate, tenant boundary and all.
		"control/cert-warm/example.com.json",
	}
	// Seed three of the nine with plausible-looking secret bytes: if the ACL
	// ever let a Get through, these are the ones that would leak real
	// material instead of a "not found" — and mixing seeded with unseeded
	// keys through the identical-shape check below is what proves the door
	// isn't just refusing absent keys, it's refusing to distinguish "exists"
	// from "doesn't" at all for this whole prefix. The mesh key and its
	// rotation successor are seeded as a pair, same secret shape, since a
	// leak of either is the same failure.
	seedObject(t, store, "control/certs/example.com", "-----BEGIN CERTIFICATE-----\nfake\n-----END CERTIFICATE-----")
	seedObject(t, store, "control/edge-mesh-key", "fake-mesh-shared-secret")
	seedObject(t, store, "control/edge-mesh-key.next", "fake-mesh-shared-secret")

	type shape struct {
		code   int
		header string
		body   string
	}
	var want *shape
	var wantName string
	check := func(name string, w *httptest.ResponseRecorder) {
		t.Helper()
		if w.Code != http.StatusNotFound {
			t.Errorf("%s: status = %d, want 404 — cert material must never transit the door", name, w.Code)
			return
		}
		if strings.Contains(w.Body.String(), "BEGIN CERTIFICATE") || strings.Contains(w.Body.String(), "fake-mesh-shared-secret") {
			t.Errorf("%s: response body carries seeded secret bytes", name)
		}
		got := shape{w.Code, fmt.Sprintf("%v", w.Header()), w.Body.String()}
		if want == nil {
			g := got
			want, wantName = &g, name
			return
		}
		if got != *want {
			t.Errorf("%q answers %+v but %q answers %+v — cert refusal is distinguishable from an ordinary refusal (existence oracle)", name, got, wantName, *want)
		}
	}

	for _, key := range certKeys {
		check("GET "+key, doorDo(d, "GET", "/store/o/"+key, "", nil))
		check("DELETE "+key, doorDo(d, "DELETE", "/store/o/"+key, "", nil))
		check("PUT "+key, doorDo(d, "PUT", "/store/o/"+key, "x", map[string]string{"If-None-Match": "*"}))
	}
	// The listing verbs: a fleet box must never enumerate the cert prefix
	// either, whether asking for objects (list) or child directories (dirs).
	check("list prefix=control/certs/", doorDo(d, "GET", "/store/list?prefix=control/certs/", "", nil))
	check("dirs prefix=control/certs/", doorDo(d, "GET", "/store/dirs?prefix=control/certs/", "", nil))

	// The seeded keys must still be untouched in the backing store — a
	// refused DELETE that quietly deleted anyway would be worse than a
	// refused DELETE that didn't.
	if _, _, err := store.Get(context.Background(), "control/certs/example.com"); err != nil {
		t.Errorf("the refused DELETE removed control/certs/example.com anyway: %v", err)
	}
	if _, _, err := store.Get(context.Background(), "control/edge-mesh-key"); err != nil {
		t.Errorf("the refused DELETE removed control/edge-mesh-key anyway: %v", err)
	}
}

// TestStoreDoorListScopeStripsOtherTenants: a listing is the easiest place to
// leak a neighbour, so every listing route is checked against a store that
// holds another account's and another fleet's objects.
func TestStoreDoorListScopeStripsOtherTenants(t *testing.T) {
	d, store := newTestDoor(t)
	seedObject(t, store, ownKey, "{}")
	seedObject(t, store, "apps/"+testSqid+"/web/releases/v1/manifest.json", "{}")
	seedObject(t, store, otherAccountKey, "{}")
	seedObject(t, store, "accounts/"+testSqid+"/account.json", "{}")
	seedObject(t, store, "accounts/zz99/account.json", "{}")
	seedObject(t, store, ownFleetKey, "{}")
	seedObject(t, store, "fleets/other/status/boxes/box-a.json", "{}")

	list := func(target string) []string {
		t.Helper()
		w := doorDo(d, "GET", target, "", nil)
		if w.Code != http.StatusOK {
			t.Fatalf("GET %s = %d, want 200", target, w.Code)
		}
		var out []string
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatalf("GET %s: decode %q: %v", target, w.Body.String(), err)
		}
		return out
	}
	for _, c := range []struct {
		target string
		want   []string
	}{
		{"/store/list?prefix=apps/", []string{ownKey, "apps/" + testSqid + "/web/releases/v1/manifest.json"}},
		{"/store/list?prefix=accounts/", []string{"accounts/" + testSqid + "/account.json"}},
		{"/store/list?prefix=fleets/", []string{ownFleetKey}},
		{"/store/list?prefix=apps/" + testSqid + "/web/releases/", []string{"apps/" + testSqid + "/web/releases/v1/manifest.json"}},
		{"/store/dirs?prefix=apps/", []string{"apps/" + testSqid + "/web/"}},
		{"/store/dirs?prefix=fleets/", []string{"fleets/" + testFleet + "/status/"}},
		// The regression that matters most on the dirs route: accounts/ is a
		// SHARED prefix, and ListDirs returns one child per account on the
		// platform. Filtering by "is it under the prefix we listed" is a
		// tautology there — the answer must be this tenant's own directory
		// and nothing else, with zz99 seeded above to prove it.
		{"/store/dirs?prefix=accounts/", []string{"accounts/" + testSqid + "/"}},
	} {
		got := list(c.target)
		if !slices.Equal(got, c.want) {
			t.Errorf("%s = %v, want %v", c.target, got, c.want)
		}
	}
	// An empty listing is [] on the wire, never null: the client decodes into
	// a []string either way, but null would invite a nil-vs-empty distinction
	// the Store contract does not have.
	w := doorDo(d, "GET", "/store/list?prefix=apps/"+testSqid+"/nosuchapp/", "", nil)
	if body := strings.TrimSpace(w.Body.String()); body != "[]" {
		t.Errorf("empty listing body = %q, want []", body)
	}
}

// doorOpCounter records how many store operations a request performed —
// enough to prove a refused request touches the bucket zero times.
type doorOpCounter struct {
	release.Store
	ops int
}

func (c *doorOpCounter) Get(ctx context.Context, key string) ([]byte, string, error) {
	c.ops++
	return c.Store.Get(ctx, key)
}

func (c *doorOpCounter) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	c.ops++
	return c.Store.Put(ctx, key, body, ifMatch)
}

func (c *doorOpCounter) List(ctx context.Context, prefix string) ([]string, error) {
	c.ops++
	return c.Store.List(ctx, prefix)
}

func (c *doorOpCounter) ListDirs(ctx context.Context, prefix string) ([]string, error) {
	c.ops++
	return c.Store.ListDirs(ctx, prefix)
}

func (c *doorOpCounter) Delete(ctx context.Context, key string) error {
	c.ops++
	return c.Store.Delete(ctx, key)
}

// TestStoreDoorAuthRunsExactlyOncePerRequest pins the invariant two ways: the
// handler contains exactly ONE call to VerifyDynamic (no path can skip it,
// none can pay for it twice — and the auth logic itself is never
// re-implemented here), and an unauthenticated request of any shape reaches
// the store zero times.
func TestStoreDoorAuthRunsExactlyOncePerRequest(t *testing.T) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "storedoor.go", nil, 0)
	if err != nil {
		t.Fatalf("parse storedoor.go: %v", err)
	}
	calls := 0
	ast.Inspect(f, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "VerifyDynamic" {
			calls++
		}
		return true
	})
	if calls != 1 {
		t.Errorf("storedoor.go calls VerifyDynamic %d times, want exactly 1 (one auth, one place)", calls)
	}

	d, _ := newTestDoor(t)
	counting := &doorOpCounter{Store: d.store}
	d.store = counting
	for _, r := range []*http.Request{
		doorReq("GET", "/store/o/"+ownKey, testChannel, "wrong", ""),
		doorReq("PUT", "/store/o/"+ownFleetKey, testChannel, "wrong", "x"),
		doorReq("DELETE", "/store/o/"+ownFleetKey, testChannel, "wrong", ""),
		doorReq("GET", "/store/list?prefix=apps/", testChannel, "wrong", ""),
		doorReq("GET", "/store/dirs?prefix=apps/", testChannel, "wrong", ""),
		doorReq("GET", "/store/o/"+ownKey, staticName, staticToken, ""),
		doorReq("GET", "/store/o/"+ownKey, "", "", ""),
	} {
		w := httptest.NewRecorder()
		d.ServeHTTP(w, r)
		if w.Code != http.StatusNotFound {
			t.Errorf("%s %s unauthenticated = %d, want 404", r.Method, r.URL, w.Code)
		}
	}
	if counting.ops != 0 {
		t.Errorf("unauthenticated requests performed %d store operation(s), want 0", counting.ops)
	}
}

// TestStoreDoorOnlyOnReservedHost drives the door through the EDGE, not
// directly: it must be unreachable on every host except the reserved tunnel
// hostname, exactly like tunnel registration — and it must not have swallowed
// /register on the way in.
func TestStoreDoorOnlyOnReservedHost(t *testing.T) {
	reg := openReg(t)
	if err := reg.UpsertFleet(registry.Fleet{Name: testFleet, Account: testSqid, Bucket: "pi-data"}); err != nil {
		t.Fatalf("UpsertFleet: %v", err)
	}
	if err := reg.AddFleetBox(registry.FleetBox{Fleet: testFleet, Label: "box-a", TokenHash: sha256Hex(testToken), Status: "active"}); err != nil {
		t.Fatalf("AddFleetBox: %v", err)
	}
	backend, _ := hostEchoBackend(t, "the app, not the door")
	if err := reg.Upsert(registry.Route{Host: "app.example", Kind: "service", Addr: backend.Listener.Addr().String(), Status: "ready"}); err != nil {
		t.Fatalf("upsert route: %v", err)
	}
	e, err := New(reg, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	store := release.NewDirStore(t.TempDir())
	seedObject(t, store, "control/serial", "77")
	_, pubB64, err := release.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	pub, err := release.ParsePublicKey(pubB64, "test")
	if err != nil {
		t.Fatal(err)
	}
	e.EnableStatic(store, pub, filepath.Join(t.TempDir(), "cache"))
	e.EnableTunnels(NewTunnelHub("tunnel.test", nil))
	if err := e.Reload(); err != nil {
		t.Fatalf("Reload: %v", err)
	}
	srv := httptest.NewServer(e)
	defer srv.Close()

	get := func(host, path string) (int, string) {
		t.Helper()
		req, err := http.NewRequest("GET", srv.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Host = host
		req.Header.Set("Carlos-Tunnel-Name", testChannel)
		req.Header.Set("Authorization", "Bearer "+testToken)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("GET %s (host %s): %v", path, host, err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	if code, body := get("tunnel.test", "/store/o/control/serial"); code != http.StatusOK || body != "77" {
		t.Fatalf("on the reserved host: %d %q, want 200 \"77\"", code, body)
	}
	if code, body := get("app.example", "/store/o/control/serial"); code != http.StatusOK || body != "the app, not the door" {
		t.Fatalf("on a routed host: %d %q — the door answered on a host it must not serve", code, body)
	}
	if code, _ := get("nosuch.example", "/store/o/control/serial"); code == http.StatusOK {
		t.Fatal("the door answered on an unknown host")
	}
	// /register stays the hub's on the same hostname: no upgrade headers, so
	// a 400 (the hub's wire-contract refusal), never the door's 404.
	if code, _ := get("tunnel.test", "/register"); code != http.StatusBadRequest {
		t.Fatalf("/register on the reserved host = %d, want 400 (still the hub's)", code)
	}
}

// TestStoreDoorClaimsAreOwnAccountAndRedacted (#215): a fleet box used to be
// able to read every tenant's hostname claims — who made each one (a
// person's address), its account and app, its path map, and whether anyone
// had proved it. It now reads only its own account's verified claims,
// without created_by; every other claim body answers the door's
// byte-identical 404. The listing names its own account's claims, pending
// ones included, and since H5-M8 no other account's
// (TestStoreDoorClaimListingIsOwnOnly).
func TestStoreDoorClaimsAreOwnAccountAndRedacted(t *testing.T) {
	d, store := newTestDoor(t)
	ctx := context.Background()
	put := func(c domains.Claim) {
		t.Helper()
		if _, _, _, err := domains.AttachClaimProven(ctx, store, c, time.Now(), func() bool { return !c.Pending }); err != nil {
			t.Fatal(err)
		}
	}
	put(domains.Claim{Host: "own.example.com", Account: testSqid, App: "web", Route: "web." + testSqid + ".oncarlos.com", CreatedBy: "paul@keymail.dev"})
	put(domains.Claim{Host: "pending.example.com", Account: testSqid, App: "web", Pending: true})
	put(domains.Claim{Host: "theirs.example.com", Account: "zz99", App: "shop", CreatedBy: "sam@keymail.dev"})

	w := doorDo(d, "GET", "/store/list?prefix=domains/", "", nil)
	// Its own claims, pending included; no other account's claim is listed
	// (H5-M8).
	if w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) !=
		`["domains/own.example.com.json","domains/pending.example.com.json"]` {
		t.Fatalf("listing = %d %s, want this account's claims only", w.Code, w.Body.String())
	}
	w = doorDo(d, "GET", "/store/o/domains/own.example.com.json", "", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("own claim = %d", w.Code)
	}
	var c domains.Claim
	if err := json.Unmarshal(w.Body.Bytes(), &c); err != nil {
		t.Fatal(err)
	}
	if c.Host != "own.example.com" || c.Route == "" || c.CreatedBy != "" || strings.Contains(w.Body.String(), "keymail.dev") {
		t.Fatalf("own claim body = %s, want the claim without created_by", w.Body.String())
	}
	want := doorDo(d, "GET", "/store/o/domains/absent.example.com.json", "", nil)
	for _, key := range []string{"theirs.example.com", "pending.example.com"} {
		got := doorDo(d, "GET", "/store/o/domains/"+key+".json", "", nil)
		if got.Code != http.StatusNotFound || got.Body.String() != want.Body.String() || fmt.Sprint(got.Header()) != fmt.Sprint(want.Header()) {
			t.Errorf("%s = %d %q, want the same 404 an absent claim gets", key, got.Code, got.Body.String())
		}
	}
	if w := doorDo(d, "GET", "/store/dirs?prefix=domains/", "", nil); strings.TrimSpace(w.Body.String()) != "[]" {
		t.Errorf("dirs under domains/ = %s, want []", w.Body.String())
	}
}

// TestFleetBoxCanReadThePlansMarker: a fleet box reads the plans marker
// (plans 2) to learn whether to read limits at all; the same two-identity
// guard applies.
func TestFleetBoxCanReadThePlansMarker(t *testing.T) {
	key := plans.MarkerKey()
	if !aclRead(testSqid, testFleet, key) {
		t.Errorf("aclRead(%q, %q, %q) = false, want true", testSqid, testFleet, key)
	}
	if aclRead("", testFleet, key) || aclRead(testSqid, "", key) {
		t.Error("the plans marker was readable without both identities")
	}
}

// doorShape is everything a caller can observe of one door response: the
// status, every header and the body. Two refusals must be equal on all
// three (TestStoreDoorRefusalsAreByteIdentical).
type doorShape struct {
	code   int
	header string
	body   string
}

func shapeOf(w *httptest.ResponseRecorder) doorShape {
	return doorShape{w.Code, fmt.Sprintf("%v", w.Header()), w.Body.String()}
}

// missingInScopeShape is TestStoreDoorRefusalsAreByteIdentical's "missing
// in-scope key" refusal, the shape every other refusal must equal.
func missingInScopeShape(t *testing.T, d *storeDoor) doorShape {
	t.Helper()
	w := doorDo(d, "GET", "/store/o/apps/"+testSqid+"/web/nope.json", "", nil)
	if w.Code != http.StatusNotFound || w.Header().Get("Carlos-Store-Absent") != "" {
		t.Fatalf("missing in-scope key = %d %v, want a bare 404", w.Code, w.Header())
	}
	return shapeOf(w)
}

// TestStoreDoorMarksOnlyAGrantedAbsentPolicy: the one 404 that says "absent"
// is a policy key the door would have served. A box that read a refusal as
// absence would drop its app's policy (spec §3a, Astra R3-3); a box that
// could tell another account's absent key from a refused one would have a
// keyspace oracle. Both are pinned here.
func TestStoreDoorMarksOnlyAGrantedAbsentPolicy(t *testing.T) {
	d, store := newTestDoor(t)
	seedObject(t, store, release.AppPolicyKey("zzz", "web"), `{"v":1}`)

	w := doorDo(d, "GET", "/store/o/"+release.AppPolicyKey(testSqid, "web"), "", nil)
	if w.Code != http.StatusNotFound || w.Header().Get("Carlos-Store-Absent") != "1" {
		t.Fatalf("own absent policy = %d, Carlos-Store-Absent %q; want 404 with 1", w.Code, w.Header().Get("Carlos-Store-Absent"))
	}

	want := missingInScopeShape(t, d)
	for _, key := range []string{
		release.AppPolicyKey("zzz", "web"), // seeded
		release.AppPolicyKey("zzz", "api"), // absent
		"control/app-policy/" + testSqid + "x/web.json",
		"control/app-policy/" + testSqid + "/web.txt",
	} {
		if got := shapeOf(doorDo(d, "GET", "/store/o/"+key, "", nil)); got != want {
			t.Errorf("GET %s = %+v, want the bare refusal %+v", key, got, want)
		}
	}
}

// TestStoreDoorMarksAbsentEdgeRules: the box's own edge-rules key is the
// other 404 that says "absent" (#1689 spec §3, B2). A box that read a
// refusal as "no rules" would clear the app's rules; the mark is no oracle
// because aclRead already grants the box apps/<sqid>/. Another account's
// key, and any other key under the box's own app, stay the bare refusal.
func TestStoreDoorMarksAbsentEdgeRules(t *testing.T) {
	d, store := newTestDoor(t)
	seedObject(t, store, edgerules.Key("zz99", "web"), `{"schema":1}`)
	own := edgerules.Key(testSqid, "web")

	w := doorDo(d, "GET", storeObjectPrefix+own, "", nil)
	if w.Code != http.StatusNotFound || w.Body.String() != "404 page not found\n" || w.Header().Get(storeAbsentHeader) != "1" {
		t.Fatalf("own absent edge rules = %d %q, %s %q; want 404 with 1", w.Code, w.Body.String(), storeAbsentHeader, w.Header().Get(storeAbsentHeader))
	}

	want := missingInScopeShape(t, d)
	for _, key := range []string{
		edgerules.Key("zz99", "web"), // another account's, seeded
		edgerules.Key("zz99", "api"), // another account's, absent
		"apps/" + testSqid + "/web/other.json",
		"apps/" + testSqid + "/web/sub/edge-rules.json",
		"apps/" + testSqid + "/edge-rules.json",
		"apps/" + testSqid + "x/web/edge-rules.json",
	} {
		if got := shapeOf(doorDo(d, "GET", storeObjectPrefix+key, "", nil)); got != want {
			t.Errorf("GET %s = %+v, want the bare refusal %+v", key, got, want)
		}
	}

	seedObject(t, store, own, `{"schema":1,"headers":[],"paths":[]}`)
	w = doorDo(d, "GET", storeObjectPrefix+own, "", nil)
	if w.Code != http.StatusOK || w.Body.String() != `{"schema":1,"headers":[],"paths":[]}` || w.Header().Get(storeAbsentHeader) != "" {
		t.Fatalf("own present edge rules = %d %q %v", w.Code, w.Body.String(), w.Header())
	}
}

// TestStoreDoorCapabilityOnSuccessOnly: every 2xx object answer to an
// authenticated box says the door marks edge-rules absence
// (Carlos-Store-Marks: edge-rules), so a box can tell a current hub's
// refusal from an old hub's bare 404 (#1689, Astra R1 P1-7). No refusal and
// no 404 carries it: each stays byte-identical to the plain http.NotFound,
// so the header is no oracle.
func TestStoreDoorCapabilityOnSuccessOnly(t *testing.T) {
	d, store := newTestDoor(t)
	etag := seedObject(t, store, ownKey, `{"version":"v1"}`)
	seedObject(t, store, otherAccountKey, "someone else's")
	putRawClaim(t, store, "shop.example.com", `{"schema":1,"host":"shop.example.com","account":"`+testSqid+`"}`)
	writable := "fleets/" + testFleet + "/status/boxes/box-a.json"

	for name, w := range map[string]*httptest.ResponseRecorder{
		"GET":       doorDo(d, "GET", storeObjectPrefix+ownKey, "", nil),
		"GET claim": doorDo(d, "GET", storeObjectPrefix+domains.ClaimKey("shop.example.com"), "", nil),
		"PUT":       doorDo(d, "PUT", storeObjectPrefix+writable, "{}", map[string]string{"If-None-Match": "*"}),
		"DELETE":    doorDo(d, "DELETE", storeObjectPrefix+writable, "", nil),
	} {
		if w.Code/100 != 2 || w.Header().Get(storeMarksHeader) != "edge-rules" {
			t.Errorf("%s = %d, %s %q; want 2xx marked edge-rules", name, w.Code, storeMarksHeader, w.Header().Get(storeMarksHeader))
		}
	}

	bare := httptest.NewRecorder()
	http.NotFound(bare, httptest.NewRequest("GET", "/", nil))
	want := shapeOf(bare)
	for name, w := range map[string]*httptest.ResponseRecorder{
		"missing key":         doorDo(d, "GET", storeObjectPrefix+"apps/"+testSqid+"/web/nope.json", "", nil),
		"other account's key": doorDo(d, "GET", storeObjectPrefix+otherAccountKey, "", nil),
		"unwritable PUT":      doorDo(d, "PUT", storeObjectPrefix+otherAccountKey, "x", map[string]string{"If-Match": etag}),
		"wrong token": func() *httptest.ResponseRecorder {
			w := httptest.NewRecorder()
			d.ServeHTTP(w, doorReq("GET", storeObjectPrefix+ownKey, testChannel, "not-the-token", ""))
			return w
		}(),
	} {
		if got := shapeOf(w); got != want {
			t.Errorf("%s = %+v, want the bare refusal %+v", name, got, want)
		}
	}
	// The marked absence and the other failures carry no capability either.
	seedObject(t, store, writable, "{}")
	for name, w := range map[string]*httptest.ResponseRecorder{
		"absent edge rules": doorDo(d, "GET", storeObjectPrefix+edgerules.Key(testSqid, "web"), "", nil),
		"412":               doorDo(d, "PUT", storeObjectPrefix+writable, "x", map[string]string{"If-None-Match": "*"}),
		"400":               doorDo(d, "PUT", storeObjectPrefix+writable, "x", nil),
	} {
		if w.Code/100 == 2 || w.Header().Get(storeMarksHeader) != "" {
			t.Errorf("%s = %d, %s %q; want a failure without it", name, w.Code, storeMarksHeader, w.Header().Get(storeMarksHeader))
		}
	}
}

// etagCounter is a DirStore that counts ListETags calls and can fail them.
type etagCounter struct {
	*release.DirStore
	listETags int
	fail      error
}

func (c *etagCounter) ListETags(ctx context.Context, prefix string) ([]release.KeyETag, error) {
	c.listETags++
	if c.fail != nil {
		return nil, c.fail
	}
	return c.DirStore.ListETags(ctx, prefix)
}

// TestStoreDoorListsOnlyItsOwnPolicyETags: /store/etags is the one listing a
// box gets of control/, and it is its own account's policies only, read only.
func TestStoreDoorListsOnlyItsOwnPolicyETags(t *testing.T) {
	d, dir := newTestDoor(t)
	store := &etagCounter{DirStore: dir}
	d.store = store
	ownWeb := release.AppPolicyKey(testSqid, "web")
	ownAPI := release.AppPolicyKey(testSqid, "api")
	seedObject(t, dir, ownWeb, `{"v":1,"app":"web"}`)
	seedObject(t, dir, ownAPI, `{"v":1,"app":"api"}`)
	seedObject(t, dir, release.AppPolicyKey("zzz", "web"), `{"v":1}`)
	seedObject(t, dir, "control/app-policy/"+testSqid+"/x.txt", "not a policy")

	etagOf := func(key string) string {
		t.Helper()
		w := doorDo(d, "GET", "/store/o/"+key, "", nil)
		if w.Code != http.StatusOK || w.Header().Get("ETag") == "" {
			t.Fatalf("GET %s = %d, ETag %q", key, w.Code, w.Header().Get("ETag"))
		}
		return w.Header().Get("ETag")
	}
	want := []map[string]string{
		{"key": ownAPI, "etag": etagOf(ownAPI)},
		{"key": ownWeb, "etag": etagOf(ownWeb)},
	}
	for _, prefix := range []string{"control/app-policy/", "control/app-policy/" + testSqid + "/"} {
		store.listETags = 0
		w := doorDo(d, "GET", "/store/etags?prefix="+prefix, "", nil)
		if w.Code != http.StatusOK {
			t.Fatalf("etags %q = %d %q, want 200", prefix, w.Code, w.Body.String())
		}
		var got []map[string]string
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatalf("etags %q: decode %q: %v", prefix, w.Body.String(), err)
		}
		if !slices.EqualFunc(got, want, func(a, b map[string]string) bool { return fmt.Sprint(a) == fmt.Sprint(b) }) {
			t.Errorf("etags %q = %v, want %v", prefix, got, want)
		}
		if store.listETags != 1 {
			t.Errorf("etags %q: backing store saw %d ListETags, want 1", prefix, store.listETags)
		}
	}

	refusal := missingInScopeShape(t, d)
	store.listETags = 0
	refused := map[string]*http.Request{
		"another account":    doorReq("GET", "/store/etags?prefix=control/app-policy/zzz/", testChannel, testToken, ""),
		"prefix-match sqid":  doorReq("GET", "/store/etags?prefix=control/app-policy/"+testSqid+"x/", testChannel, testToken, ""),
		"own sqid no slash":  doorReq("GET", "/store/etags?prefix=control/app-policy/"+testSqid, testChannel, testToken, ""),
		"control/":           doorReq("GET", "/store/etags?prefix=control/", testChannel, testToken, ""),
		"own apps":           doorReq("GET", "/store/etags?prefix=apps/"+testSqid+"/", testChannel, testToken, ""),
		"empty prefix":       doorReq("GET", "/store/etags?prefix=", testChannel, testToken, ""),
		"no prefix":          doorReq("GET", "/store/etags", testChannel, testToken, ""),
		"PUT":                doorReq("PUT", "/store/etags?prefix=control/app-policy/", testChannel, testToken, "[]"),
		"DELETE":             doorReq("DELETE", "/store/etags?prefix=control/app-policy/", testChannel, testToken, ""),
		"unauthenticated":    doorReq("GET", "/store/etags?prefix=control/app-policy/", testChannel, "not-the-token", ""),
		"plain list of it":   doorReq("GET", "/store/list?prefix=control/app-policy/", testChannel, testToken, ""),
		"plain list of own":  doorReq("GET", "/store/list?prefix=control/app-policy/"+testSqid+"/", testChannel, testToken, ""),
		"dirs of the policy": doorReq("GET", "/store/dirs?prefix=control/app-policy/", testChannel, testToken, ""),
	}
	for name, r := range refused {
		w := httptest.NewRecorder()
		d.ServeHTTP(w, r)
		if got := shapeOf(w); got != refusal {
			t.Errorf("%s: %+v, want the bare refusal %+v", name, got, refusal)
		}
	}
	if store.listETags != 0 {
		t.Errorf("refused requests reached ListETags %d time(s), want 0", store.listETags)
	}

	// A backing store failure is a 502, never an empty listing a box would
	// read as "no policies".
	store.fail = errors.New("bucket unavailable")
	w := doorDo(d, "GET", "/store/etags?prefix=control/app-policy/", "", nil)
	if w.Code != http.StatusBadGateway || strings.Contains(w.Body.String(), "[]") {
		t.Errorf("failing ListETags = %d %q, want 502 and no listing", w.Code, w.Body.String())
	}

	// A backing store without ETagLister answers as an older door does.
	d.store = &doorOpCounter{Store: dir}
	if got := shapeOf(doorDo(d, "GET", "/store/etags?prefix=control/app-policy/", "", nil)); got != refusal {
		t.Errorf("store without ETagLister: %+v, want the bare refusal %+v", got, refusal)
	}

	// Nothing to list is [], never null.
	empty, emptyStore := newTestDoor(t)
	seedObject(t, emptyStore, release.AppPolicyKey("zzz", "web"), `{"v":1}`)
	w = doorDo(empty, "GET", "/store/etags?prefix=control/app-policy/", "", nil)
	if w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != "[]" {
		t.Errorf("empty etag listing = %d %q, want 200 []", w.Code, w.Body.String())
	}
}

// ---- managed readiness authority (#457 phase 2, plan 2b-1 Task 6) --------

// The console's readiness authority for a managed box: the object it alone
// publishes, and whose presence lets the box run workloads. The shape is
// internal/console's managedReadyKey; TestStoreDoorManagedReadyKeyMatchesConsole
// pins the two together.
func readyKey(fleet, label string) string {
	return "fleets/" + fleet + "/boxes/" + label + "/ready.json"
}

// TestStoreDoorManagedReadyACL: no fleet box may write or delete any box's
// ready object in its own fleet, its own label included, while every read and
// every other own-fleet write survives.
func TestStoreDoorManagedReadyACL(t *testing.T) {
	own, sibling := readyKey(testFleet, "box-a"), readyKey(testFleet, "box-b")
	foreign := readyKey("other", "box-a")
	rows := []struct {
		key  string
		op   aclOp
		want bool
		why  string
	}{
		{own, opWrite, false, "a box never asserts its own readiness"},
		{own, opDelete, false, "nor deletes the console's assertion"},
		{sibling, opWrite, false, "nor a sibling's: aclWrite has no label and needs none"},
		{sibling, opDelete, false, "nor deletes a sibling's"},
		{own, opRead, true, "the box reads its own ready object"},
		{sibling, opRead, true, "own-fleet reads are unchanged"},
		{foreign, opRead, false, "another fleet's ready object"},
		{foreign, opWrite, false, "is out of scope for writes"},
		{foreign, opDelete, false, "and deletes"},
		{ownFleetKey, opWrite, true, "own heartbeat still writes"},
		{ownFleetKey, opDelete, true, "and deletes"},
		{"fleets/pi/bindings/app.example.json", opWrite, true, "own bindings still write"},
		{"fleets/pi/boxes/box-a/ready.jsonx", opWrite, true, "a near name is not the authority key"},
		{"fleets/pi/boxes/box-a/ready.json/x", opWrite, true, "nor is a sixth segment"},
		{"fleets/pi/boxes/ready.json", opWrite, true, "nor a key with no label"},
		{"fleets/pi/boxes/box-a/status.json", opWrite, true, "the boxes subtree is not blanket-denied"},
		{"fleets/pi/boxes/box-a/../box-a/ready.json", opWrite, false, "traversal is refused by canonicalKey"},
		{"fleets/pi/boxes//ready.json", opWrite, false, "an empty label is refused by canonicalKey"},
	}
	for _, row := range rows {
		if got := aclAllows(row.key, row.op); got != row.want {
			t.Errorf("acl %s %q = %v, want %v (%s)", row.op, row.key, got, row.want, row.why)
		}
	}
	for _, key := range []string{own, ownFleetKey, "fleets//boxes/box-a/ready.json"} {
		if aclWrite(testSqid, "", key) {
			t.Errorf("aclWrite with no fleet allowed %q", key)
		}
		if aclRead(testSqid, "", key) {
			t.Errorf("aclRead with no fleet allowed %q", key)
		}
	}
	matches := map[string]bool{
		own:                                    true,
		sibling:                                true,
		"fleets/pi/boxes/box-a/ready.jsonx":    false,
		"fleets/pi/boxes/box-a/xready.json":    false,
		"fleets/pi/boxes/box-a/ready.json/x":   false,
		"fleets/pi/boxes/ready.json":           false,
		"fleets/pi/box/box-a/ready.json":       false,
		"fleets/pix/boxes/box-a/ready.json":    false,
		"apps/pi/boxes/box-a/ready.json":       false,
		"x/fleets/pi/boxes/box-a/ready.json":   false,
		"fleets/pi/boxes/box-a/b/ready.json":   false,
		"fleets/pi/status/boxes/box-a.json":    false,
		"fleets/pi/boxes/box-a/Ready.json":     false,
		"fleets/pi/boxes/box-a/ready.json.tmp": false,
	}
	for key, want := range matches {
		if got := managedReadyObjectKey(testFleet, key); got != want {
			t.Errorf("managedReadyObjectKey(%q, %q) = %v, want %v", testFleet, key, got, want)
		}
	}
}

// TestStoreDoorManagedReadyWire drives the denial through the door: every
// way of spelling a PUT or DELETE of a ready object reaches the bucket zero
// times and answers the door's one refusal, while the box still reads the
// exact object and its normal writes round-trip.
func TestStoreDoorManagedReadyWire(t *testing.T) {
	d, dir := newTestDoor(t)
	refusal := missingInScopeShape(t, d)
	ownBody, siblingBody := `{"label":"box-a"}`, `{"label":"box-b"}`
	ownTag := seedObject(t, dir, readyKey(testFleet, "box-a"), ownBody)
	siblingTag := seedObject(t, dir, readyKey(testFleet, "box-b"), siblingBody)
	seedObject(t, dir, readyKey("other", "box-a"), `{"label":"foreign"}`)
	counting := &doorOpCounter{Store: dir}
	d.store = counting

	targets := []string{
		"/store/o/" + readyKey(testFleet, "box-a"),
		"/store/o/" + readyKey(testFleet, "box-b"),
		"/store/o/" + readyKey(testFleet, "box-c"),
		"/store/o/fleets/pi/boxes/box-a%2Fready.json",
		"/store/o/fleets%2Fpi%2Fboxes%2Fbox-a%2Fready.json",
		"/store/o/fleets/pi/boxes/box-a/ready%2Ejson",
		"/store/o/fleets/pi/boxes/box-a/%72%65ady.json",
		"/store/o/fleets/pi/boxes/box-a/ready.json?x=1",
		"/store/o/fleets/pi/boxes//box-a/ready.json",
		"/store/o/fleets/pi//boxes/box-a/ready.json",
		"/store/o/fleets/pi/boxes/box-a//ready.json",
		"/store/o//fleets/pi/boxes/box-a/ready.json",
		"/store/o/fleets/pi/boxes/box-a/ready.json/",
		"/store/o/fleets/pi/boxes/x/../box-a/ready.json",
		"/store/o/fleets/pi/boxes/x/%2e%2e/box-a/ready.json",
		"/store/o/fleets/pi/boxes/box-a/./ready.json",
		"/store/o/fleets/pi/boxes/box-a/%2E/ready.json",
		"/store/o/./fleets/pi/boxes/box-a/ready.json",
		"/store//o/fleets/pi/boxes/box-a/ready.json",
		"/store/o/fleets/other/boxes/box-a/ready.json",
		"/store/list?prefix=fleets/pi/boxes/box-a/ready.json",
		"/store/dirs?prefix=fleets/pi/boxes/box-a/",
		"/store/etags?prefix=fleets/pi/boxes/box-a/",
	}
	preconditions := []map[string]string{
		{"If-None-Match": "*"},
		{"If-Match": ownTag},
		{"If-Match": siblingTag},
		nil,
	}
	for _, target := range targets {
		for _, method := range []string{"PUT", "DELETE", "POST", "PATCH"} {
			for _, hdr := range preconditions {
				h := map[string]string{"X-HTTP-Method-Override": "PUT"}
				for k, v := range hdr {
					h[k] = v
				}
				counting.ops = 0
				w := doorDo(d, method, target, `{"label":"forged"}`, h)
				if got := shapeOf(w); got != refusal {
					t.Errorf("%s %s %v = %+v, want the bare refusal %+v", method, target, hdr, got, refusal)
				}
				if counting.ops != 0 {
					t.Errorf("%s %s %v reached the bucket %d time(s), want 0", method, target, hdr, counting.ops)
				}
			}
		}
	}
	for key, want := range map[string]string{readyKey(testFleet, "box-a"): ownBody, readyKey(testFleet, "box-b"): siblingBody} {
		if body, _, err := dir.Get(context.Background(), key); err != nil || string(body) != want {
			t.Errorf("%s after refused writes = %q, %v; want %q", key, body, err, want)
		}
	}
	if _, _, err := dir.Get(context.Background(), readyKey(testFleet, "box-c")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a refused create-only PUT planted %s: %v", readyKey(testFleet, "box-c"), err)
	}

	// Reads keep the exact object.
	for key, want := range map[string][2]string{
		readyKey(testFleet, "box-a"): {ownBody, ownTag},
		readyKey(testFleet, "box-b"): {siblingBody, siblingTag},
	} {
		w := doorDo(d, "GET", "/store/o/"+key, "", nil)
		if w.Code != http.StatusOK || w.Body.String() != want[0] || w.Header().Get("ETag") != want[1] {
			t.Errorf("GET %s = %d %q etag %q, want 200 %q etag %q", key, w.Code, w.Body.String(), w.Header().Get("ETag"), want[0], want[1])
		}
	}
	if got := shapeOf(doorDo(d, "GET", "/store/o/"+readyKey("other", "box-a"), "", nil)); got != refusal {
		t.Errorf("GET another fleet's ready object = %+v, want the bare refusal", got)
	}
	if got := shapeOf(doorDo(d, "GET", "/store/o/fleets/pi/boxes/box-a/../box-a/ready.json", "", nil)); got != refusal {
		t.Errorf("GET a traversal-shaped ready key = %+v, want the bare refusal", got)
	}

	// Normal own-fleet writes round-trip, the near name and the rest of the
	// boxes subtree included.
	for _, key := range []string{ownFleetKey, "fleets/pi/bindings/app.example.json", "fleets/pi/boxes/box-a/ready.jsonx", "fleets/pi/boxes/box-a/status.json"} {
		w := doorDo(d, "PUT", "/store/o/"+key, "one", map[string]string{"If-None-Match": "*"})
		if w.Code != http.StatusOK {
			t.Fatalf("create %s = %d, want 200", key, w.Code)
		}
		w = doorDo(d, "PUT", "/store/o/"+key, "two", map[string]string{"If-Match": w.Header().Get("ETag")})
		if w.Code != http.StatusOK {
			t.Fatalf("replace %s = %d, want 200", key, w.Code)
		}
		if w = doorDo(d, "GET", "/store/o/"+key, "", nil); w.Code != http.StatusOK || w.Body.String() != "two" {
			t.Errorf("GET %s = %d %q, want 200 \"two\"", key, w.Code, w.Body.String())
		}
		if w = doorDo(d, "DELETE", "/store/o/"+key, "", nil); w.Code != http.StatusNoContent {
			t.Errorf("DELETE %s = %d, want 204", key, w.Code)
		}
	}
}

// TestStoreDoorManagedReadyConsole: the console publishes through its own
// direct store handle, create-only, and nothing the box can send forges the
// object first or replaces or deletes it afterwards.
func TestStoreDoorManagedReadyConsole(t *testing.T) {
	d, console := newTestDoor(t)
	key := readyKey(testFleet, "box-a")
	path := "/store/o/" + key

	if w := doorDo(d, "PUT", path, `{"forged":true}`, map[string]string{"If-None-Match": "*"}); w.Code != http.StatusNotFound {
		t.Fatalf("box create-only PUT of its ready object = %d, want 404", w.Code)
	}
	body := `{"fleet":"pi","label":"box-a","ready_at":"2026-11-08T00:00:00Z","op":"op-1"}`
	etag, err := console.Put(context.Background(), key, []byte(body), "")
	if err != nil {
		t.Fatalf("console create-only publication: %v", err)
	}

	w := doorDo(d, "GET", path, "", nil)
	if w.Code != http.StatusOK || w.Body.String() != body || w.Header().Get("ETag") != etag {
		t.Fatalf("box GET = %d %q etag %q, want the console's object", w.Code, w.Body.String(), w.Header().Get("ETag"))
	}
	if w := doorDo(d, "PUT", path, `{"forged":true}`, map[string]string{"If-Match": etag}); w.Code != http.StatusNotFound {
		t.Errorf("box replace with the fresh etag = %d, want 404", w.Code)
	}
	if w := doorDo(d, "DELETE", path, "", nil); w.Code != http.StatusNotFound {
		t.Errorf("box DELETE = %d, want 404", w.Code)
	}
	got, gotTag, err := console.Get(context.Background(), key)
	if err != nil || string(got) != body || gotTag != etag {
		t.Errorf("published object after box attempts = %q %q, %v; want the console's", got, gotTag, err)
	}
}

// TestStoreDoorManagedReadyKeyMatchesConsole keeps the door's matcher and the
// console's publisher on one key shape: if internal/console ever moves the
// ready object, the door would otherwise stop protecting it silently.
func TestStoreDoorManagedReadyKeyMatchesConsole(t *testing.T) {
	src, err := os.ReadFile(filepath.Join("..", "console", "managedworker.go"))
	if err != nil {
		t.Fatalf("read console publisher: %v", err)
	}
	const want = `return "fleets/" + b.Fleet + "/boxes/" + b.Label + "/ready.json"`
	if !strings.Contains(string(src), "func managedReadyKey(b managedBox) string {\n\t"+want+"\n}") {
		t.Fatalf("internal/console managedReadyKey no longer reads %s; update managedReadyObjectKey to match", want)
	}
	if !managedReadyObjectKey(testFleet, readyKey(testFleet, "box-a")) {
		t.Fatal("the door's matcher does not recognise the console's key")
	}
}

// TestStoreDoorReturnsOwnNamespaceClaim (account subdomains spec §4.4): a
// box on a customer fleet reads its own account's namespace claim through
// the store door, which is all it needs to derive the account's names. The
// key carries a "*"; the door serves it like any other claim key. Another
// account's fleet gets the door's 404 for the body (and, since H5-M8, does
// not see the name in its listing at all).
func TestStoreDoorReturnsOwnNamespaceClaim(t *testing.T) {
	const apps = "oncarlos.com"
	doorFor := func(account string) (*storeDoor, *release.DirStore) {
		d, store := newTestDoor(t)
		d.fleetAccount = func(fleet string) (string, bool) {
			if fleet == testFleet {
				return account, true
			}
			return "", false
		}
		return d, store
	}
	own, store := doorFor("bdq")
	if _, created, err := domains.AttachAccountNamespace(context.Background(), store, "harbour", apps, "bdq", "2026-11-11T00:00:00Z", "ops@example.com"); err != nil || !created {
		t.Fatalf("hold: %v %v", created, err)
	}
	key := domains.ClaimKey(domains.NamespaceHost("harbour", apps))
	w := doorDo(own, "GET", "/store/list?prefix=domains/", "", nil)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"`+key+`"`) {
		t.Fatalf("listing = %d %s; want %s in it", w.Code, w.Body.String(), key)
	}
	w = doorDo(own, "GET", "/store/o/"+key, "", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("own namespace claim = %d %s", w.Code, w.Body.String())
	}
	var c domains.Claim
	if err := json.Unmarshal(w.Body.Bytes(), &c); err != nil {
		t.Fatal(err)
	}
	if !c.AccountNamespace || c.Account != "bdq" || c.Host != domains.NamespaceHost("harbour", apps) || c.CreatedBy != "" {
		t.Fatalf("own namespace claim body = %s; want bdq's namespace claim without created_by", w.Body.String())
	}
	if byName, _ := domains.AccountNamespaces([]domains.Claim{c}, apps); byName["harbour"] != "bdq" {
		t.Fatalf("the body the door served is not a namespace in force: %v", byName)
	}

	foreign, _ := doorFor("bcd")
	foreign.store = store
	want := doorDo(foreign, "GET", "/store/o/domains/absent.example.com.json", "", nil)
	got := doorDo(foreign, "GET", "/store/o/"+key, "", nil)
	if got.Code != http.StatusNotFound || got.Body.String() != want.Body.String() || fmt.Sprint(got.Header()) != fmt.Sprint(want.Header()) {
		t.Fatalf("bcd's fleet reading bdq's namespace claim = %d %q; want the same 404 an absent claim gets", got.Code, got.Body.String())
	}
}

// TestStoreDoorGrantsSeedsFloorReadOnly: a fleet box reads the seeds floor
// (fleet seeded create design §3.4) so the agent and root can arm it. The
// grant is one exact key, read only: never a prefix of control/, never a
// listing, never a write.
func TestStoreDoorGrantsSeedsFloorReadOnly(t *testing.T) {
	if seeds.FloorKey != "control/seeds-protocol.json" {
		t.Fatalf("seeds.FloorKey = %q: the grant below is for control/seeds-protocol.json", seeds.FloorKey)
	}
	for _, c := range []struct {
		key  string
		op   aclOp
		want bool
	}{
		{seeds.FloorKey, opRead, true},
		{seeds.FloorKey, opWrite, false},
		{seeds.FloorKey, opDelete, false},
		{"control/seeds-protocol.jsonx", opRead, false},
		{"control/seeds-protocol.json/x", opRead, false},
		{"control/seeds-protocol.jso", opRead, false},
		{"control/seeds-protocol", opRead, false},
		{"control/seeds-protocol.json.bak", opRead, false},
		{"Control/seeds-protocol.json", opRead, false},
		{"control/x/../seeds-protocol.json", opRead, false},
		{"control/moves-protocol.json", opRead, false},
		{"control/moves-protocol-auth.json", opRead, false},
		{"control/", opRead, false},
		{"control", opRead, false},
	} {
		if got := aclAllows(c.key, c.op); got != c.want {
			t.Errorf("%s %q = %v, want %v", c.op, c.key, got, c.want)
		}
	}
	if aclRead("", testFleet, seeds.FloorKey) || aclRead(testSqid, "", seeds.FloorKey) {
		t.Error("the seeds floor was readable without both identities")
	}
	for _, prefix := range []string{"control", "control/", "control/seeds-protocol.json", "control/seeds"} {
		if _, ok := aclListScope(testSqid, testFleet, prefix); ok {
			t.Errorf("listing allowed for %q", prefix)
		}
		if aclDir(testSqid, testFleet, prefix) {
			t.Errorf("directory visible: %q", prefix)
		}
	}

	// On the wire: the GET serves the floor; a write and a delete leave it
	// as it was, and a listing of control/ is refused.
	d, store := newTestDoor(t)
	const floor = `{"min":4,"min_release":"v1.2.3"}`
	seedObject(t, store, seeds.FloorKey, floor)
	if w := doorDo(d, "GET", "/store/o/"+seeds.FloorKey, "", nil); w.Code != http.StatusOK || w.Body.String() != floor {
		t.Fatalf("GET the seeds floor = %d %q, want 200 and the floor", w.Code, w.Body.String())
	}
	if w := doorDo(d, "PUT", "/store/o/"+seeds.FloorKey, `{"min":0}`, map[string]string{"If-None-Match": "*"}); w.Code != http.StatusNotFound {
		t.Errorf("PUT the seeds floor = %d, want 404", w.Code)
	}
	if w := doorDo(d, "DELETE", "/store/o/"+seeds.FloorKey, "", nil); w.Code != http.StatusNotFound {
		t.Errorf("DELETE the seeds floor = %d, want 404", w.Code)
	}
	if body, _, err := store.Get(context.Background(), seeds.FloorKey); err != nil || string(body) != floor {
		t.Fatalf("the floor after a refused write and delete = %q, %v", body, err)
	}
	for _, target := range []string{"/store/list?prefix=control/", "/store/dirs?prefix=control/", "/store/list?prefix=control/seeds-protocol.json"} {
		if w := doorDo(d, "GET", target, "", nil); w.Code != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", target, w.Code)
		}
	}
}

// TestStoreDoorSeedsFloorGrantIsTheOnlyNewControlRead pins the exact
// control/ keys a fleet box may read, against every control/ key the
// platform's own source names. A grant stated as "everything else under
// control/ stays closed" is an absence; this looks for the second door
// (AGENTS.md, "a rule stated as an absence"). The seeds floor is the one
// key the fleet seeded create added. Every other literal, used as a key or
// as a prefix of one, must stay unreadable, apart from the shapes granted
// before it (the system pointers and the box's own app policy).
func TestStoreDoorSeedsFloorGrantIsTheOnlyNewControlRead(t *testing.T) {
	exact := map[string]bool{
		"control/serial":          true,
		release.LayoutIntentKey(): true,
		plans.MarkerKey():         true,
		seeds.FloorKey:            true,
	}
	keys := controlLiteralKeys(t)
	if len(keys) < 20 || !slices.Contains(keys, seeds.FloorKey) {
		t.Fatalf("found %d control/ keys in the source, without the seeds floor: the walk is broken", len(keys))
	}
	for _, key := range keys {
		want := exact[key] || systemReadKey(key) || appPolicyRead(testSqid, key)
		if got := aclAllows(key, opRead); got != want {
			t.Errorf("read %q = %v, want %v", key, got, want)
		}
		if aclAllows(key, opWrite) {
			t.Errorf("write allowed for %q", key)
		}
	}
	// Another account's estate stays closed, the fleet seed snapshot shape
	// among it; the box's own fleet snapshot is its own apps/<sqid>/.
	const host, id = "shop-1.example.com", "sd_abcdefghijklmnopqrstuvwxyz"
	for _, c := range []struct {
		key  string
		want bool
	}{
		{"apps/" + testSqid + "/shop/seeds/" + host + "/" + id + "/snapshot.db", true},
		{"apps/zz99/shop/seeds/" + host + "/" + id + "/snapshot.db", false},
		{"apps/" + testSqid + "x/shop/seeds/" + host + "/" + id + "/snapshot.db", false},
		{"apps/zz99/shop/instances/" + host + ".json", false},
		{"seeds/" + host + "/" + id + "/snapshot.db", false},
	} {
		if got := aclAllows(c.key, opRead); got != c.want {
			t.Errorf("read %q = %v, want %v", c.key, got, c.want)
		}
	}
	if _, ok := aclListScope(testSqid, testFleet, "apps/zz99/"); ok {
		t.Error("another account's apps/ listable")
	}
}

// controlLiteralKeys is every string literal under control/ in the module's
// non-test Go source, as a key, and as a prefix with a file under it.
// Format verbs and placeholders become one plain segment.
func controlLiteralKeys(t *testing.T) []string {
	t.Helper()
	root := filepath.Join("..", "..")
	var keys []string
	seen := map[string]bool{}
	add := func(k string) {
		if !seen[k] {
			seen[k] = true
			keys = append(keys, k)
		}
	}
	plain := strings.NewReplacer("%s", "x", "%d", "1", "<", "", ">", "", " ", "")
	err := filepath.WalkDir(root, func(p string, e os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if e.IsDir() {
			if n := e.Name(); p != root && (strings.HasPrefix(n, ".") || n == "vendor" || n == "node_modules" || n == "testdata") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(token.NewFileSet(), p, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		ast.Inspect(f, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			s := strings.Trim(lit.Value, "`\"")
			if !strings.HasPrefix(s, "control/") {
				return true
			}
			s = plain.Replace(s)
			if strings.HasSuffix(s, "/") {
				add(s + "x.json")
				add(s + "x/y.json")
			} else {
				add(s)
				add(s + "/x.json")
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return keys
}

// TestSigninDoorRefusesListToFleet pins spec §6.1 "Fleets cannot read it":
// the account's own fleet can neither read, write, delete nor list a
// sign-in revocation list, over the door's wire too.
func TestSigninDoorRefusesListToFleet(t *testing.T) {
	keys := []string{
		signin.ListPrefix + testSqid + ".json",
		signin.ListKey(sgAcct),
		signin.ListPrefix + "zz99.json",
	}
	if signin.ListKey(sgAcct) == "" {
		t.Fatal("precondition: no list key for a valid account")
	}
	for _, key := range keys {
		for _, op := range []aclOp{opRead, opWrite, opDelete} {
			if aclAllows(key, op) {
				t.Errorf("%s allowed for %q", op, key)
			}
		}
	}
	for _, prefix := range []string{"control/signin", "control/signin/", signin.ListPrefix, signin.ListPrefix + testSqid} {
		if _, ok := aclListScope(testSqid, testFleet, prefix); ok {
			t.Errorf("listing allowed for %q", prefix)
		}
		if aclDir(testSqid, testFleet, prefix) {
			t.Errorf("directory visible: %q", prefix)
		}
	}
	d, store := newTestDoor(t)
	key := signin.ListPrefix + testSqid + ".json"
	seedObject(t, store, key, `{"payload":"x","sig":"y"}`)
	if w := doorDo(d, "GET", "/store/o/"+key, "", nil); w.Code != http.StatusNotFound {
		t.Fatalf("GET the account's own list through the door = %d, want 404", w.Code)
	}
	if w := doorDo(d, "PUT", "/store/o/"+key, `{}`, nil); w.Code != http.StatusNotFound {
		t.Errorf("PUT the list = %d, want 404", w.Code)
	}
	if w := doorDo(d, "GET", "/store/list?prefix="+signin.ListPrefix, "", nil); w.Code != http.StatusNotFound {
		t.Errorf("list the lists = %d, want 404", w.Code)
	}
}
