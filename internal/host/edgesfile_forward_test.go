package host

// Fleet public routes, Task 6 (spec §4.4, §4.11): the hub's edges file
// publishes exactly what its edge serves. The writer asks
// edge.FleetServeEligible the question Reload asks, about the rows Reload
// asks it about (every forward row; every other row only on a box whose
// tunnels are on), and leaves a refused name out under every alias, instance
// catch-all and wildcard entry too.
//
// Accounts: the fleet's owner is domains.Sqid(7) ("bah") and the second
// account domains.Sqid(8) ("baj"), valid non-ops sqids. Neither "bab"
// (OpsAccount) nor an invalid name owns a fleet here.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/boxroles"
	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/tunnelclient"
)

var (
	fpOwner = domains.Sqid(7) // owns fleet home
	fpOther = domains.Sqid(8) // owns no fleet
)

const (
	fpEligible = "shop.bah.example.com"
	fpRefused  = "shop.baj.example.com"
	fpTunnel   = "tunnel.example.com"
)

// fpGolden is the hub's file for the first test's world, checked in for the
// edge package's issuer test (internal/edge cannot import this package).
var fpGolden = filepath.Join("..", "edge", "testdata", "edges-forward-hub.json")

// setHubEnv sets the two variables edge.HubArmed and edge.TunnelsArmed read.
func setHubEnv(t *testing.T, tunnelHost, fleet string) {
	t.Helper()
	t.Setenv("CARLOS_TUNNEL_HOST", tunnelHost)
	t.Setenv("CARLOS_FLEET", fleet)
}

// fpForward is an eligible-shaped forward row on fleet for account.
func fpForward(host, fleet, account string) registry.Route {
	return registry.Route{Host: host, Kind: registry.KindForward, Slug: "shop", App: "shop",
		Account: account, Region: registry.PlacementTarget(fleet), Channel: "production"}
}

// fpRegistry is a registry holding fleet home, owned by fpOwner.
func fpRegistry(t *testing.T) *registry.Registry {
	t.Helper()
	reg := edgesTestRegistry(t)
	if err := reg.UpsertFleet(registry.Fleet{Name: "home", Account: fpOwner, Bucket: "home-data"}); err != nil {
		t.Fatal(err)
	}
	return reg
}

func fpPutForward(t *testing.T, reg *registry.Registry, rt registry.Route) {
	t.Helper()
	if err := reg.PutForward(rt); err != nil {
		t.Fatalf("PutForward(%s): %v", rt.Host, err)
	}
}

func fpAlias(t *testing.T, reg *registry.Registry, alias, primary, account string) {
	t.Helper()
	if err := reg.UpsertAlias(registry.RouteAlias{Alias: alias, Host: primary, Account: account, App: "shop", DNSStatus: "pointing"}); err != nil {
		t.Fatalf("UpsertAlias(%s): %v", alias, err)
	}
}

// fpWildcard attaches a served catch-all: the "*.<parent>" alias on primary
// and the parent's wildcard_domains row.
func fpWildcard(t *testing.T, reg *registry.Registry, parent, primary, account string) {
	t.Helper()
	if err := reg.UpsertAlias(registry.RouteAlias{Alias: "*." + parent, Host: primary, Account: account, App: "shop"}); err != nil {
		t.Fatal(err)
	}
	if err := reg.UpsertWildcardDomain(registry.WildcardDomain{Host: parent, Account: account, App: "shop"}); err != nil {
		t.Fatal(err)
	}
}

// fpCertOnly attaches a Wildcard claim without Catchall on primary, as the
// domains pass derives it: the plain alias naming the parent itself, and the
// parent's wildcard_domains row (the certificate half only).
func fpCertOnly(t *testing.T, reg *registry.Registry, parent, primary, account string) {
	t.Helper()
	fpAlias(t, reg, parent, primary, account)
	if err := reg.UpsertWildcardDomain(registry.WildcardDomain{Host: parent, Account: account, App: "shop"}); err != nil {
		t.Fatal(err)
	}
}

