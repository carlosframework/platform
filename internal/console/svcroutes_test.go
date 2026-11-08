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
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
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
// systemDoors is the `carlos system` family (apisystem.go), and it is the
// widest subject of the four: the PLATFORM's own binary on every box in the
// deployment. A credential reaching one of these could point the whole fleet
// at a binary of its choosing, which is not a wider version of any workload's
// authority — it is the end of the boundary the roles are drawn inside. One
// substring covers all eight doors, and no role may ever reach any of them.
var (
	mintDoors   = []string{"/instance-token", "/door-keys", "/api/cli/services/", "/email/credentials"}
	fleetDoors  = []string{"/api/cli/fleets/"}
	policyDoors = []string{"/instances-manifest", "/{app}/updates", "/{app}/routes", "/email/pause", "/build-probe", "/{app}/swap", "/{app}/policy", "/{app}/interactive"}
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
	// Deployment-wide scanning policy. There is no {account} to scope a
	// service credential to, and enabling it starts reading tenant bytes
	// across every store on the deployment — an owner's decision, not a
	// credential's.
	"GET /api/cli/system/antivirus",
	"GET /api/cli/system/pdf",
	"POST /api/cli/system/antivirus",
	"POST /api/cli/system/antivirus/rotate-webhook-key",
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
	// A credential may never mint a credential, including itself. This is
	// the escalation cut of spec §3.
	"POST /api/cli/apps/{account}/{app}/instance-token",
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
	"POST /api/cli/fleets/{account}/{fleet}/boxes/{label}/tags",
	// Setting a fleet's secrets key decides who can read the fleet's future
	// secrets. Same cut, and owner-gated inside.
	"PUT /api/cli/fleets/{account}/{fleet}/secrets-key",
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
	// Applying for and deciding an account-level storage entitlement are
	// person-only acts. An admin service credential belongs to an app and may
	// neither speak for the account owner nor grant its account permission to
	// mint deployment-owned cloud estate. The queue is closed with its writes
	// so machine credentials cannot enumerate applicants and their notes.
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
	"GET /api/cli/accounts/{account}/plan",
	"POST /api/cli/accounts/{account}/plan",
	// Billing problems are settled by a fleet operator in the provider's
	// dashboard (plans 6a, Calls 1 and 2); no machine credential lists or
	// closes them.
	"GET /api/cli/billing/problems",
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
	// The interactive sessions setting (rootfs apps spec §5.10): whether
	// members may open a live shell into production data on the app's
	// instances. A credential the app holds must not open that for itself;
	// turning it on is an account owner's act, in the handler.
	"PUT /api/cli/apps/{account}/{app}/interactive",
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
	// `carlos system` (apisystem.go): what the whole deployment RUNS. The
	// same cut as the mint and fleet doors, taken over the substrate every
	// tenant sits inside rather than over one account's credentials, so it
	// is shut to every role including admin. The owner check is in the
	// handlers, because a person passes cliRoute's Set regardless.
	"GET /api/cli/system/status",
	"POST /api/cli/system/update",
	"GET /api/cli/system/jobs/{id}",
	"PUT /api/cli/system/upload",
	"POST /api/cli/system/rollback",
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
	// `carlos releases authorize`: the console signs a promotion record for
	// the digest a person confirmed. The GET is closed with it, as the
	// pointer-digests read is: a credential has no plan to confirm.
	"GET /api/cli/apps/{account}/{app}/releases/{version}/authorize",
	"POST /api/cli/apps/{account}/{app}/releases/{version}/authorize",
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

// Demo operators are recorded even without demo configuration. Host-claim
// consoles cannot run demos and must not register these doors.
var demoOperatorDoors = []string{
	"GET /api/cli/system/demos",
	"PUT /api/cli/system/demos/serving",
	"POST /api/cli/system/demos/takedown",
	"GET /api/cli/system/demos/takedown",
	"GET /api/cli/system/demos/reports",
	"POST /api/cli/system/demos/reports/{id}/resolve",
}

// TestEveryCLIDoorNamesItsRoles is the default-deny guarantee for the
// /api/cli/ half. A door registered with plain mux.HandleFunc would not
// appear in cliRoles at all; a door registered with an accidental empty Set
// is unreachable by every service principal. Both are failures worth catching
// at build time rather than in production.
func TestEveryCLIDoorNamesItsRoles(t *testing.T) {
	// Doors registered only behind a switch. Each is in the source (the
	// default-deny scan sees it) and may be absent from cliRoles only while
	// its switch is off. The host claim's are closed doors (the zero Set);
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
	registered := scanCLISource(t).gated
	for _, tc := range []struct {
		name      string
		hostClaim bool
		moves     bool
		regionHA  bool
	}{
		{"flag-off", false, false, false},
		{"flag-on", true, false, false},
		{"moves-on", false, true, false},
		{"flag-on-moves-on", true, true, false},
		{"region-ha-on", false, false, true},
		{"flag-on-region-ha-on", true, false, true},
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
			s, err := NewServer(Config{Origin: "https://console.example", Keymail: "https://keymail.example", HostClaim: tc.hostClaim, MovesEnabled: tc.moves, RegionHA: tc.regionHA}, st)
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
				wantClosed = append(wantClosed, demoOperatorDoors...)
			}
			roles := tc.hostClaim && tc.regionHA
			if tc.hostClaim {
				wantClosed = append(wantClosed, hostClaimDoors...)
			}
			if roles {
				wantClosed = append(wantClosed, regionHADoors...)
			}
			sort.Strings(empty)
			sort.Strings(wantClosed)
			if !reflect.DeepEqual(empty, wantClosed) {
				t.Errorf("doors registered with an empty role set: got %q, want %q", empty, wantClosed)
			}

			// Only these named routes may be absent with their switch off.
			// All source registrations remain subject to the default-deny
			// scan.
			wantRegistered := make(map[string]bool)
			for _, pattern := range registered {
				wantRegistered[pattern] = true
			}
			for _, pattern := range hostClaimDoors {
				if !wantRegistered[pattern] {
					t.Errorf("host claim route missing from source: %s", pattern)
				}
				if !tc.hostClaim {
					delete(wantRegistered, pattern)
				}
				set, present := s.cliRoles[pattern]
				if present != tc.hostClaim || (present && !set.Empty()) {
					t.Errorf("%s: present=%v empty=%v, want present=%v and no service roles", pattern, present, set.Empty(), tc.hostClaim)
				}
			}
			for _, pattern := range regionHADoors {
				if !wantRegistered[pattern] {
					t.Errorf("region HA route missing from source: %s", pattern)
				}
				if !roles {
					delete(wantRegistered, pattern)
				}
				set, present := s.cliRoles[pattern]
				if present != roles || (present && !set.Empty()) {
					t.Errorf("%s: present=%v empty=%v, want present=%v and no service roles", pattern, present, set.Empty(), roles)
				}
			}
			for _, pattern := range movesDoors {
				if !wantRegistered[pattern] {
					t.Errorf("moves route missing from source: %s", pattern)
				}
				if !tc.moves {
					delete(wantRegistered, pattern)
				}
				set, present := s.cliRoles[pattern]
				if present != tc.moves || (present && set.Empty()) {
					t.Errorf("%s: present=%v empty=%v, want present=%v and a role set", pattern, present, set.Empty(), tc.moves)
				}
			}
			for _, pattern := range demoOperatorDoors {
				if !wantRegistered[pattern] {
					t.Errorf("demo operator route missing from source: %s", pattern)
				}
				if tc.hostClaim {
					delete(wantRegistered, pattern)
				}
				set, present := s.cliRoles[pattern]
				if present == tc.hostClaim || (present && !set.Empty()) {
					t.Errorf("%s: present=%v empty=%v, want present=%v and no service roles", pattern, present, set.Empty(), !tc.hostClaim)
				}
			}
			for pattern := range wantRegistered {
				if _, ok := s.cliRoles[pattern]; !ok {
					t.Errorf("%s: the source registers it, the server did not record it", pattern)
				}
			}
			if len(s.cliRoles) != len(wantRegistered) {
				t.Errorf("cliRoles holds %d doors, want %d for this flag state", len(s.cliRoles), len(wantRegistered))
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
	s := newConsoleFixture(t).srv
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
	s := newConsoleFixture(t).srv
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
// has to read the source that registers them. That is an unusual shape for a
// test and it earns its place — it is the only thing that catches a door
// added tomorrow with plain mux.HandleFunc, which is the exact way
// default-deny would be lost.
//
// It is one go/ast pass over every non-test file in the package, not a scan
// of one file's lines. Both parts of that matter. Package-wide, because the
// services API arrives in a file of its own with a registration function of
// its own, and those are the doors that MINT credentials: a scanner that read
// only authcli.go would report 47 gated doors out of 47 and be silent about
// them. And AST rather than strings, because a registration split across two
// lines escapes a substring match, and because a line scanner keying on
// "s.mux.HandleFunc(" fails the build for any COMMENT that happens to quote
// it — a standing tax on the wording of the most heavily commented function
// in the file.

// muxDoor is one pattern registered straight onto the mux, with the handler
// expression it was given.
type muxDoor struct {
	pattern string
	handler ast.Expr
}

// cliSource is what that single pass yields.
type cliSource struct {
	fset  *token.FileSet
	funcs map[string]*ast.FuncDecl // by bare name
	gated []string                 // patterns registered through cliRoute
	plain []muxDoor                // patterns registered outside /api/cli/
}

// scanCLISource parses the package and classifies every route registration in
// it. Anything it cannot classify is an error rather than a silent skip: a
// registration this test cannot read is a registration it cannot vouch for.
func scanCLISource(t *testing.T) *cliSource {
	t.Helper()
	fset := token.NewFileSet()
	pkgs, err := parser.ParseDir(fset, ".", func(fi os.FileInfo) bool {
		return !strings.HasSuffix(fi.Name(), "_test.go")
	}, 0)
	if err != nil {
		t.Fatalf("parse package: %v", err)
	}
	pkg, ok := pkgs["console"]
	if !ok {
		t.Fatal("package console not found by the parser")
	}
	src := &cliSource{fset: fset, funcs: map[string]*ast.FuncDecl{}}
	for _, f := range pkg.Files {
		for _, d := range f.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok && fd.Name != nil && fd.Body != nil {
				src.funcs[fd.Name.Name] = fd
			}
		}
	}
	for _, f := range pkg.Files {
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			// cliRoute is the gate itself. Its own mux.HandleFunc call is
			// the one registration in the package whose pattern is a
			// variable rather than a literal, and it is the mechanism these
			// tests are asserting ABOUT — reading it as a door would be
			// reading the lock as a way in. It is the only exemption.
			if fd.Name != nil && (fd.Name.Name == "cliRoute" || fd.Name.Name == "cliScopedRoute" || fd.Name.Name == "cliRouteJournaled" || fd.Name.Name == "registerRoute") {
				continue
			}
			src.inspect(t, fd.Body)
		}
	}
	return src
}

func (src *cliSource) inspect(t *testing.T, body *ast.BlockStmt) {
	t.Helper()
	ast.Inspect(body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		switch sel.Sel.Name {
		case "cliRoute", "cliScopedRoute", "cliRouteJournaled":
			// cliScopedRoute (teamdoors.go) is the team role's registration:
			// the same gate with a scope target between the Set and the
			// handler. cliRouteJournaled is cliRoute with a hook told of
			// each service credential the gate refuses (the interactive
			// door's journal line). All are gated doors to this scan.
			want := 3
			if sel.Sel.Name != "cliRoute" {
				want = 4
			}
			if len(call.Args) != want {
				t.Errorf("%s at %s takes %d arguments; this test expects %d",
					sel.Sel.Name, src.fset.Position(call.Pos()), len(call.Args), want)
				return true
			}
			pattern, ok := stringLit(call.Args[0])
			if !ok {
				t.Errorf("%s at %s: pattern is not a string literal, so this test cannot classify it",
					sel.Sel.Name, src.fset.Position(call.Pos()))
				return true
			}
			src.gated = append(src.gated, pattern)
			if !strings.Contains(pattern, "/api/cli/") {
				t.Errorf("%s: registered through %s but is not under /api/cli/", pattern, sel.Sel.Name)
			}
		case "Handle", "HandleFunc", "registerRoute":
			pattern, isLit := stringLit(call.Args[0])
			// The bypass guard, and the reason this pass is package-wide: an
			// /api/cli/ door registered anywhere but cliRoute names no roles
			// and is therefore gated by nothing at all.
			if isLit && strings.Contains(pattern, "/api/cli/") {
				t.Errorf("%s at %s: registered with %s, bypassing the role gate",
					pattern, src.fset.Position(call.Pos()), sel.Sel.Name)
				return true
			}
			if sel.Sel.Name != "registerRoute" && !isMuxRegistration(sel) {
				return true
			}
			if !isLit {
				t.Errorf("mux.%s at %s: pattern is not a string literal, so this test cannot classify it",
					sel.Sel.Name, src.fset.Position(call.Pos()))
				return true
			}
			if len(call.Args) == 2 {
				src.plain = append(src.plain, muxDoor{pattern: pattern, handler: call.Args[1]})
			}
		}
		return true
	})
}

