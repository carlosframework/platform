package host

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

type groupNameCase struct {
	class, name                                string
	route, alias, wildcard, replica, ambiguous bool
}

func groupNameCases(acct string) []groupNameCase {
	return []groupNameCase{
		{class: "exact route", name: "shop.example.com", route: true},
		{class: "platform alias", name: "shop." + acct + ".apps.test", route: true},
		{class: "plain alias", name: "alias.customer.test", alias: true},
		{class: "instance catchall", name: "shop.instances.test", alias: true},
		{class: "account namespace", name: "shop.harbour.apps.test", alias: true},
		{class: "delegated catchall", name: "*.customer.test", alias: true, wildcard: true},
		{class: "certificate parent", name: "*.cert.test", wildcard: true},
		{class: "replica", name: "replica.example.com", route: true, replica: true},
		{class: "path ambiguity", name: "mixed.example.com", route: true, ambiguous: true},
		{class: "sidecar", name: provision.SidecarHost("bot", "shop", acct)},
	}
}

func TestGroupNamesBeforeAdmission(t *testing.T) {
	ctx := t.Context()
	s := release.NewDirStore(t.TempDir())
	reg := edgesTestRegistry(t)
	now := time.Now()
	acct := domains.Sqid(2)
	put := func(key string, v any) {
		t.Helper()
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = s.Put(ctx, key, b, ""); err != nil {
			t.Fatal(err)
		}
	}
	put(domains.AccountManifestKey(acct), map[string]any{"id": 2, "sqid": acct, "name": "shop", "created_at": now})
	if err := provision.PutManifest(ctx, s, acct, "shop", provision.Manifest{Schema: 1, App: "shop", Domain: "apps.test"}); err != nil {
		t.Fatal(err)
	}
	for _, host := range []string{"shop.example.com", "replica.example.com", "mixed.example.com"} {
		rec := provision.Record{Schema: 1, Host: host, Slug: "shop", App: "shop", Account: acct, Channel: "stable", CreatedAt: now}
		if host == "replica.example.com" {
			rec.Role = "replica"
			rec.Slug = "replica"
		}
		if host == "mixed.example.com" {
			rec.Slug = "mixed"
		}
		if err := provision.CreateRecord(ctx, s, rec); err != nil {
			t.Fatal(err)
		}
	}
	if err := provision.PutSidecarManifest(ctx, s, acct, "shop", provision.SidecarManifest{Schema: 1, App: "shop", Args: []string{"run"}, Channel: "stable"}); err != nil {
		t.Fatal(err)
	}
	if err := provision.CreateSidecarRecord(ctx, s, provision.SidecarRecord{Schema: 1, Name: "bot", Host: provision.SidecarHost("bot", "shop", acct), App: "shop", Account: acct, Channel: "stable"}); err != nil {
		t.Fatal(err)
	}
	admission := newFixedAdmission(func(k string) string {
		switch k {
		case "CARLOS_GROUP_ADMISSION", "CARLOS_REGION_HA":
			return "1"
		case "CARLOS_BOX_REFERENCE":
			return "group"
		}
		return ""
	}, admissionHealth())
	admission.readerSelf = "g-closed"
	admission.readers = func() edgesfile.ReaderSnapshot {
		return edgesfile.ReaderSnapshot{Complete: true, CheckedAt: now}
	}
	if err := reconcileSerialized(ctx, s, reg, provision.ReconcileConfig{DataDir: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	if rt, err := reg.Get("shop.example.com"); err != nil || rt == nil || rt.Status != "ready" || admission.TenantAdmitted() {
		t.Fatalf("reconcile before hook: %+v %v", rt, err)
	}
	// The platform pass derives an alias from the reconciled instance socket.
	cfg := domains.Config{AppsDomain: "apps.test", Now: func() time.Time { return now }, EdgeIPs: func() []string { return []string{"192.0.2.1"} }, Resolve: func(string) ([]string, error) { return []string{"192.0.2.1"}, nil }}
	if err := domains.Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	for _, c := range []domains.Claim{
		{Schema: 1, Host: "alias.customer.test", Account: acct, App: "shop", Route: "shop.example.com"},
		{Schema: 1, Host: "customer.test", Account: acct, App: "shop", Route: "shop.example.com", Wildcard: true, Catchall: true},
		{Schema: 1, Host: "cert.test", Account: acct, App: "shop", Route: "shop.example.com", Wildcard: true},
		{Schema: 1, Host: "instances.test", Account: acct, App: "shop"},
		{Schema: 1, Host: "*.instances.test", Account: acct, App: "shop", Instances: true},
		{Schema: 1, Host: domains.NamespaceHost("harbour", "apps.test"), Account: acct, AccountNamespace: true},
	} {
		put(domains.ClaimKey(c.Host), c)
	}
	// With the apps domain, as the agent's alias pass runs it: the account
	// namespace derives shop.harbour.apps.test beside the minted
	// shop.<acct>.apps.test (account subdomains spec §4.4).
	if err := domains.ReconcileAliasesReport(ctx, s, reg, func() time.Time { return now }, nil, nil, &domains.AliasReport{AppsDomain: "apps.test"}); err != nil {
		t.Fatal(err)
	}
	if err := domains.Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	aliases, err := reg.ListAliases()
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range aliases {
		if err := reg.SetAliasDNSStatus(a.Alias, "pointing", now.Unix()); err != nil {
			t.Fatal(err)
		}
	}
	// A path owned by the other account makes remote owner authorization unknown.
	if err := reg.Upsert(registry.Route{Host: "other.example.net", Kind: "service", Status: "ready", Addr: "127.0.0.1:9", Account: "other", App: "other"}); err != nil {
		t.Fatal(err)
	}
	if err := reg.UpsertPath(registry.RoutePath{Host: "mixed.example.com", Prefix: "other", Target: "other.example.net", Account: acct, App: "shop"}); err != nil {
		t.Fatal(err)
	}
	if err := status.WriteBox(ctx, s, status.Box{Label: "g-closed", GeneratedAt: now}); err != nil {
		t.Fatal(err)
	}
	var last []byte
	if err := edgesFilePass(ctx, s, reg, edgesFile{Box: "g-closed", RoleSource: admission}, "192.0.2.1", &last); err != nil {
		t.Fatal(err)
	}
	body, _, err := s.Get(ctx, edgesfile.Key("g-closed"))
	if err != nil {
		t.Fatal(err)
	}
	var f edgesFile
	if err = json.Unmarshal(body, &f); err != nil {
		t.Fatal(err)
	}
	routes, complete := edgesfile.DeploymentRoutesComplete(ctx, s, now)
	if !complete {
		t.Fatal("incomplete routes")
	}
	for _, tc := range groupNameCases(acct) {
		t.Run(tc.class, func(t *testing.T) {
			h, exists := f.Hosts[tc.name]
			if tc.class == "sidecar" {
				if exists || routes[tc.name] {
					t.Fatal("sidecar published")
				}
				return
			}
			if !exists || h.Alias != tc.alias || h.Wildcard != tc.wildcard || h.Replica != tc.replica {
				t.Fatalf("publication %s = %+v (%v)", tc.name, h, exists)
			}
			if routes[tc.name] != tc.route {
				t.Errorf("route existence %s = %v; want %v", tc.name, routes[tc.name], tc.route)
			}
			if tc.ambiguous && (h.Account != "" || h.App != "") {
				t.Error("ambiguous path owner published")
			}
			// An admitted foreign alias is never authority for a real closed route.
			peer := []byte(fmt.Sprintf(`{"v":1,"box":"z-peer","eip":"192.0.2.2","hosts":{%q:{"role":"home","alias":true,"account":"other","app":"other","target_host":"other.example.net"}}}`, tc.name))
			bodies := map[string][]byte{edgesfile.Key("g-closed"): body}
			if tc.route {
				bodies[edgesfile.Key("z-peer")] = peer
			}
			if box, ok, err := edge.FoldedHome(bodies, "observer", tc.name); err != nil || ok {
				t.Errorf("closed %s elected %s %v %v", tc.name, box, ok, err)
			}
			var files []edgesfile.PlacementView
			for key, b := range bodies {
				var f edgesfile.PlacementView
				if err := json.Unmarshal(b, &f); err != nil {
					t.Fatal(err)
				}
				f.Key = key
				files = append(files, f)
			}
			won, _, err := edgesfile.ElectHomesForEveryReader(files)
			if err != nil || won[tc.name].Box != "" {
				t.Errorf("console election: %v %v", won, err)
			}
		})
	}
}

// Every producer is pinned as well as its schema: a new derivation must add
// a behavioral row above before the producer's inventory can be renewed.
func TestGroupNameClassCensus(t *testing.T) {
	required := []string{"exact route", "platform alias", "plain alias", "instance catchall", "account namespace", "delegated catchall", "certificate parent", "replica", "path ambiguity", "sidecar"}
	got := map[string]bool{}
	for _, c := range groupNameCases(domains.Sqid(2)) {
		if got[c.class] {
			t.Errorf("duplicate class %s", c.class)
		}
		got[c.class] = true
	}
	for _, name := range required {
		if !got[name] {
			t.Errorf("missing class %s", name)
		}
	}
	if len(got) != len(required) {
		t.Errorf("class inventory: %v", got)
	}
	seen := map[string]bool{}
	for _, dir := range []string{".", "../domains", "../provision", "../edge"} {
		files, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, file := range files {
			if file.IsDir() || !strings.HasSuffix(file.Name(), ".go") || strings.HasSuffix(file.Name(), "_test.go") {
				continue
			}
			path := filepath.Join(dir, file.Name())
			body, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			for name, hash := range groupNameProducers(t, body) {
				key := path + ":" + name
				seen[key] = true
				if want := groupNameProducerInventory[key]; want != hash {
					t.Errorf("producer %q: %q, inventory its name-class consequence", key, hash)
				}
			}
		}
	}
	for key := range groupNameProducerInventory {
		if !seen[key] {
			t.Errorf("removed producer %s: update inventory", key)
		}
	}
	for _, schema := range []struct {
		value  any
		fields string
	}{
		{registry.Route{}, "DemoID DemoHost DemoLifetime DemoExpiresAt ClaimOwnership WakeIncarnation NoDatabase Host Slug Kind Socket Addr Addrs Health Status HoldOp Incarnation ServingSeq SeedSource ImportGate AssetsOff AssetGen PagesOff ImageKeys LastError Stateless FleetBoxes Copies ReplicaRevision ReplicaIncarnation DBPath Version PrevVersion GoodVersion GoodDigest GoodDemand ServingVersion App Pool Region Channel Environment Tunnel FleetBox FleetLabel Assigned Moved Caps Hibernate HA Runtime Gate SignIn RateLimit Canary Replication NextDue StatusNamed Backing Unit Platform Provisioned Seed Args IdleSeconds MaxRunSeconds DNSStatus DNSCheckedAt CertExpiresAt Account Steering UpdateSettings EgressAllow Size PolicyExpiresAt ProcessSizes BuildState Replicas Replica CreatedAt"},
		{provision.Record{}, "DemoClaim Demo ReplicaAssignment Coordinator ReplicaDeploy RecordSeq Acquisition Maintenance Schema Host Slug App Account Pool Region Channel CreatedAt CreatedBy FleetBox FleetBoxAt FleetBoxMoved HA Move LastMove RegionChangedAt ActiveRun Interactive RunKeys Seed Kind Addr Unit Hibernate Runtime Environment StatusNamed Addrs Health Steering Assets AssetGen Pages ImageKeys Gate SignIn GateSince GateIndexGen Incarnation IncarnationMigrating MoveSeq Retired RateLimit Role Replicas Updates Major Pin InstallRequest"},
		{edgeHost{}, "Role Platform Alias Replica Fleet Wildcard Account App Stamp Incarnation ServingSeq TargetHost Assets DNSPointing RouteAccount RouteApp PathFront PathTarget"},
		{domains.Claim{}, "Acquisition RecordIncarnation OwnershipState Schema Host Account App Route CreatedAt CreatedBy Wildcard Catchall Paths Instances AccountNamespace RetiredAt Revision Placements Pending PendingUntil"},
		{registry.RouteAlias{}, "Alias Host Account App DNSStatus DNSCheckedAt CertExpiresAt CreatedAt"},
		{registry.RoutePath{}, "Host Prefix Target Account App"},
		{registry.WildcardDomain{}, "Host Account App CreatedAt"},
		{registry.RegionalDomain{}, "Host Target Account App Region CreatedAt"},
		{edgesfile.NameClaim{}, "Source Name Class Account App TargetHost Stamp Incarnation ServingSeq Eligible Fleet AdmissionAware Local Dial Box"},
	} {
		typ := reflect.TypeOf(schema.value)
		var fields []string
		for i := 0; i < typ.NumField(); i++ {
			fields = append(fields, typ.Field(i).Name)
		}
		if strings.Join(fields, " ") != schema.fields {
			t.Errorf("schema %s: inventory fields %q", typ, strings.Join(fields, " "))
		}
	}
}

// Discover name writers and direct name construction, including new files.
// Hash each producer function, without comments or unrelated declarations.
func groupNameProducers(t *testing.T, body []byte) map[string]string {
	t.Helper()
	fs := token.NewFileSet()
	parsed, err := parser.ParseFile(fs, "producer.go", body, 0)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, decl := range parsed.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		produces := fn.Name.Name == "PlatformAliasFold" || fn.Name.Name == "deriveInstanceAliases" || fn.Name.Name == "deriveRegional" || fn.Name.Name == "deriveHAIngressAliases"
		if fn.Recv != nil {
			var recv bytes.Buffer
			if err := format.Node(&recv, fs, fn.Recv.List[0].Type); err != nil {
				t.Fatal(err)
			}
			if recv.String() == "*haIngressProjection" {
				produces = true
			}
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.CallExpr:
				if sel, ok := n.Fun.(*ast.SelectorExpr); ok {
					switch sel.Sel.Name {
					case "Upsert", "InsertRoute", "AddPlatformRoute", "mintRoute", "UpsertAlias", "UpsertPath", "UpsertWildcardDomain", "UpsertRegionalDomain":
						produces = true
					}
				}
			case *ast.CompositeLit:
				var name string
				switch typ := n.Type.(type) {
				case *ast.Ident:
					name = typ.Name
				case *ast.SelectorExpr:
					name = typ.Sel.Name
				}
				switch name {
				case "Route", "RouteAlias", "RoutePath", "WildcardDomain", "RegionalDomain", "edgeHost", "upstream":
					if len(n.Elts) > 0 {
						produces = true
					}
				}
			}
			return true
		})
		if !produces {
			continue
		}
		var normalized bytes.Buffer
		if err := format.Node(&normalized, fs, fn); err != nil {
			t.Fatal(err)
		}
		name := fn.Name.Name
		if fn.Recv != nil {
			var recv bytes.Buffer
			if err := format.Node(&recv, fs, fn.Recv.List[0].Type); err != nil {
				t.Fatal(err)
			}
			name = recv.String() + "." + name
		}
		out[name] = fmt.Sprintf("%x", sha256.Sum256(normalized.Bytes()))
	}
	return out
}