// fpWorld is the first test's world: two forward rows on fleet home, one of
// the owner's (eligible) and one of the second account's (refused), each with
// an attached custom domain, an instance catch-all name (<slug>.<parent>,
// what deriveInstanceAliases writes), a served wildcard catch-all and a
// certificate-only wildcard claim. Beside them: a hand row of the second
// account on the owner's fleet (refused on the hub) with a platform alias
// sharing its socket and a catch-all claim on that alias, and two parents
// that derive from no refused claim, a certificate-only parent with no local
// primary and a regional parent (regional rows never target a fleet row,
// release.RegionalTarget).
func fpWorld(t *testing.T) *registry.Registry {
	t.Helper()
	reg := fpRegistry(t)
	fpPutForward(t, reg, fpForward(fpEligible, "home", fpOwner))
	fpPutForward(t, reg, fpForward(fpRefused, "home", fpOther))
	fpAlias(t, reg, "tickets.example.com", fpEligible, fpOwner)
	fpAlias(t, reg, "shop.bah-custom.example.com", fpEligible, fpOwner)
	fpWildcard(t, reg, "bah-wild.example.com", fpEligible, fpOwner)
	fpCertOnly(t, reg, "bah-certonly.example.com", fpEligible, fpOwner)
	fpAlias(t, reg, "store.example.com", fpRefused, fpOther)
	fpAlias(t, reg, "shop.baj-custom.example.com", fpRefused, fpOther)
	fpWildcard(t, reg, "baj-wild.example.com", fpRefused, fpOther)
	fpCertOnly(t, reg, "baj-certonly.example.com", fpRefused, fpOther)
	for _, rt := range []registry.Route{
		{Host: "hand.baj.example.com", Kind: "instance", Socket: "/run/carlos/hand.sock", Status: "ready",
			Region: registry.PlacementTarget("home"), Account: fpOther, App: "shop"},
		{Host: "apex.baj.example.com", Kind: "instance", Socket: "/run/carlos/hand.sock", Status: "ready",
			Platform: true, Account: fpOther, App: "shop"},
	} {
		if err := reg.Upsert(rt); err != nil {
			t.Fatal(err)
		}
	}
	fpWildcard(t, reg, "baj-apex.example.com", "apex.baj.example.com", fpOther)
	for _, parent := range []string{"bah-certs.example.com", "bah-regional.example.com"} {
		if err := reg.UpsertWildcardDomain(registry.WildcardDomain{Host: parent, Account: fpOwner, App: "shop"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := reg.ReplaceRegionalSet("bah-regional.example.com", []registry.RegionalDomain{
		{Host: "bah-regional.example.com", Account: fpOwner, App: "shop", Region: "uk"},
	}); err != nil {
		t.Fatal(err)
	}
	return reg
}

var fpEligibleNames = []string{fpEligible, "tickets.example.com", "shop.bah-custom.example.com", "*.bah-wild.example.com", "bah-certonly.example.com"}
var fpRefusedNames = []string{fpRefused, "store.example.com", "shop.baj-custom.example.com", "*.baj-wild.example.com",
	"baj-certonly.example.com", "*.baj-certonly.example.com"}

// fpCertOnlyKeys are the certificate-only entries (role "wildcard"): the
// eligible row's claim, published with its primary, and the two unrelated
// parents, published everywhere.
var fpCertOnlyKeys = []string{"*.bah-certonly.example.com", "*.bah-certs.example.com", "*.bah-regional.example.com"}

// fpRefusedOnTheHub is what the refused claims derive through the platform
// alias of the refused hand row: nothing of it is published on the hub.
var fpRefusedOnTheHub = []string{"hand.baj.example.com", "apex.baj.example.com", "*.baj-apex.example.com"}

// fpWrite runs one writer pass on box "hub" into a fresh store and returns the
// written body.
func fpWrite(t *testing.T, reg *registry.Registry) []byte {
	t.Helper()
	return fpWriteAs(t, reg, edgesFile{Box: "hub"})
}

// fpWriteAs is fpWrite with the writer's identity given (a role source,
// say); its Box must be "hub".
func fpWriteAs(t *testing.T, reg *registry.Registry, ident edgesFile) []byte {
	t.Helper()
	withheldAliasSaid = sync.Map{}
	s := release.NewDirStore(t.TempDir())
	var last []byte
	if err := edgesFileWriteClaims(context.Background(), s, reg, ident, "198.51.100.7", &last, false, nil, false, nil, nil); err != nil {
		t.Fatal(err)
	}
	body, _, err := s.Get(context.Background(), edgesFileKey("hub"))
	if err != nil {
		t.Fatal(err)
	}
	return body
}

// fpHosts parses body's hosts, each entry raw and parsed.
func fpHosts(t *testing.T, body []byte) (map[string]edgeHost, map[string]map[string]json.RawMessage) {
	t.Helper()
	var f edgesFile
	if err := json.Unmarshal(body, &f); err != nil {
		t.Fatal(err)
	}
	var raw struct {
		Hosts map[string]map[string]json.RawMessage `json:"hosts"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		t.Fatal(err)
	}
	return f.Hosts, raw.Hosts
}

func TestEdgesFilePublishesOnlyEligibleForwardRows(t *testing.T) {
	setHubEnv(t, fpTunnel, "")
	body := fpWrite(t, fpWorld(t))
	hosts, raw := fpHosts(t, body)
	for _, n := range fpEligibleNames {
		h, ok := hosts[n]
		if !ok {
			t.Fatalf("%s not published:\n%s", n, body)
		}
		if h.Role != "home" || h.Account != fpOwner || h.App != "shop" {
			t.Errorf("%s = %+v, want role home, account %s, app shop", n, h, fpOwner)
		}
		if _, ok := raw[n]["assets"]; ok {
			t.Errorf("%s carries an assets block: %s", n, body)
		}
	}
	if h := hosts[fpEligible]; !h.Platform || h.Alias {
		t.Errorf("the forward row's own entry = %+v, want platform, not alias", h)
	}
	for _, n := range []string{"tickets.example.com", "shop.bah-custom.example.com", "*.bah-wild.example.com", "bah-certonly.example.com"} {
		if h := hosts[n]; !h.Alias || h.TargetHost != fpEligible {
			t.Errorf("%s = %+v, want an alias served by %s", n, h, fpEligible)
		}
	}
	for _, n := range fpCertOnlyKeys {
		if h, ok := hosts[n]; !ok || h.Role != "wildcard" || !h.Wildcard {
			t.Errorf("%s = %+v, %v; want the certificate half (role wildcard)", n, h, ok)
		}
	}
	for _, n := range append(append([]string{}, fpRefusedNames...), fpRefusedOnTheHub...) {
		if _, ok := hosts[n]; ok {
			t.Errorf("refused name %s published:\n%s", n, body)
		}
	}
	for _, s := range []string{fpOther, "baj-"} {
		if bytes.Contains(body, []byte(s)) {
			t.Errorf("the file names %q, something of the refused row's:\n%s", s, body)
		}
	}
}

func TestEdgesFileOmitsForwardRowsOffTheHub(t *testing.T) {
	for _, c := range []struct{ name, tunnel, fleet string }{
		{"no tunnel host", "", ""},
		{"a fleet box with a tunnel host", fpTunnel, "home"},
		{"a blank tunnel host", "  ", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			setHubEnv(t, c.tunnel, c.fleet)
			reg := fpWorld(t)
			seedRoute(t, reg, "plain.example.com")
			hosts, _ := fpHosts(t, fpWrite(t, reg))
			if _, ok := hosts["plain.example.com"]; !ok {
				t.Fatalf("the positive control is not published: %+v", hosts)
			}
			for _, n := range append(append([]string{"*.bah-certonly.example.com"}, fpEligibleNames...), fpRefusedNames...) {
				if _, ok := hosts[n]; ok {
					t.Errorf("%s published off the hub", n)
				}
			}
			// The parents no refused claim derives stay, on every box.
			for _, n := range []string{"*.bah-certs.example.com", "*.bah-regional.example.com"} {
				if _, ok := hosts[n]; !ok {
					t.Errorf("%s (no refused claim) not published", n)
				}
			}
		})
	}
}

// corruptRow writes value into host's routes column by raw SQL, behind every
// registry writer, asserts it hit exactly one row, and reads the row back
// through a fresh registry.Open(...).Get to prove the value persisted: the
// field the column maps to (registry.ForwardForbidden) is no longer zero.
func corruptRow(t *testing.T, regPath, host string, c registry.ForwardColumn) {
	t.Helper()
	var value any = "x"
	if c.Type == "INTEGER" {
		value = 1
	}
	db, err := sql.Open("sqlite", regPath)
	if err != nil {
		t.Fatalf("corruptRow: open: %v", err)
	}
	res, err := db.Exec(`UPDATE routes SET `+c.Column+` = ? WHERE host = ?`, value, host)
	if err != nil {
		db.Close()
		t.Fatalf("corruptRow(%s, %s): %v", host, c.Column, err)
	}
	n, err := res.RowsAffected()
	db.Close()
	if err != nil || n != 1 {
		t.Fatalf("corruptRow(%s, %s): %d rows affected (%v), want 1", host, c.Column, n, err)
	}
	reg, err := registry.Open(regPath)
	if err != nil {
		t.Fatalf("corruptRow: reopen: %v", err)
	}
	defer reg.Close()
	rt, err := reg.Get(host)
	if err != nil || rt == nil {
		t.Fatalf("corruptRow: Get(%s) = %v, %v", host, rt, err)
	}
	if reflect.ValueOf(*rt).FieldByName(c.Field).IsZero() {
		t.Fatalf("corruptRow: %s.%s (%s) reads back zero after the write", host, c.Field, c.Column)
	}
}

func TestEdgesFileOmitsEachCorruptForwardRow(t *testing.T) {
	setHubEnv(t, fpTunnel, "")
	if len(registry.ForwardForbidden) == 0 {
		t.Fatal("ForwardForbidden is empty")
	}
	for _, c := range registry.ForwardForbidden {
		t.Run(c.Column, func(t *testing.T) {
			reg := fpRegistry(t)
			fpPutForward(t, reg, fpForward(fpEligible, "home", fpOwner))
			fpAlias(t, reg, "tickets.example.com", fpEligible, fpOwner)
			// Positive control: the inert row and its alias publish.
			hosts, _ := fpHosts(t, fpWrite(t, reg))
			for _, n := range []string{fpEligible, "tickets.example.com"} {
				if _, ok := hosts[n]; !ok {
					t.Fatalf("%s not published before the corruption", n)
				}
			}
			corruptRow(t, reg.Path(), fpEligible, c)
			hosts, _ = fpHosts(t, fpWrite(t, reg))
			for _, n := range []string{fpEligible, "tickets.example.com"} {
				if h, ok := hosts[n]; ok {
					t.Errorf("%s published with %s corrupted: %+v", n, c.Column, h)
				}
			}
		})
	}
}

// fpGenerationRe matches the pass's own clock reading, the one field that
// differs between two writes of the same world.
var fpGenerationRe = regexp.MustCompile(`"generation":"[^"]*"`)

func TestEdgesFileForwardGolden(t *testing.T) {
	setHubEnv(t, fpTunnel, "")
	body := fpWrite(t, fpWorld(t))
	got := fpGenerationRe.ReplaceAll(body, []byte(`"generation":"2026-10-30T00:00:00Z"`))
	want, err := os.ReadFile(fpGolden)
	if err != nil {
		t.Fatalf("read golden: %v\nthe written file is:\n%s", err, got)
	}
	if !bytes.Equal(got, bytes.TrimSuffix(want, []byte("\n"))) {
		t.Fatalf("the written file differs from %s. If the change is intended, update the file by hand to:\n%s", fpGolden, got)
	}
}

// A fleet-placed row that is not a forward row is judged where the edge
// judges it: on a box whose tunnels are on, the account rule; elsewhere its
// existing path (a hub-less edge serves it from its socket).
func TestEdgesFileFleetPlacedRowsFollowTheEdgesDispatch(t *testing.T) {
	hand := func(host, account string) registry.Route {
		return registry.Route{Host: host, Kind: "instance", Socket: "/run/carlos/" + host + ".sock", Status: "ready",
			Region: registry.PlacementTarget("home"), Account: account, App: "shop"}
	}
	world := func(t *testing.T) *registry.Registry {
		reg := fpRegistry(t)
		for _, rt := range []registry.Route{
			hand("owner.example.com", fpOwner),
			hand("accountless.example.com", ""),
			hand("other.example.com", fpOther),
			hand("invalid.example.com", "B!"),
			hand("elsewhere.example.com", fpOwner),
		} {
			if rt.Host == "elsewhere.example.com" {
				rt.Region = registry.PlacementTarget("away") // a fleet this box does not hold
			}
			if err := reg.Upsert(rt); err != nil {
				t.Fatal(err)
			}
		}
		fpAlias(t, reg, "www.other.example.com", "other.example.com", fpOther)
		return reg
	}
	refusedOnTunnel := []string{"other.example.com", "www.other.example.com", "invalid.example.com", "elsewhere.example.com"}
	for _, c := range []struct {
		name, tunnel, fleet string
		refused             []string
	}{
		{"hub", fpTunnel, "", refusedOnTunnel},
		{"tunnels on, not the hub", fpTunnel, "home", refusedOnTunnel},
		{"no tunnels", "", "", nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			setHubEnv(t, c.tunnel, c.fleet)
			hosts, _ := fpHosts(t, fpWrite(t, world(t)))
			for _, n := range []string{"owner.example.com", "accountless.example.com", "other.example.com",
				"www.other.example.com", "invalid.example.com", "elsewhere.example.com"} {
				_, published := hosts[n]
				refused := false
				for _, r := range c.refused {
					refused = refused || r == n
				}
				if published == refused {
					t.Errorf("%s published = %v, want %v", n, published, !refused)
				}
			}
		})
	}
}

// fpServedBy is the edge's own answer for the same registry and environment:
// edge.New, the tunnels armed as enableTunnelsFromEnv arms them, one Reload.
func fpServedBy(t *testing.T, reg *registry.Registry) *edge.Edge {
	t.Helper()
	e, err := edge.New(reg, nil)
	if err != nil {
		t.Fatal(err)
	}
	if h := os.Getenv("CARLOS_TUNNEL_HOST"); h != "" {
		e.EnableTunnels(edge.NewTunnelHub(h, nil))
	}
	if err := e.Reload(); err != nil {
		t.Fatal(err)
	}
	return e
}

// fpAnswers reports whether e serves host at all: anything but its
// unknown-host answer (a dead upstream still counts as served).
func fpAnswers(e *edge.Edge, host string) bool {
	// A cancelled request: a served name fails at once at its upstream
	// rather than dialing it; the unknown-host answer does not depend on it.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, httptest.NewRequest("GET", "http://"+host+"/", nil).WithContext(ctx))
	return !(rec.Code == http.StatusNotFound && rec.Body.String() == "unknown host\n")
}

// The edge and the file agree, name by name: every exact name the file
// publishes as served is Allowed by the hub's edge and every name it leaves
// out is not, including a refused host under another row's alias, a platform
// alias of a refused row, and a refused host under a served catch-all.
func TestEdgesFilePublishesWhatTheHubServes(t *testing.T) {
	world := func(t *testing.T) *registry.Registry {
		reg := fpWorld(t)
		// The refused host's own name attached to the eligible row: the edge's
		// alias fold would serve it, and refusedHosts takes it out again.
		fpAlias(t, reg, fpRefused, fpEligible, fpOwner)
		for _, rt := range []registry.Route{
			// A served catch-all row over the refused host's parent.
			{Host: "*.example.com", Kind: "service", Addr: "10.0.0.1:3000", Status: "ready"},
			{Host: "plain.example.com", Kind: "service", Addr: "10.0.0.1:3001", Status: "ready"},
			// A row that is not ready, of no fleet, its name attached below.
			{Host: "a.example.com", Kind: "service", Addr: "10.0.0.1:3002", Status: "creating"},
		} {
			if err := reg.Upsert(rt); err != nil {
				t.Fatal(err)
			}
		}
		// A forward row that is not ready (no writer leaves one so; a hand
		// edit can), its name attached to the plain row: refused all the same.
		fpPutForward(t, reg, fpForward("idle.bah.example.com", "home", fpOwner))
		db, err := sql.Open("sqlite", reg.Path())
		if err != nil {
			t.Fatal(err)
		}
		_, err = db.Exec(`UPDATE routes SET status = 'creating' WHERE host = ?`, "idle.bah.example.com")
		db.Close()
		if err != nil {
			t.Fatal(err)
		}
		fpAlias(t, reg, "idle.bah.example.com", "plain.example.com", "")
		// Aliases of aliases, resolved as Reload's fold resolves them, in
		// name order through the map as it grows: z resolves through a (a
		// sorts first), b does not resolve through y (y sorts after it).
		fpAlias(t, reg, "a.example.com", "plain.example.com", "")
		fpAlias(t, reg, "z.example.com", "a.example.com", "")
		fpAlias(t, reg, "b.example.com", "y.example.com", "")
		fpAlias(t, reg, "y.example.com", "plain.example.com", "")
		return reg
	}
	names := []string{"plain.example.com", "idle.bah.example.com", "a.example.com", "z.example.com", "b.example.com", "y.example.com"}
	for _, l := range [][]string{fpEligibleNames, fpRefusedNames, fpCertOnlyKeys, fpRefusedOnTheHub} {
		names = append(names, l...)
	}
	for _, c := range []struct{ name, tunnel, fleet string }{
		{"hub", fpTunnel, ""},
		{"tunnels on, not the hub", fpTunnel, "home"},
		{"no tunnels", "", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			setHubEnv(t, c.tunnel, c.fleet)
			reg := world(t)
			hosts, _ := fpHosts(t, fpWrite(t, reg))
			e := fpServedBy(t, reg)
			for _, n := range names {
				h, published := hosts[n]
				published = published && h.Role == "home"
				// An exact name: the edge's own admission (Allowed). A
				// catch-all key: whether the edge answers a one-label name
				// under it (Allowed never admits "*.").
				served := e.Allowed(n)
				if parent, ok := strings.CutPrefix(n, "*."); ok {
					served = fpAnswers(e, "probe."+parent)
				}
				if served != published {
					t.Errorf("%s: edge serves %v, file publishes %v (%+v)", n, served, published, h)
				}
			}
			for _, n := range []string{"a.example.com", "z.example.com"} {
				if h := hosts[n]; h.TargetHost != "plain.example.com" {
					t.Errorf("%s = %+v, want an alias served by plain.example.com", n, h)
				}
			}
			if c.name == "hub" {
				if _, ok := hosts[fpEligible]; !ok {
					t.Fatalf("positive control: %s not published on the hub", fpEligible)
				}
				if _, ok := hosts["apex.baj.example.com"]; ok {
					t.Error("the platform alias of a refused row is published")
				}
				// The refused row's own attached names stay refused although
				// its name is attached to the eligible row: neither side
				// resolves them through that alias.
				for _, n := range []string{"store.example.com", "shop.baj-custom.example.com"} {
					if _, ok := hosts[n]; ok || e.Allowed(n) {
						t.Errorf("%s: published %v, served %v; want neither", n, ok, e.Allowed(n))
					}
				}
			}
		})
	}
}

// A forward host publishes no asset block, even on a pass that republishes
// the blocks it last wrote: the instance row the forward row replaced at the
// same host (spec §4.6, a hub-homed app placed onto a fleet) had one, with
// the same owner, and an unsettled pass would otherwise hand it on.
func TestEdgesFileForwardHostPublishesNoAssetBlock(t *testing.T) {
	setHubEnv(t, fpTunnel, "")
	w := newAssetWorld(t)
	if err := w.reg.UpsertFleet(registry.Fleet{Name: "home", Account: fpOwner, Bucket: "home-data"}); err != nil {
		t.Fatal(err)
	}
	assetShip(t, w.store.Store, fpOwner, "v1", "/assets/")
	if err := w.reg.Upsert(registry.Route{Host: fpEligible, Kind: "instance", Socket: "/run/carlos/shop.sock", Status: "ready",
		Account: fpOwner, App: "shop", AssetGen: assetGen1, Version: "v1"}); err != nil {
		t.Fatal(err)
	}
	now := w.clock.now()
	w.auth.recordsPass(now, provision.ReconcileReport{Complete: map[string]bool{fpOwner + "/shop": true}})
	w.auth.aliasPass(now, domains.AliasReport{Complete: true})
	w.pass()
	if h := w.written()[fpEligible]; h.Assets == nil {
		t.Fatalf("positive control: the instance row published no asset block: %+v", h)
	}

	if err := w.reg.Delete(fpEligible); err != nil {
		t.Fatal(err)
	}
	fpPutForward(t, w.reg, fpForward(fpEligible, "home", fpOwner))
	// A records pass runs between the writer's reads: the pass is unsettled
	// and republishes what it last wrote for each host it still names.
	w.policy.betweenReads = func() { w.auth.passBegin(); w.auth.passEnd() }
	w.pass()
	h, ok := w.written()[fpEligible]
	if !ok || !h.Platform {
		t.Fatalf("the forward row is not published: %+v %v", h, ok)
	}
	if h.Assets != nil {
		t.Fatalf("the forward host republished the instance's asset block: %+v", h.Assets)
	}
	w.policy.betweenReads = nil
	w.pass()
	if h := w.written()[fpEligible]; h.Assets != nil {
		t.Fatalf("a settled pass published an asset block for the forward host: %+v", h.Assets)
	}
}

// A forward host's published owner is the forward row's alone, whatever a
// path row on it targets here; a non-forward host keeps the mixed-owner
// rule. Since #1722 the hub does select an ungated hub-local target for a
// fleet forward host's prefix, but Paul ruled (2026-12-06) to leave the
// owner as it was: the edge's door-scope check (doorOwnsRoute) judges the
// FINAL upstream, so a door call that a prefix sends to another app is
// refused at the hub whatever the published owner says.
func TestEdgesFileForwardHostOwnerIgnoresItsPathRows(t *testing.T) {
	setHubEnv(t, fpTunnel, "")
	reg := fpRegistry(t)
	fpPutForward(t, reg, fpForward(fpEligible, "home", fpOwner))
	fpAlias(t, reg, "tickets.example.com", fpEligible, fpOwner)
	ownedRoute(t, reg, "blog.example.com", fpOwner, "blog")
	ownedRoute(t, reg, "plain.example.com", fpOwner, "shop")
	for _, p := range []registry.RoutePath{
		{Host: fpEligible, Prefix: "blog", Target: "blog.example.com", Account: fpOwner, App: "shop"},
		{Host: "plain.example.com", Prefix: "blog", Target: "blog.example.com", Account: fpOwner, App: "shop"},
	} {
		if err := reg.UpsertPath(p); err != nil {
			t.Fatal(err)
		}
	}
	hosts, _ := fpHosts(t, fpWrite(t, reg))
	wantOwner(t, hosts, fpEligible, fpOwner, "shop")
	wantOwner(t, hosts, "tickets.example.com", fpOwner, "shop")
	wantOwner(t, hosts, "plain.example.com", "", "") // the positive control: mixed
}

// fpClaim writes a claim into s as the console's attach door would.
func fpClaim(t *testing.T, s release.Store, c domains.Claim) {
	t.Helper()
	c.Schema = 1
	body, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Put(context.Background(), domains.ClaimKey(c.Host), body, ""); err != nil {
		t.Fatal(err)
	}
}

// fpWildcardRows is the box's wildcard_domains, by parent.
func fpWildcardRows(t *testing.T, reg *registry.Registry) map[string]bool {
	t.Helper()
	wds, err := reg.ListWildcardDomains()
	if err != nil {
		t.Fatal(err)
	}
	out := make(map[string]bool, len(wds))
	for _, w := range wds {
		out[w.Host] = true
	}
	return out
}

// The hub's own wildcard source is its wildcard_domains table, which the
// alias pass writes and its wildcard manager reads for DNS-01 orders when it
// is the elected issuer (wildcard.go's delegated source: these local rows
// plus every other box's published parents). A Wildcard claim whose primary
// is a fleet-placed row the edge refuses derives no row there, and a row an
// earlier pass wrote is retired, so neither the hub's local source nor the
// file it publishes (every other issuer's source) names the parent. That
// covers the claim shapes the edges-file writer cannot trace too: a named
// Route claim whose own host is another local route of the same tenant. A
// claim on an eligible forward row, and one on a row of no fleet, keep
// theirs.
func TestAliasPassDerivesNoWildcardParentForARefusedPrimary(t *testing.T) {
	world := func(t *testing.T) (*registry.Registry, release.Store) {
		reg := fpRegistry(t)
		fpPutForward(t, reg, fpForward(fpEligible, "home", fpOwner))
		fpPutForward(t, reg, fpForward(fpRefused, "home", fpOther))
		for _, rt := range []registry.Route{
			{Host: "plain.example.com", Kind: "service", Addr: "10.0.0.1:3001", Status: "ready", Account: fpOwner, App: "shop"},
			// The refused tenant's own host, served here (no fleet), which
			// its named-Route claim also names.
			{Host: "baj-own.example.com", Kind: "service", Addr: "10.0.0.1:3002", Status: "ready", Account: fpOther, App: "shop"},
			// The refused tenant's hand row on the owner's fleet and a
			// platform alias sharing its socket: the alias has no fleet
			// placement of its own and is refused with its source.
			{Host: "hand.baj.example.com", Kind: "instance", Socket: "/run/carlos/hand.sock", Status: "ready",
				Region: registry.PlacementTarget("home"), Account: fpOther, App: "shop"},
			{Host: "apex.baj.example.com", Kind: "instance", Socket: "/run/carlos/hand.sock", Status: "ready",
				Platform: true, Account: fpOther, App: "shop"},
			// A hand row of the refused tenant that is not ready: Reload does
			// not judge it, so a claim on it is not refused for the fleet.
			{Host: "creating.baj.example.com", Kind: "instance", Socket: "/run/carlos/creating.sock", Status: "creating",
				Region: registry.PlacementTarget("home"), Account: fpOther, App: "shop"},
		} {
			if err := reg.Upsert(rt); err != nil {
				t.Fatal(err)
			}
		}
		// The owner's forward row left not ready by a hand edit: Reload
		// refuses it like an ineligible one.
		fpPutForward(t, reg, fpForward("idle.bah.example.com", "home", fpOwner))
		db, err := sql.Open("sqlite", reg.Path())
		if err != nil {
			t.Fatal(err)
		}
		_, err = db.Exec(`UPDATE routes SET status = 'creating' WHERE host = ?`, "idle.bah.example.com")
		db.Close()
		if err != nil {
			t.Fatal(err)
		}
		// A row an earlier pass wrote for the refused claim.
		if err := reg.UpsertWildcardDomain(registry.WildcardDomain{Host: "baj-wild.example.com", Account: fpOther, App: "shop"}); err != nil {
			t.Fatal(err)
		}
		s := release.NewDirStore(t.TempDir())
		for _, c := range []domains.Claim{
			{Host: "bah-wild.example.com", Account: fpOwner, App: "shop", Route: fpEligible, Wildcard: true, Catchall: true},
			{Host: "plain-wild.example.com", Account: fpOwner, App: "shop", Route: "plain.example.com", Wildcard: true},
			{Host: "baj-wild.example.com", Account: fpOther, App: "shop", Route: fpRefused, Wildcard: true, Catchall: true},
			{Host: "baj-certonly.example.com", Account: fpOther, App: "shop", Route: fpRefused, Wildcard: true},
			{Host: "baj-own.example.com", Account: fpOther, App: "shop", Route: fpRefused, Wildcard: true},
			{Host: "bah-idle.example.com", Account: fpOwner, App: "shop", Route: "idle.bah.example.com", Wildcard: true},
			{Host: "baj-apex.example.com", Account: fpOther, App: "shop", Route: "apex.baj.example.com", Wildcard: true},
			{Host: "baj-creating.example.com", Account: fpOther, App: "shop", Route: "creating.baj.example.com", Wildcard: true},
		} {
			fpClaim(t, s, c)
		}
		return reg, s
	}
	refused := []string{"baj-wild.example.com", "baj-certonly.example.com", "baj-own.example.com", "bah-idle.example.com",
		"baj-apex.example.com"}
	for _, c := range []struct {
		name, tunnel, fleet string
		eligible            []string // derive a row
	}{
		{"hub", fpTunnel, "", []string{"bah-wild.example.com", "plain-wild.example.com", "baj-creating.example.com"}},
		// With no tunnels the hand row is served from its socket, and so
		// is its platform alias: the claim on the alias keeps its parent.
		{"no tunnels", "", "", []string{"plain-wild.example.com", "baj-creating.example.com", "baj-apex.example.com"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			setHubEnv(t, c.tunnel, c.fleet)
			reg, s := world(t)
			if err := aliasPassReporting(context.Background(), s, reg, nil, newAssetAuthority(time.Now), ""); err != nil {
				t.Fatal(err)
			}
			rows := fpWildcardRows(t, reg)
			for _, p := range c.eligible {
				if !rows[p] {
					t.Errorf("positive control: no wildcard_domains row for %s: %v", p, rows)
				}
			}
			for _, p := range append([]string{"bah-wild.example.com"}, refused...) {
				if rows[p] && !slices.Contains(c.eligible, p) {
					t.Errorf("wildcard_domains holds %s, a refused claim's parent: %v", p, rows)
				}
			}
			hosts, _ := fpHosts(t, fpWrite(t, reg))
			for _, p := range refused {
				if h, ok := hosts["*."+p]; ok && !slices.Contains(c.eligible, p) {
					t.Errorf("the published file names *.%s: %+v", p, h)
				}
			}
			for _, p := range c.eligible {
				if _, ok := hosts["*."+p]; !ok {
					t.Errorf("positive control: the published file lacks *.%s", p)
				}
			}
		})
	}
}

// Hub HA spec §3.3 (published half): the hub marks every name it serves
// through a fleet's or a link's channel (edge.FleetServedArm, the set its
// edge exempts from its own tenant admission) "fleet": true, and says
// "fleet_serving": true for itself, so a sender keeps those names eligible
// while the hub boots. No other name is marked, and no box but the hub says
// fleet_serving.

// fpFleetMarked reports whether n's raw entry says "fleet": true.
func fpFleetMarked(raw map[string]map[string]json.RawMessage, n string) bool {
	return string(raw[n]["fleet"]) == "true"
}

// fpFleetServing is the file's raw "fleet_serving", nil when absent.
func fpFleetServing(t *testing.T, body []byte) json.RawMessage {
	t.Helper()
	var top map[string]json.RawMessage
	if err := json.Unmarshal(body, &top); err != nil {
		t.Fatal(err)
	}
	return top["fleet_serving"]
}

// fpPlain is an ordinary instance row of the fleet's owner, on no fleet.
func fpPlain(host string) registry.Route {
	return registry.Route{Host: host, Kind: "instance", Socket: "/run/carlos/" + host + ".sock", Status: "ready",
		Account: fpOwner, App: "plain"}
}

// groupRoleSource is a role source on a box that is a group member.
type groupRoleSource struct{ rolePublication }

func (*groupRoleSource) GroupMember() bool { return true }

func TestEdgesFileMarksFleetNames(t *testing.T) {
	world := func(t *testing.T) *registry.Registry {
		reg := fpRegistry(t)
		fpPutForward(t, reg, fpForward(fpEligible, "home", fpOwner))
		set := fpForward("set.bah.example.com", "home", fpOwner)
		set.Stateless, set.FleetBoxes, set.Copies, set.ReplicaRevision, set.ReplicaIncarnation = true, `["box-a","box-b"]`, 2, 7, "life"
		fpPutForward(t, reg, set)
		if err := reg.Upsert(fpPlain("plain.example.com")); err != nil {
			t.Fatal(err)
		}
		return reg
	}
	t.Run("hub", func(t *testing.T) {
		setHubEnv(t, fpTunnel, "")
		body := fpWrite(t, world(t))
		_, raw := fpHosts(t, body)
		for _, n := range []string{fpEligible, "set.bah.example.com"} {
			if !fpFleetMarked(raw, n) {
				t.Errorf("%s is not marked fleet:\n%s", n, body)
			}
		}
		if _, ok := raw["plain.example.com"]; !ok {
			t.Fatalf("positive control: plain.example.com not published:\n%s", body)
		}
		if _, ok := raw["plain.example.com"]["fleet"]; ok {
			t.Errorf("the plain instance row carries a fleet mark:\n%s", body)
		}
		if got := string(fpFleetServing(t, body)); got != "true" {
			t.Errorf("fleet_serving = %q, want true:\n%s", got, body)
		}
	})
	t.Run("booting hub", func(t *testing.T) {
		// The booting write admission makes (RolePublished) carries both.
		setHubEnv(t, fpTunnel, "")
		body := fpWriteAs(t, world(t), edgesFile{Box: "hub", RoleSource: &rolePublication{role: boxroles.Booting}})
		_, raw := fpHosts(t, body)
		if !bytes.Contains(body, []byte(`"box_role":"booting","admitted":false`)) {
			t.Fatalf("positive control: not a booting write:\n%s", body)
		}
		if !fpFleetMarked(raw, fpEligible) || string(fpFleetServing(t, body)) != "true" {
			t.Errorf("the booting write lacks the fleet mark or fleet_serving:\n%s", body)
		}
	})
	t.Run("fleet box", func(t *testing.T) {
		setHubEnv(t, fpTunnel, "home")
		body := fpWrite(t, world(t))
		_, raw := fpHosts(t, body)
		if _, ok := raw["plain.example.com"]; !ok {
			t.Fatalf("positive control: plain.example.com not published:\n%s", body)
		}
		if fs := fpFleetServing(t, body); fs != nil {
			t.Errorf("a fleet box says fleet_serving %s:\n%s", fs, body)
		}
		if bytes.Contains(body, []byte(`"fleet":`)) {
			t.Errorf("a fleet box marks a name fleet:\n%s", body)
		}
	})
	t.Run("group member hub", func(t *testing.T) {
		// A group member never exempts a fleet arm from its admission
		// (edge.fleetArmAdmitted), so it publishes neither.
		setHubEnv(t, fpTunnel, "")
		body := fpWriteAs(t, world(t), edgesFile{Box: "hub", RoleSource: &groupRoleSource{rolePublication{role: boxroles.Serve, admitted: true}}})
		_, raw := fpHosts(t, body)
		if _, ok := raw[fpEligible]; !ok {
			t.Fatalf("positive control: %s not published:\n%s", fpEligible, body)
		}
		if fs := fpFleetServing(t, body); fs != nil || bytes.Contains(body, []byte(`"fleet":`)) {
			t.Errorf("a group member publishes fleet_serving %s or a fleet mark:\n%s", fs, body)
		}
	})
}

// closedAdmission is a tenant admission that never admits: a booting box's.
type closedAdmission struct{}

func (closedAdmission) TenantAdmitted() bool { return false }

func TestFleetMarkCoversAliasesAndWildcards(t *testing.T) {
	t.Run("marks", func(t *testing.T) {
		setHubEnv(t, fpTunnel, "")
		reg := elLinkWorld(t) // the forward row fpEligible and the link row elLinkHost
		fpAlias(t, reg, "tickets.example.com", fpEligible, fpOwner)
		fpWildcard(t, reg, "bah-wild.example.com", fpEligible, fpOwner)
		// A legacy fleet-placed row (ArmFleet): no Tunnel, the owner's.
		legacy := fpPlain("legacy.bah.example.com")
		legacy.Region = registry.PlacementTarget("home")
		for _, rt := range []registry.Route{legacy, fpPlain("plain.example.com")} {
			if err := reg.Upsert(rt); err != nil {
				t.Fatal(err)
			}
		}
		fpAlias(t, reg, "www.plain.example.com", "plain.example.com", fpOwner)
		body := fpWrite(t, reg)
		_, raw := fpHosts(t, body)
		for _, n := range []string{fpEligible, "tickets.example.com", "*.bah-wild.example.com", elLinkHost, "legacy.bah.example.com"} {
			if !fpFleetMarked(raw, n) {
				t.Errorf("%s is not marked fleet:\n%s", n, body)
			}
		}
		for _, n := range []string{"plain.example.com", "www.plain.example.com"} {
			if _, ok := raw[n]; !ok {
				t.Fatalf("positive control: %s not published:\n%s", n, body)
			}
			if _, ok := raw[n]["fleet"]; ok {
				t.Errorf("%s carries a fleet mark:\n%s", n, body)
			}
		}
	})
	// The real path for the alias name: the booting hub's own writer, a
	// sender's fold of that file, and the hub's edge serving the name
	// through the fleet's tunnel with its tenant admission closed.
	t.Run("real path", func(t *testing.T) {
		const alias = "tickets.example.com"
		reg := fpRegistry(t)
		token := sha256.Sum256([]byte("pi-1-token"))
		if err := reg.AddFleetBox(registry.FleetBox{Fleet: "home", Label: "pi-1", TokenHash: hex.EncodeToString(token[:]), Status: "active"}); err != nil {
			t.Fatal(err)
		}
		fpPutForward(t, reg, fpForward(fpEligible, "home", fpOwner))
		fpAlias(t, reg, alias, fpEligible, fpOwner)
		e, err := edge.New(reg, nil)
		if err != nil {
			t.Fatal(err)
		}
		srv := httptest.NewUnstartedServer(e)
		t.Cleanup(srv.Close)
		tunnelHost, _, err := net.SplitHostPort(srv.Listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		setHubEnv(t, tunnelHost, "")
		tunnels := edge.NewTunnelHub(tunnelHost, nil)
		e.EnableTunnels(tunnels)
		edge.WithHAAdmission(closedAdmission{})(e)
		if err := e.Reload(); err != nil {
			t.Fatal(err)
		}
		srv.Start()

		body := fpWriteAs(t, reg, edgesFile{Box: "hub", RoleSource: &rolePublication{role: boxroles.Booting}})
		if !bytes.Contains(body, []byte(`"box_role":"booting","admitted":false`)) {
			t.Fatalf("positive control: not a booting write:\n%s", body)
		}
		box, ok, err := edge.FoldedHome(map[string][]byte{edgesFileKey("hub"): body}, "sender", alias)
		if err != nil || !ok || box != "hub" {
			t.Fatalf("a sender folds %s to %q, %v (%v); want the booting hub:\n%s", alias, box, ok, err, body)
		}

		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			tunnelclient.Loop(ctx, tunnelclient.Config{URL: srv.URL, Name: "home/pi-1", Token: "pi-1-token",
				Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "pi-1") }),
				Logf:    func(string, ...any) {}})
		}()
		t.Cleanup(func() {
			cancel()
			tunnels.CloseChannel("home/pi-1")
			<-done
		})
		replicaHostWait(t, "connected pi-1", func() bool { return tunnels.State("home/pi-1") == "connected" })
		req, err := http.NewRequest("GET", srv.URL+"/", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Host = alias
		res, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(res.Body)
		res.Body.Close()
		if err != nil || res.StatusCode != http.StatusOK || string(got) != "pi-1" {
			t.Fatalf("the hub answers %s with %d %q (%v), want 200 %q", alias, res.StatusCode, got, err, "pi-1")
		}
	})
}