// isMuxRegistration reports whether a selector is a call on something's `mux`
// field — s.mux.HandleFunc and friends — as opposed to any other method that
// happens to share the name.
func isMuxRegistration(sel *ast.SelectorExpr) bool {
	recv, ok := sel.X.(*ast.SelectorExpr)
	return ok && recv.Sel.Name == "mux"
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
// It asserts over EVERY door the package registers outside /api/cli/, not
// just the CLI family, because the property is the same one everywhere: a
// handler the role gate does not stand in front of must not be resolving a
// service credential. A browser page passes it trivially, which is the
// correct answer for a browser page.
func TestAuthCLIFamilyResolvesOnlyPersons(t *testing.T) {
	src := scanCLISource(t)
	for _, d := range src.plain {
		switch h := d.handler.(type) {
		case *ast.SelectorExpr:
			assertResolvesOnlyPersons(t, src, d.pattern, src.funcs[h.Sel.Name])
		case *ast.Ident:
			assertResolvesOnlyPersons(t, src, d.pattern, src.funcs[h.Name])
		case *ast.FuncLit:
			assertBodyResolvesOnlyPersons(t, src, d.pattern, h.Body)
		default:
			t.Errorf("%s: handler is neither a named function nor a literal; this test cannot see inside it", d.pattern)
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
			t.Errorf("%s: not found as a plain mux registration; either it moved or the walker is broken", pattern)
		}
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
// SERVICE credential and CLITokenAddress is the raw resolver cliUser wraps;
// a handler over here calling either one has stopped being person-only, and
// that is precisely the drift this catches.
func assertBodyResolvesOnlyPersons(t *testing.T, src *cliSource, what string, body *ast.BlockStmt) {
	t.Helper()
	if body == nil {
		return
	}
	ast.Inspect(body, func(n ast.Node) bool {
		sel, ok := n.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		switch sel.Sel.Name {
		case "CLIPrincipal", "CLITokenAddress", "principalFrom":
			t.Errorf("%s: resolves a bearer through %s at %s — the /auth/cli/ family must go through cliUser, which answers only for a person",
				what, sel.Sel.Name, src.fset.Position(sel.Pos()))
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
	fx := newConsoleFixture(t)
	tok := serviceToken(t, fx.st, OpsAccountID, "root", "", svcrole.Admin)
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
	if seen != len(closedDoors) || seen != 87 {
		t.Errorf("walked %d closed doors, want all %d (and 87 today: three domain purchase doors, two managed admission doors, the fleet show door, two managed configuration doors, three environment ownership doors, instance-token, three door-key doors, the routes door, the regional placements write, instances-manifest, the app update policy, sidecars-manifest, the route-channel move, three instance update settings doors, two db replica doors, the forwarded db read, seven fleets, the fleet secrets key door, four services, two email credentials, email pause, the build probe, the swap policy, the copy count, the interactive setting, the interactive session door, two app policy doors, two app region doors, the live tenancy read, the layout read, the activation-cancel door, ten system doors, three deployment-wide antivirus, the PDF status door, three platform geoip doors, two pointer digest doors, the hostname history status, the channel resign, two release authorize doors, four store-entitlement doors, two account plan doors, two billing problem doors, the billing house door, and the claimed source door)",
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
	fx.srv.cliRoute("GET /api/cli/probe", svcrole.Allow(svcrole.Publish),
		func(w http.ResponseWriter, r *http.Request) {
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
