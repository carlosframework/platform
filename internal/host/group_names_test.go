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
	} {
		put(domains.ClaimKey(c.Host), c)
	}
	if err := domains.ReconcileAliases(ctx, s, reg, func() time.Time { return now }, nil, nil); err != nil {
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
	required := []string{"exact route", "platform alias", "plain alias", "instance catchall", "delegated catchall", "certificate parent", "replica", "path ambiguity", "sidecar"}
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
		{registry.Route{}, "DemoID DemoHost DemoLifetime DemoExpiresAt ClaimOwnership WakeIncarnation Host Slug Kind Socket Addr Addrs Health Status HoldOp Incarnation ServingSeq SeedSource ImportGate AssetsOff AssetGen LastError Stateless FleetBoxes Copies ReplicaRevision ReplicaIncarnation DBPath Version PrevVersion GoodVersion GoodDigest GoodDemand ServingVersion App Pool Region Channel Environment Tunnel FleetBox FleetLabel Assigned Moved Caps Hibernate HA Runtime Gate RateLimit Canary Replication NextDue StatusNamed Backing Unit Platform Provisioned Seed Args IdleSeconds MaxRunSeconds DNSStatus DNSCheckedAt CertExpiresAt Account Steering UpdateSettings EgressAllow Size PolicyExpiresAt BuildState Replicas Replica CreatedAt"},
		{provision.Record{}, "DemoClaim Demo ReplicaAssignment Coordinator ReplicaDeploy RecordSeq Acquisition Maintenance Schema Host Slug App Account Pool Region Channel CreatedAt CreatedBy FleetBox FleetBoxAt FleetBoxMoved HA Move LastMove ActiveRun Interactive RunKeys Seed Kind Addr Unit Hibernate Runtime Environment StatusNamed Addrs Health Steering Assets AssetGen Gate Incarnation IncarnationMigrating MoveSeq Retired RateLimit Role Replicas Updates Major Pin InstallRequest"},
		{edgeHost{}, "Role Platform Alias Replica Wildcard Account App Stamp Incarnation ServingSeq TargetHost Assets"},
		{domains.Claim{}, "Acquisition RecordIncarnation OwnershipState Schema Host Account App Route CreatedAt CreatedBy Wildcard Catchall Paths Instances Placements Pending PendingUntil"},
		{registry.RouteAlias{}, "Alias Host Account App DNSStatus DNSCheckedAt CertExpiresAt CreatedAt"},
		{registry.RoutePath{}, "Host Prefix Target Account App"},
		{registry.WildcardDomain{}, "Host Account App CreatedAt"},
		{registry.RegionalDomain{}, "Host Target Account App Region CreatedAt"},
		{edgesfile.NameClaim{}, "Source Name Class Account App TargetHost Stamp Incarnation ServingSeq Eligible AdmissionAware Local Dial Box"},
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
		produces := fn.Name.Name == "PlatformAliasFold" || fn.Name.Name == "deriveInstanceAliases" || fn.Name.Name == "deriveRegional"
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.CallExpr:
				if sel, ok := n.Fun.(*ast.SelectorExpr); ok {
					switch sel.Sel.Name {
					case "Upsert", "UpsertAlias", "UpsertPath", "UpsertWildcardDomain", "UpsertRegionalDomain":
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
}

// Demo claims retain exact-route names. RouteFor changes only hold/seed gate
// columns; Reconcile creates that exact destination atomically with its gate.
// abortDemoClaimSeed uses rec.Host for fenced cleanup, never an alias or a new
// name. DemoClaim on Record is a hold descriptor, not a naming input. Reload
// preserves held source names as refusal-only entries. Existing exact-route
// and alias cases remain the name classes; claim gate witnesses live alongside
// the seed and moved implementations.
var groupNameProducerInventory = map[string]string{
	"../provision/demo_claim_seed.go:abortDemoClaimSeed": "e010b4e6b026a0744b7eacf6ffdb09647de6e1541e33ce73e71e7c99964a9f7a",
	"../domains/aliases.go:ReconcileAliasesReport":       "c022beb479d23f0be5f0cb1c591daf9f479507bb7acd2fb9262c1392357c0c61",
	"../domains/aliases.go:deriveInstanceAliases":        "47b40b392927d9c50cab6c350083af24565e4e148cd1b5ddc257e9803153c0c2",
	"../domains/aliases.go:deriveRegional":               "79fd7c432e6b0a9ffd945312851e52af2c450769416ef44ff9a4bea681b44cde",
	"../domains/reconcile.go:Reconcile":                  "8b2848535d0a15117d578ac28c7486997c6ad8960b58b6dca5d4b35cde14eed0",
	"../domains/reconcile.go:mintedRoute":                "dbd2211f62fc606661c6d8258ecfbf18f0b3c865e775522c5b363d01c442fca9",
	"../edge/assetcatch.go:*Edge.AssetOwners":            "2b9ce5620a6defa16f12cb38d389ac59aa594049d37d84746f0a76419ab05b5f",
	"../edge/assetcatch.go:*Edge.serveAssetFar":          "7d358ec272ae74c05764504550bad461096a09d0bfcc108dcbe5485f8f68d643",
	// Demo protections wrap existing proxies and retain refusal-only names.
	// They do not derive or publish a new group-name class. The site demo API
	// proxy is built over an existing exact console row and publishes no name.
	"../edge/edge.go:*Edge.Reload":                        "ab3ad32da2ce50fe852366c42a07496c0748cfb93daa1c7ad68708e73fdfcbbd",
	"../edge/platformalias.go:PlatformAliasFold":          "a18e4963cf88320ef3fb94b666b02838dc12cc3e9b2df3f2cbe2576ca682735f",
	"../edge/regional.go:*Edge.foldRegional":              "b413fad6a8e17530ce0e99c79c521e0a6782b82c04d61d256442b8defe6a427b",
	"../provision/forward.go:forwardRowFor":               "e7294d6a3c96e51646257200f5cedb26aaf491afea23be3d943b3e3f742c4db4",
	"../provision/reconcile.go:Reconcile":                 "cda911d2c5634ea58aafa86e9469a0412ebe70a87588d045b73d67d55f347042",
	"../provision/reconcile.go:RouteFor":                  "304e92d9123c1cc7d756319756c4311ee235266cd6b2290f058c91e45fbe0cc1",
	"../provision/reconcile.go:mintHeld":                  "9fe4ad876c727af36cc06bd0105baf344748c61e6f21ced48e5288a323851344",
	"../provision/seedreconcile.go:purgeAbortedFromLocal": "889e93e6fbd74adf614ba184bcd2f554196eccc4506829c65326a3502e98d89a",
	"../provision/seedrollback.go:removeOrphanedLocal":    "6dd05836ac1d346de23ad555d50bb6c8fcd574cf05b6dfbf916eb0b220d88586",
	// B6 retains the synthetic sidecar name and Kind. HA affects lifetime and
	// nested DB paths only; TestSidecarNeverAdvertisedOrDialled exercises the
	// real stamped record/reconcile/publication path as well as the legacy row.
	"../provision/sidecar_reconcile.go:ReconcileSidecars":       "36b82e9b7ce96372c51f8b88c57a3118ad2da0f1ea0999a9449c29d91023f196",
	"../provision/sidecar_reconcile.go:sidecarRouteFor":         "c8cc26bdb7a0aff550219b1c095fd0289392620465b659cd29e5ef4e7895028a",
	"claimretire_transport.go:ClaimRootHTTP.retire":             "a60c74d0e0461e0a432f9a338aa25799cc0cd9d163c7b6eb803cfb33d55d7c2a",
	"claimunit_binding.go:claimUnitShape.route":                 "f38fd6e10aba680354ee908c255fd34e731fe2d1a22fffd41ac449e8b763dd2c",
	"claimunit_policy.go:claimUnitShapeCheck":                   "45f16830e5ed834995ca573a710f1e390a504b7eb78c3c0465ac70e7f306e50c",
	"claimunit_policy.go:rootClaimRestartShape":                 "1d0370516c32482b1784f4bd4ab0deb042c31120d81f4dc8c417f52b24ef76ac",
	"edgesfile.go:edgesFileWriteClaims":                         "d0908b18fdd13657a74a6ef814d39d0ce6fe3f770da102bda335363b64080cb4",
	"movesheldenv.go:composeHeldEnv":                            "17ad3714758d1c07a71375734c125496855a16ca800eb814bde58283d3a5318b",
	"movesheldrelease_root.go:heldReleaseRoute":                 "10bf824edc963319a38a47b91877b865977b1dc4a27c6e7680c46704289a7df7",
	"movesstage.go:heldReleasePublished":                        "edad51c04a01657b77a9fc469404db5fde51cff1f2c61e243d6a717fb6224e85",
	"movesstage.go:heldReleaseReady":                            "dc3808a59841b680980d9f664253fa62f064bb4af52fe4ba28ca3cf52bab2719",
	"movesstage.go:heldReleaseStaged":                           "f83db93e5a81919ba93e4bb69b78008d54b4b28f7ee233e279dfb4086cf60c1d",
	"rootinventory.go:ClaimRootHTTP.commitRootInventoryPending": "29f5c33f94232cc950bdaa95d3b37867382be11d242ad3085bed808490ca6bca",
	"rootrecord_claim.go:rootClaimRecord":                       "e7f73adcaa45e4dfefc5743f43e9ab83567ac95a74ae0557e789478a58e64da4",
	"rootroute.go:rootRecordRoute":                              "765c71d7baeb75901a8af796fe909841ca9e0b700febf9a62305f909fd821dd6",
	"steering_loop.go:steeredRoutesFromRecords":                 "166200e4058e42ca94727f44cab1db003543b3391544f7b4ca8d26b596f63e16",
}