func TestGroupNameProducerCensusScope(t *testing.T) {
	base := []byte(`package fixture
func produce(r Registry) { r.Upsert(Route{Host: "one"}) }
func unrelated() { println("before") }
`)
	original := groupNameProducers(t, base)
	unrelated := groupNameProducers(t, bytes.ReplaceAll(base, []byte("before"), []byte("after")))
	if !reflect.DeepEqual(original, unrelated) {
		t.Error("unrelated function changed producer inventory")
	}
	changed := groupNameProducers(t, bytes.ReplaceAll(base, []byte("one"), []byte("two")))
	if reflect.DeepEqual(original, changed) {
		t.Error("changed name derivation escaped inventory")
	}
	added := groupNameProducers(t, append(base, []byte(`func another(r Registry) { r.UpsertAlias(RouteAlias{Alias: "new"}) }`)...))
	if len(added) != len(original)+1 {
		t.Error("new name producer escaped inventory")
	}
	mints := groupNameProducers(t, []byte(`package fixture
func fresh(cfg Config, r Registry, rt Route) { cfg.mintRoute(r, rt) }
func conditional(r Registry, rt Route) { r.InsertRoute(rt) }
`))
	if len(mints) != 2 {
		t.Fatalf("guarded mint producers escaped inventory: %v", mints)
	}
	projected := groupNameProducers(t, []byte(`package fixture
func deriveHAIngressAliases(c Claim, rep *AliasReport) { rep.AliasIngress[c.Host] = rep.HAIngressRoutes[c.Route] }
func (p *haIngressProjection) publishAliases(names map[string]Route) { p.aliases.Store(&names) }
`))
	if len(projected) != 2 {
		t.Fatalf("routing-only alias producers escaped inventory: %v", projected)
	}
}

// Demo claims retain exact-route names. RouteFor changes only hold/seed gate
// columns; Reconcile creates that exact destination atomically with its gate.
// abortDemoClaimSeed uses rec.Host for fenced cleanup, never an alias or a new
// name. DemoClaim on Record is a hold descriptor, not a naming input. Reload
// preserves held source names as refusal-only entries. Existing exact-route
// and alias cases remain the name classes; claim gate witnesses live alongside
// the seed and moved implementations.
// Pool-gate changes keep the existing name classes:
//   - HAIngressRoutesFromRecords projects exact instance hosts for forwarding only.
//     Retired names remain refusal-only when HA or in this region; unrelated
//     retired non-HA names are omitted. No new name class or local authority.
//   - Reconcile passes those exact names before the pool filter, retaining stale
//     names as refusals; pool withdrawal removes local rows after stop and release.
//   - ReconcileSidecars withdraws synthetic sidecar names by the same proof.
//   - ReconcileAliasesReport retains regional exact and catchall claim names and
//     their region-selected target; it creates no locally runnable route.
//   - ReconcileAliasesReport with StartupNoRemoval (the startup HA ingress
//     pass only) removes no alias, wildcard or path row and is incomplete;
//     it mints no name and changes no class (fix-incomplete-domains-pass).
//   - Reload blocks ingress for held, unready, import-gated and sidecar names.
//   - foldRegional preserves the regional claim and marks exact-route conflicts.
//   - edgesFileWriteClaims omits local hosts outside the configured pool; it
//     does not publish forwarding-only ingress as home.
//   - deriveHAIngressAliases projects plain aliases and delegated catchalls
//     from accepted claims. Exact names win; pending and instance catchalls
//     are excluded. HAIngressRoutesFromRecords also rejects duplicate hosts.
//   - haIngressProjection publishes exact, alias and regional names in memory.
//     Incomplete evidence retains refusal names; lookup binds aliases to the
//     primary's owner, pool, region and lifetime. No local route is created.
//
// Edge page cache slice 1 keeps the existing name classes:
//   - RouteFor sets the route's PagesOff from the record's optional Pages
//     switch (registry.Route.PagesOff, provision.Record.Pages); a column of
//     the same exact-route row. It mints, renames or publishes no name.
//   - edgesFileWriteClaims prunes the manifest cache through its new atomic
//     pointer; the hosts it publishes and their classes are unchanged.
//   - Reload keeps the rows it read for the page reload hook, which resets
//     pages and opt-in marks by scope; nothing is added to the route table.
//   - routeScope reads a route's page scope; it produces no name.
//
// Edge image resize (plan 1, Task 5) keeps the existing name classes:
//   - RouteFor sets the route's ImageKeys from the record's image keys
//     (registry.Route.ImageKeys, provision.Record.ImageKeys); a column of
//     the same exact-route row, like PagesOff. It mints, renames or
//     publishes no name.
//
// Linked deployments slice 1 keeps the existing name classes:
//   - edgesFileWriteClaims takes edge.ForwardOwners from fleetArmInputs (the
//     fleets table and, on a hub, the active links' owners), so
//     FleetArmVerdict judges a link-placed forward row (Region "link/<id>")
//     by its link's owner: an eligible one is published in the edges file
//     as a forward row of its own exact host, as a fleet forward row is,
//     and a refused one is withheld the same way. No name is derived.
//   - Reconcile skips a record whose host a link-placed forward row holds:
//     no pass retires a link's row (only the link's own doors remove it),
//     so the record is not applied and nothing is minted over the name.
//   - Reload reads and applies the link channel credentials first
//     (LinkChannelAuth, SetLinkAuth), merges them into the hub's channel
//     set, and judges link-placed forward rows by LinkOwners; an eligible
//     one is served under its exact host down its link's channel (ArmLink),
//     like a fleet forward row. No name is derived or published anew.
//
// Account subdomains (Task 3) add one alias class, "account namespace":
//   - deriveNamespaceAliases derives <prefix>.<name>.<apps> -> the account's
//     own <prefix>.<sqid>.<apps> route, an ordinary route_aliases row of the
//     account's, published and admitted exactly as a plain alias is (the
//     class row above). Exact claims and real routes win; the rows share the
//     instance catch-all's per-box cap. HA names go to AliasIngress only, as
//     deriveHAIngressAliases' do; no local route is created.
//   - deriveInstanceAliases takes that shared budget, and names it keeps on
//     a failed instance listing take it too; its names and classes are
//     unchanged.
//   - repairNamespaceStatus mints no name: it stamps "pointing" on rows of
//     the derived shape (an exact claim's, or one kept for an unread
//     namespace, judged against held and kept names alike) so they publish
//     as the class row above does. Derived rows
//     are written "pointing" whatever the twin's stamp (fix round 1).
//   - ReconcileAliasesReport runs the namespace pass with AliasReport's
//     AppsDomain, writes account_namespaces, keeps an unread namespace's
//     recorded rows and treats a not-found namespace body as a decision.
//
// Member backups 2b keeps the existing name classes:
//   - provision.Record.RegionChangedAt is a timestamp: when a write outside a
//     guarded move last changed the record's region. No producer reads it
//     for a name; it derives, publishes or renames nothing.
//
// Path routes across boxes (#186) keeps the existing name classes:
//   - derivePaths, split out of ReconcileAliasesReport, derives route_paths
//     rows on every box for every path-routed claim host, served here or
//     not; a non-local target derives its row too and is checked at request
//     time. The rows are keyed by the claim's own exact host and name an
//     exact target host: no alias, catch-all or new name is minted. The
//     sidecar-suffix refusals, the local tenancy checks and the cap stand.
//   - ReconcileAliasesReport writes those rows through writePaths; a host
//     whose claim it listed but could not read keeps its rows and leaves
//     the pass incomplete, as regional_domains does. No name class changes.
//   - edgesFileWriteClaims publishes route_account, route_app, path_front and
//     path_target (edgeHost RouteAccount, RouteApp, PathFront, PathTarget)
//     on exact route rows only, never on an alias, platform alias or "*."
//     row: the row's own owner and path eligibility. The hosts it publishes
//     and their classes are unchanged.
//   - edgesFileWriteClaims (#1293) also publishes a plain alias before its
//     DNS sweep stamps it pointing, when edge.DNS01Scope allows its name and
//     account and the edge cache holds a usable per-host certificate for it,
//     marked dns_pointing false. Same class (plain alias, the same exact
//     name, owner and target as once pointing), published earlier; no new
//     name or class is derived.
//   - edgesFileWriteClaims (#1429) also publishes a plain alias before its
//     DNS sweep stamps it pointing when the edge cache holds a usable
//     imported certificate (<alias>+import) bound to the alias row's
//     account and app, read once by domains.ReadImportedCert. Same class,
//     marked dns_pointing false, published earlier; no new name or class.
//   - edgesFileWriteClaims (hub HA §3.3) marks "fleet" each name it
//     already publishes whose row the hub serves through a fleet's or a
//     link's channel (edge.FleetServedArm), an alias, platform alias or
//     served catch-all taking its primary's mark, and says fleet_serving on
//     the hub. The names, owners and classes are unchanged; readers keep
//     such a claim eligible by fleet_serving (edgesfile ClaimEligible, the
//     NameClaim Fleet field), not by the box's admission. No name derived.
//   - Reload (#1722) gives an attached name whose own claim publishes path
//     rows that map in place of its primary's (attachAliasPaths), and folds
//     a fleet forward entry's rows (attachPaths). Prefix maps only: no name
//     is added or removed, and no owner, class or mark changes.
//   - Reload keeps route_paths rows whose host this box does not serve as a
//     remote path map (buildRemotePaths) beside the hosts map, in one
//     published snapshot. It is keyed by a claim's own exact host, skips
//     forward, regional, held, refused and demo-reserved names, and adds no
//     entry to the hosts map: no name is published, derived or made locally
//     served; a selection through it is checked at request time (§5.3).
//
// Early stamps for instance catch-all names (#1516) keep the existing name
// classes:
//   - deriveInstanceAliases also reports, through a callback, each name it
//     wrote or found written whose DNS has never been checked. It derives,
//     writes and caps exactly as before; the report changes no row.
//   - ReconcileAliasesReport collects those names in AliasReport.Unstamped
//     (noteUnstamped),
//     an output the agent uses only to stamp them early
//     (domains.StampHealthHosts). No name is minted, published or renamed.
//
// A no-removal pass keeps regional rows too (#1653, Astra round 2), within
// the existing name classes:
//   - ReconcileAliasesReport hands StartupNoRemoval to writeRegional, which
//     then adds and updates regional_domains rows but removes none: a kept
//     row is one an earlier pass derived from a regional claim, and Reload
//     judges it again against the routes it serves (spec §7.3). No name is
//     minted, published or renamed; the next ordinary pass removes it.
//
// TestHAIngressNamesWithoutLocalRow, TestHAIngressAliasBinding and
// TestHAIngressStartupNames exercise these existing name classes end to end.
//
// The sign-in gate (#852) re-pins four producers and adds no name class:
// deriveNamespaceAliases calls domains.SplitUnderApps, the exported name of
// splitUnderApps; RouteFor copies the record's SignInColumn onto the route;
// Reconcile repairs the (gate, signin) pair whole through SetGate; and
// PlatformAliasFold's static rule reads Route.Gated (Gate or SignIn), so a
// sign-in app's minted name folds or is refused as a password-gated one's
// (TestPlatformAliasFoldStaticSignin). The Route schema gains SignIn and
// the Record schema SignIn, GateSince and GateIndexGen; none names a host.
var groupNameProducerInventory = map[string]string{
	"../domains/aliases.go:deriveHAIngressAliases":      "1270bb264188aa12930ace74cf721d71b801fa43efd7bee6ebf7eab3f71eb7f1",
	"haingress.go:*haIngressProjection.lookup":          "cfbab465600f42e2da5fd03bfe2a4f229d449bc00b541dc160d5debbaf6db8d0",
	"haingress.go:*haIngressProjection.publishRegional": "31d169e6829b1de0b731f8e11f27fa80635e7b6355f16d7402ad069dde437ab5",
	"haingress.go:*haIngressProjection.publish":         "060b22fd87d0a20f7d3c4b58838139f9b2b86d9da19d7d31dc29152eb31e9132",
	"haingress.go:*haIngressProjection.publishAliases":  "c577688de88de5f13faf189eff94e291075bafb52ca653c70c7b897749ca3482",

	"../provision/haingress.go:HAIngressRoutesFromRecords": "731822d67daf83884aa037e2a42e0dd3358edc9a31cecba45a609672a88dc7c3",
	"../provision/demo_claim_seed.go:abortDemoClaimSeed":   "e010b4e6b026a0744b7eacf6ffdb09647de6e1541e33ce73e71e7c99964a9f7a",
	// Path routes across boxes (#186): paths derived by derivePaths on every
	// box, written by writePaths; an unread claim's rows are kept (above).
	"../domains/aliases.go:ReconcileAliasesReport": "ae6dc23dafea538d7b1ad6cd65ffdffde3031ac2e8185f5fd06dfd0b322b07d7",
	// Path routes across boxes (#186): route_paths rows for every path-routed
	// claim host, local or not, keyed by its exact host; no new name class.
	"../domains/aliases.go:derivePaths":                     "b8ee17573968b7e38090747092e26cfb365aa7c91dcc6a6de122e6c1706bd37f",
	"../domains/aliases.go:deriveInstanceAliases":           "f81d4ea35478d67b610355b71a357c22346f401a68d06c95a9c371351b85147a",
	"../domains/namespacealiases.go:deriveNamespaceAliases": "446af76652e6c97a841426c22a992c1be7c496a59ea1529917707cbbea68bdc6",
	"../domains/namespacealiases.go:repairNamespaceStatus":  "1b9bae5baa6aeb724e484f17edaaafecc1df9d249f7c8723e9581be83b0536c0",
	"../domains/aliases.go:deriveRegional":                  "79fd7c432e6b0a9ffd945312851e52af2c450769416ef44ff9a4bea681b44cde",
	// staticcheck SA4006: the canary pass drops appKeyOwner's app, which
	// canaryPointer (built on appKeyOwner for the same key) replaced before
	// any read; every canary name is minted from the same values; no name
	// class.
	// S3 polling 5: Reconcile's apps steps (1c, 1b, 1d, 2, 3), the minting
	// among them, move verbatim into reconcileApps behind a registry seam,
	// so the producer is reconcileApps and Reconcile no longer mints. Same
	// names from the same values; planApps runs the same code over a
	// recording registry that mints nothing. No new name class.
	// It now mints with AddPlatformRoute, which writes only while the source
	// is as listed and nothing is at the hostname. Same names.
	// #2117: a hostname the import journal holds is minted and stamped by no
	// pass until the import is over, and the only route a mint writes over is
	// the platform's own canary address. No new name.
	"../domains/reconcile.go:reconcileApps":   "a335d42842cbca3cd4fd503ef629c91c713b4f004119a5aa46a5df8deb4fc4f4",
	"../domains/reconcile.go:mintedRoute":     "dbd2211f62fc606661c6d8258ecfbf18f0b3c865e775522c5b363d01c442fca9",
	"../edge/assetcatch.go:*Edge.AssetOwners": "2b9ce5620a6defa16f12cb38d389ac59aa594049d37d84746f0a76419ab05b5f",
	// Name resolution and owner binding unchanged in class; farForward now resolves owner and destination from one snapshot via backhaul; no new name class produced.
	// Instance usage: serveAssetFar passes the instance host (the asset block's Primary when it equals host, else "") to the usage meter's Record. No new name and no new name class is produced.
	// App edge rules (#1689 R3 I1): serveAssetFar's first step for an
	// owner, and again after a joined flight's wait, is
	// deferredDeliveryAllowed on the route it already built from the owner's
	// account and app; a refusal returns false (the request goes on to its
	// home as an ordinary backhaul) or is forwarded. leadAssetFill takes the
	// same route to ask again before a buffered delivery. It only forwards
	// instead of serving; no name is derived, published or routed anew; no
	// name class.
	"../edge/assetcatch.go:*Edge.serveAssetFar": "ef6b7a6fd20553169f4e1e15f981e306b9a65f7023b5f27afc7ac425007f44b0",
	// Demo protections wrap existing proxies and retain refusal-only names.
	// They do not derive or publish a new group-name class. The site demo API
	// proxy is built over an existing exact console row and publishes no name.
	// Edge page cache slice 1: Reload also keeps the rows it read
	// (pageRoutes) for the page reload hook; no entry is added or renamed.
	// Held requests move speed: the six tenant proxies' response hook is
	// wrapped by classifyMoveStreams, which reads only the response head to
	// mark a stream for a move's cut; no name is derived, published or routed.
	// Linked deployments slice 1: link channel auth is applied first and a
	// link-placed forward row is served under its exact host down its
	// link's channel (ArmLink); no name is derived (see above).
	// Stateless replicas #511 drill 3 (R23): for a replica-set row, Reload
	// reads the host's own entry in the map it replaces and keeps a
	// replicaHandoff (the replaced forward row's fleet and box) on the new
	// entry, so that box serves the same host until a copy of the set has
	// risen. It serves the host's existing name through an existing channel;
	// no name is derived, published, renamed or routed anew; no name class.
	// Review round 3: an activator-owned row's app socket proxy is built
	// with ManyCopies(t), the row's copy count, which only scopes when an
	// outside stop may refuse a request; no name class.
	// R28: before publishing, Reload hands the map it replaces and the new
	// one to noteRetiredCopies, which remembers, for a grace, the names of
	// this box's replica copies that left the map, so their tunnel requests
	// are refused for the hub to retry; it publishes, derives and routes no
	// name; no name class. Review round 1: an activator-owned replica row's
	// app socket proxy also gets that memory's retiring check, which only
	// ends a dial hold and refuses; no name class.
	// Path routes across boxes (#186): rows for hosts this box does not
	// serve build the remote path map (buildRemotePaths), published with
	// the hosts map as one routeTable; no entry is added to the hosts map,
	// no name is derived or published; no name class (see above).
	// sec-h5-edge-availability (H5-M5): an ArmReplica entry's proxy is
	// wrapped in replicaBodyProxy, which takes a replayable request body
	// whole under bufferBody's bounds before the same replica transport;
	// the entry's host, arm and channel are unchanged, and no name is
	// derived, published, renamed or routed anew; no name class.
	// Hub HA §3.3: Reload stores its hub test (hubArmed) for the admission
	// check, which only lets a fleet-arm row past this box's tenant
	// admission; it publishes, derives and routes no name; no name class.
	// Hub HA §3.4: the fleet and replica proxies Reload builds get the
	// edge's warm-up, which only holds a request for a channel or a copy
	// before answering as before; the replica body admission
	// (replicaBodyProxy) gets the replica proxy's transport and error
	// handler to wait the same way before it reads a body; no name is
	// derived, published or routed anew; no name class. Whole-branch fix:
	// that wiring moves into newReplicaBodyProxy (the same three values),
	// and only the body admission holds; no name class.
	// App edge rules (#1689 R3): when armed, Reload reads app_edge_rules
	// once and gives each route's upstream its app's compiled rules, a
	// pending mark or an unconfirmed mark (edgeRulesFor), keyed by the
	// route's existing account and app, and publishes the rules map with the
	// hosts map. After the swap it also ends the held streams of a host
	// whose app's compiled rules changed (edgeRulesSame). It adds, renames,
	// derives and routes no name; it only decides what a served request may
	// carry and ends a hold; no name class.
	// Managed fleets 2c-lite Task 1: Reload also reads FleetChannelsHeld
	// (a managed fleet's joining or removing boxes) and installs it with
	// the channel credentials in one SetFleetAuth, so the unlabelled
	// fallback skips those channels; the entries, hosts and names are the
	// same, and no name is derived, published or routed anew; no name class.
	// Merge of main 247d3e9 (2026-12-06): the fleet channel reads move into
	// fleetChannelSets (FleetChannelAuth, FleetChannelsHeld, the link merge,
	// unchanged) to keep Reload under the code-health line limit; same reads,
	// same order, same failures; no name class.
	// Gated static aliases (#1760): the platform-alias fold's take is the
	// named platformAliasEntry (the same source entry, own paths and alias
	// marks), which also marks a folded minted static row staticApex so the
	// regional fold still sees it as a real route; the refusal log line and
	// the final refusal pass are main's. No name derived, published or
	// routed anew; same class.
	"../edge/edge.go:*Edge.Reload": "b41116596bf3a979cecfd6c6d852e2f2d454e97b48b1b2723a0510b86509e9bc",
	// Edge page cache slice 1: routeScope builds an in-memory upstream only to
	// read the route's page scope (account, app, primary host). It publishes,
	// registers and routes no name; no name class.
	"../edge/pagecache.go:routeScope": "0d0ce1202034e50490832377c0d1568abaf1ee363d38b6763781906f8f1cf5ac",
	// Gated static aliases (#1760, Paul's option A): a minted static
	// platform name (socketless static platform row) is served only when
	// its gate status is established. Its app has no static route: refused.
	// No gated static route: unchanged. A gated app: refused when the row
	// is bound or a canary, else served with the entry and gate of the one
	// ready, unbound, gated route of its app (no ungated local route
	// beside it), else refused. The name is the minted apex the domains
	// pass already produced; no name is derived, minted or renamed. Class:
	// it stays a platform name, served with its owner's entry as a socket
	// alias is, or withheld everywhere as a refused row is
	// (FleetArmVerdict carries the refusal); a name attached to a refused
	// one is skipped, as main skips an attachment of any refused row.
	// One owner for every kind: a socket alias with no owner of its own is
	// refused, and a minted row of any other kind without a socket is
	// judged by proxiedFold over its app's routes (served with its owner's
	// entry, left alone, or refused). It only
	// withholds or folds a name the domains pass already minted; no name is
	// derived, minted or renamed; same class.
	"../edge/platformalias.go:PlatformAliasFold": "da2a987144abef0eae50ae3f833a3bd3289d1b0cf8dae7b5768d85bd9529326c",
	// Gated static aliases (#1760, Astra R3 P1.3): a folded minted static
	// row (upstream.staticApex) counts as a real route in the collision
	// check, so a regional name over it is denied as it was on main, where
	// that row was its own entry; no name derived, published or routed
	// anew; same class.
	"../edge/regional.go:*Edge.foldRegional": "5a39592a90dfcb3a6d006e98c3ab02b10fedbff3e132cf906e260e3f1568e2e9",
	"../provision/forward.go:forwardRowFor":  "e7294d6a3c96e51646257200f5cedb26aaf491afea23be3d943b3e3f742c4db4",
	// Stateless replicas #511 drill 1 (F4): the stateless binding callback
	// is handed the row as convergeOwned left it (one local registry Get
	// of the same host; a failed read is logged and bound next pass). The
	// binding's host, fleet and boxes are the record's and row's as
	// before; no name is derived, minted or published; same class.
	// Fleet seeded create slice 1 (#1139, Task 4): the per-record seed
	// dispatch asks abortRetiresRow(rec) instead of comparing the seed's
	// kind to KindReplica, so an aborted file seed's row is retired as a
	// --from seed's; a seed-kind dispatch only, no name derived, minted or
	// published, no name-class consequence.
	// Managed fleets 2b-2 Task 3: Reconcile and ReconcileSidecars return
	// before any list, mint or removal while ReconcileConfig.Joining is true;
	// no name class is added or changed (a joining box produces none).
	// The code-health split moved that guard, withdrawPools, the demo claim
	// holds and the Now default, in order, to ReconcileConfig.passStart; no
	// name is derived, minted or published there, same class.
	// Shared record walk (fleet first reconcile Task 5): the pass's own
	// scan lists through cfg.liveWalk(s); the same keys are read and the
	// same records decide every name. No name-class consequence.
	// H2 flat-tier: one log line's text ("the box's layout could not be
	// decided"); no name derived, minted or published differently, same
	// class.
	// S3 polling part 4 (#336): the scan start moved unchanged into
	// ReconcileConfig.instanceScan, which on the agent's filtered pass
	// (JudgeSelected) judges only the records this box can act on, and the
	// removal phase keeps a row whose host the filtered scan skipped. The
	// filter changes which slots are read, not which names are produced: a
	// judged record derives, mints and publishes the same names; a skipped
	// one is one this box would not act on. No name-class consequence.
	// Process sizes (#1743, Task 7): a minted row also carries the app
	// policy's process_sizes column beside its other policy columns; a
	// policy column only, no name derived, minted or published, same class.
	// Then (#1743, code-health): the four policy columns are stamped by
	// appPolicyCols.stamp instead of three assignments; same columns.
	// #1985 routes new, held and sidecar inserts through mintRoute.
	// It preserves the exact or synthetic name supplied by each caller.
	"../provision/claimassembly.go:ReconcileConfig.mintRoute": "988cb2e0ef180022aaf857017f010976ea16be9132174f1a933f7b795d2b571f",
	// Quick moves slice 1: a row this box has lost during a move may be minted
	// held instead of ready, and one it has may be held in place. The held mint
	// takes the record's own host, as it did, and a hold names nothing new, so
	// no name class changes.
	"../provision/reconcile.go:Reconcile": "b5430dc20e2b70a648f7e4245ecded76d7cc1bd45068a37527fdd8cdf7b8ef17",
	// Resident replicas use nested local paths; exact-route names and owners do not change.
	"../provision/reconcile.go:RouteFor": "2db9736e95d73fc16b71ca2fe9c987cde987df5b3dca5b24878f90f3996c5b56",
	// Process sizes (#1743, Task 7): a held mint also carries the app
	// policy's process_sizes column; a policy column only, same class.
	// Then stamped by appPolicyCols.stamp (#1743, code-health); same columns.
	"../provision/reconcile.go:mintHeld":                  "b467c1deffa60114d9873cf7dd52742827d1b7236ac1ebd18442f68686723dc2",
	"../provision/seedreconcile.go:purgeAbortedFromLocal": "889e93e6fbd74adf614ba184bcd2f554196eccc4506829c65326a3502e98d89a",
	"../provision/seedrollback.go:removeOrphanedLocal":    "6dd05836ac1d346de23ad555d50bb6c8fcd574cf05b6dfbf916eb0b220d88586",
	// B6 retains the synthetic sidecar name and Kind. HA affects lifetime and
	// nested DB paths only; TestSidecarNeverAdvertisedOrDialled exercises the
	// real stamped record/reconcile/publication path as well as the legacy row.
	// Shared record walk (Task 5): the scan lists through the pass's walk;
	// same keys and records, no name-class consequence.
	"../provision/sidecar_reconcile.go:ReconcileSidecars":       "cc3d47c519baeb112a1997c964927cf23a65c8cf9583361513f593cc0df8eea5",
	"../provision/sidecar_reconcile.go:sidecarRouteFor":         "c8cc26bdb7a0aff550219b1c095fd0289392620465b659cd29e5ef4e7895028a",
	"claimretire_transport.go:ClaimRootHTTP.retire":             "a60c74d0e0461e0a432f9a338aa25799cc0cd9d163c7b6eb803cfb33d55d7c2a",
	"claimunit_binding.go:claimUnitShape.route":                 "f38fd6e10aba680354ee908c255fd34e731fe2d1a22fffd41ac449e8b763dd2c",
	"claimunit_policy.go:claimUnitShapeCheck":                   "45f16830e5ed834995ca573a710f1e390a504b7eb78c3c0465ac70e7f306e50c",
	"claimunit_policy.go:rootClaimRestartShape":                 "1d0370516c32482b1784f4bd4ab0deb042c31120d81f4dc8c417f52b24ef76ac",
	"edgesfile.go:edgesFileWriteClaims":                         "d6a2be750c81db5dbf75814bac00238c4b14fcb562b490f6d2e12f6baba5cdea", // held floor capability: constant ha_handover=1 on every pass; linked deployments: link forward rows published as exact forward names; path routes across boxes (#186): route owner and path_front/path_target on exact route rows only; pre-issued plain aliases before pointing (#1293), same class, dns_pointing false; imported-certificate aliases before pointing (#1429), same class, dns_pointing false, bound to the alias row's account and app; hub HA §3.3: fleet mark and fleet_serving on the names it already publishes; #1091: a group member leaves its route rows without a dns_pointing mark (no stamper runs there), as before it carried the apps domain; no name or class derivation
	"movesheldenv.go:composeHeldEnv":                            "1cb5bf7411a856b1e6c8625da51085ca7912963cdbf1c393355231a1eb3b1046", // PQ secrets slice 1a (Task 5): appconfig.Keys in place of the P-256 key, passed to RenderEnv; key plumbing only, same held render and names, no name-class consequence
	"movesheldrelease_root.go:heldReleaseRoute":                 "10bf824edc963319a38a47b91877b865977b1dc4a27c6e7680c46704289a7df7",
	"movesstage.go:heldReleasePublished":                        "edad51c04a01657b77a9fc469404db5fde51cff1f2c61e243d6a717fb6224e85",
	"movesstage.go:heldReleaseReady":                            "dc3808a59841b680980d9f664253fa62f064bb4af52fe4ba28ca3cf52bab2719",
	"movesstage.go:heldReleaseStaged":                           "f83db93e5a81919ba93e4bb69b78008d54b4b28f7ee233e279dfb4086cf60c1d",
	"rootinventory.go:ClaimRootHTTP.commitRootInventoryPending": "29f5c33f94232cc950bdaa95d3b37867382be11d242ad3085bed808490ca6bca",
	"rootrecord_claim.go:rootClaimRecord":                       "e7f73adcaa45e4dfefc5743f43e9ab83567ac95a74ae0557e789478a58e64da4",
	"rootroute.go:rootRecordRoute":                              "765c71d7baeb75901a8af796fe909841ca9e0b700febf9a62305f909fd821dd6",
	"steering_loop.go:steeredRoutesFromRecords":                 "166200e4058e42ca94727f44cab1db003543b3391544f7b4ca8d26b596f63e16",
}
