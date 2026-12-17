package edge

import (
	"fmt"
	"net/http"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/registry"
)

// #1091 Task 3 (D4): a region HA pool route's derived account-subdomain
// name, <prefix>.<name>.<apps>, serves exactly as its <sqid> host does on
// the members that hold the route, and on a fixed box that only knows it
// through the HA ingress projection and the members' edges files.
//
// The scene is the forward scene (newFwScene): two real edges, annie and
// betty, over one bucket, real TLS and real hop auth, each box's activator a
// fwAct naming the holder ("" serves here). The edges carry no admission
// object; their files are admission-aware, as a member's are.
//
// Peer publications of one alias are ELECTED, not compared with the local
// row: edgesfile.ResolveNameAuthority takes the local claim first and lets
// a peer claim replace it only when edgesfile.DialBeats says so. Between two
// unstamped aliases of the same target the higher lifetime pair
// (incarnation, serving_seq) wins and a tie keeps the earlier (the local
// claim); a stamped claim beats an unstamped one whatever its target. So a
// peer publication at a LOWER pair, or of an unstamped other target, loses
// and changes nothing; a peer publication at a HIGHER pair, or stamped, wins,
// and routeHAIngress then refuses because the winner disagrees with the
// accepted HA ingress route (haingress.go, the NameDialable check).

const (
	poolInc = 3
	poolSeq = 1
)

type poolScene struct {
	*fwScene
	host, alias string
	// files are the extra host entries each box's edges file carries
	// (host -> entry JSON), on top of the view the forward scene needs.
	files map[string]map[string]string
}

func poolNames() (host, alias, sqid string) {
	s := domains.Sqid(2)
	return "a." + s + ".apps.example.test", "a.shopname.apps.example.test", s
}

// poolIngress is the HA ingress projection's entry for the route, as
// provision.HAIngressRoutesFromRecords builds it.
func poolIngress(host, sqid string) registry.Route {
	return registry.Route{Host: host, Account: sqid, App: "a", Pool: "ha", HA: true, Incarnation: poolInc, ServingSeq: poolSeq}
}

// newPoolScene builds the scene with the route a.<s>.apps.example.test and
// its derived alias local on every box in local, the HA ingress projection
// (the route and the alias, as the alias pass's AliasIngress feeds it) on
// both, and every box's edges file publishing what it serves.
func newPoolScene(t *testing.T, local ...string) *poolScene {
	t.Helper()
	host, alias, s := poolNames()
	x := &poolScene{fwScene: newFwScene(t, fwOpts{certs: []string{host, alias}}), host: host, alias: alias,
		files: map[string]map[string]string{"annie": {}, "betty": {}}}
	ingress := poolIngress(host, s)
	for _, b := range []struct {
		name string
		be   *backhaulEdge
		app  *fwAppServer
	}{{"annie", x.a, x.aApp}, {"betty", x.b, x.bApp}} {
		isLocal := false
		for _, l := range local {
			isLocal = isLocal || l == b.name
		}
		if isLocal {
			if err := b.be.reg.Upsert(registry.Route{Host: host, Kind: "instance", Hibernate: true, Addr: b.app.srv.Listener.Addr().String(),
				Status: "ready", Account: s, App: "a", Pool: "ha", Provisioned: true, HA: true, Incarnation: poolInc, ServingSeq: poolSeq}); err != nil {
				t.Fatal(err)
			}
			if err := b.be.reg.SetHA(host); err != nil {
				t.Fatal(err)
			}
			if err := b.be.reg.UpsertAlias(registry.RouteAlias{Alias: alias, Host: host, Account: s, App: "a", DNSStatus: "pointing"}); err != nil {
				t.Fatal(err)
			}
			if err := b.be.edge.Reload(); err != nil {
				t.Fatal(err)
			}
			rt, err := b.be.reg.Get(host)
			if err != nil || rt == nil || !rt.HA || !rt.Provisioned || rt.Incarnation != poolInc || rt.ServingSeq != poolSeq {
				t.Fatalf("setup %s: route = %+v, %v", b.name, rt, err)
			}
			if up, ok := b.be.edge.lookupUpstream(alias); !ok || !up.alias || up.route.Host != host {
				t.Fatalf("setup %s: alias upstream = %+v, %v", b.name, up, ok)
			}
			// What the member's publisher writes for both (edgesfile.go):
			// the route platform-class with its owner and pair, the alias
			// with its primary's owner, pair and target.
			x.files[b.name][host] = poolRouteEntry(s, poolInc, poolSeq)
			x.files[b.name][alias] = poolAliasEntry(s, host, poolInc, poolSeq, 0)
		}
		b.be.edge.SetHAIngressLookup(func(name string) (registry.Route, bool) {
			switch name {
			case host, alias:
				return ingress, true
			}
			return registry.Route{}, false
		})
	}
	x.publish(t)
	return x
}

func poolRouteEntry(sqid string, inc, seq uint64) string {
	return fmt.Sprintf(`{"role":"home","platform":true,"account":%q,"app":"a","incarnation":%d,"serving_seq":%d,"route_account":%q,"route_app":"a"}`, sqid, inc, seq, sqid)
}

func poolAliasEntry(sqid, target string, inc, seq uint64, stamp int64) string {
	stamped := ""
	if stamp != 0 {
		stamped = fmt.Sprintf(`"stamp":%d,`, stamp)
	}
	return fmt.Sprintf(`{"role":"home","platform":false,"alias":true,"account":%q,"app":"a",%s"incarnation":%d,"serving_seq":%d,"target_host":%q}`, sqid, stamped, inc, seq, target)
}

// publish writes every box's edges file (the forward scene's holder view,
// admission-aware, plus x.files) and converges both edges.
func (x *poolScene) publish(t *testing.T) {
	t.Helper()
	gen := time.Now().UTC().Format(time.RFC3339)
	for _, f := range []struct {
		box, eip string
		base     []string
	}{{"annie", x.aEIP, []string{e2eHomedHost, e2eMovedHost}}, {"betty", x.bEIP, []string{e2eSenderHost}}, {"carol", x.deadEIP, nil}} {
		entries := map[string]string{}
		for _, h := range f.base {
			entries[h] = `{"role":"home"}`
		}
		for h, e := range x.files[f.box] {
			entries[h] = e
		}
		if len(entries) == 0 {
			continue
		}
		parts := make([]string, 0, len(entries))
		for h, e := range entries {
			parts = append(parts, fmt.Sprintf("%q:%s", h, e))
		}
		sort.Strings(parts)
		putJSON(t, x.seed, "control/edges/"+f.box+".json", fmt.Sprintf(
			`{"v":1,"box":%q,"eip":%q,"region":"ie","placement":"p","generation":%q,"data_bucket":"bkt","secrets_key_fp":"fp","box_role":"serve","admitted":true,"drained":false,"served_pools":["ha"],"hosts":{%s}}`,
			f.box, f.eip, gen, strings.Join(parts, ",")))
	}
	x.converge(t)
}

// holds makes ref the holder: its activator serves here, the other's names
// it, and every forward dial reaches ref's door.
func (x *poolScene) holds(t *testing.T, ref string) {
	t.Helper()
	switch ref {
	case "annie":
		x.aAct.target, x.bAct.target = "", "annie"
		fwDialTo(t, x.a.tlsAddr)
	case "betty":
		x.aAct.target, x.bAct.target = "betty", ""
		fwDialTo(t, x.b.tlsAddr)
	}
}

// wantServed asks host at be and wants the holder's app to answer it, and
// no HA-unavailable answer on the way.
func (x *poolScene) wantServed(t *testing.T, be *backhaulEdge, from, host, holder string) {
	t.Helper()
	a, b := x.aApp.n.Load(), x.bApp.n.Load()
	resp, body := x.get(t, be, "https://"+host+"/", nil, false)
	if resp.StatusCode != http.StatusOK || body != holder+"|"+host+"|/" {
		t.Fatalf("%s at %s, %s holding: %d %q (answer %q); want 200 from %s's app",
			host, from, holder, resp.StatusCode, body, resp.Header.Get(answerHeader), holder)
	}
	if got := resp.Header.Get(answerHeader); got == "ha-unavailable" {
		t.Fatalf("%s at %s: answered ha-unavailable", host, from)
	}
	da, db := x.aApp.n.Load()-a, x.bApp.n.Load()-b
	want := [2]int64{1, 0}
	if holder == "betty" {
		want = [2]int64{0, 1}
	}
	if [2]int64{da, db} != want {
		t.Fatalf("%s at %s, %s holding: deliveries annie %d betty %d; want %v", host, from, holder, da, db, want)
	}
}

// wantHAUnavailable asks host at be and wants the HA-unavailable answer
// with nothing delivered to either app.
func (x *poolScene) wantHAUnavailable(t *testing.T, be *backhaulEdge, from, host string) {
	t.Helper()
	a, b := x.aApp.n.Load(), x.bApp.n.Load()
	resp, body := x.get(t, be, "https://"+host+"/", nil, false)
	if resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get(answerHeader) != "ha-unavailable" {
		t.Fatalf("%s at %s: %d %q (answer %q); want 503 ha-unavailable", host, from, resp.StatusCode, body, resp.Header.Get(answerHeader))
	}
	if da, db := x.aApp.n.Load()-a, x.bApp.n.Load()-b; da != 0 || db != 0 {
		t.Fatalf("%s at %s: deliveries annie %d betty %d; want none", host, from, da, db)
	}
}

func TestMemberServesDerivedNameLikeSqidHost(t *testing.T) {
	t.Run("both members publish", func(t *testing.T) {
		x := newPoolScene(t, "annie", "betty")
		for _, holder := range []string{"annie", "betty"} {
			x.holds(t, holder)
			for _, host := range []string{x.host, x.alias} {
				x.wantServed(t, x.a, "annie", host, holder)
				x.wantServed(t, x.b, "betty", host, holder)
			}
		}
	})

	// (a) A stale publication LOSES the election and changes nothing:
	// betty's alias at a lower pair than annie's local claim (and the
	// accepted ingress route), or an unstamped alias of another target
	// (two aliases' pairs compare only for one target, so the earlier,
	// local claim keeps it).
	for _, name := range []string{"lower lifetime", "other target"} {
		t.Run("losing "+name, func(t *testing.T) {
			x := newPoolScene(t, "annie", "betty")
			_, _, s := poolNames()
			switch name {
			case "lower lifetime":
				x.files["betty"][x.alias] = poolAliasEntry(s, x.host, poolInc-1, poolSeq, 0)
			case "other target":
				x.files["betty"][x.alias] = poolAliasEntry(s, "b."+s+".apps.example.test", poolInc+1, poolSeq, 0)
			}
			x.publish(t)
			x.holds(t, "annie")
			x.wantServed(t, x.a, "annie", x.alias, "annie")
		})
	}

	// (b) A WINNING publication that disagrees with the accepted ingress
	// route refuses: betty's alias at a higher pair than the route's (same
	// target, so the pairs compare and betty's wins), or a stamped alias of
	// another target (a stamp beats an unstamped claim whatever its
	// target). annie holds, so without the refusal annie's app would
	// answer.
	for _, name := range []string{"higher lifetime", "stamped other target"} {
		t.Run("winning "+name, func(t *testing.T) {
			x := newPoolScene(t, "annie", "betty")
			_, _, s := poolNames()
			switch name {
			case "higher lifetime":
				x.files["betty"][x.alias] = poolAliasEntry(s, x.host, poolInc+1, poolSeq, 0)
			case "stamped other target":
				x.files["betty"][x.alias] = poolAliasEntry(s, "b."+s+".apps.example.test", poolInc, poolSeq, 7)
			}
			x.publish(t)
			x.holds(t, "annie")
			x.wantHAUnavailable(t, x.a, "annie", x.alias)
			// The <sqid> host is untouched by an alias publication.
			x.wantServed(t, x.a, "annie", x.host, "annie")
		})
	}
}

func TestFixedBoxRoutesMemberPublishedDerivedName(t *testing.T) {
	_, _, s := poolNames()
	// annie is the fixed box: no local route, the ingress projection only.
	// betty (a real edge) and carol (a file only) are the members, each
	// publishing the route and the derived alias. betty holds.
	scene := func(t *testing.T, carolAlias string) *poolScene {
		x := newPoolScene(t, "betty")
		if _, ok := x.a.edge.lookupUpstream(x.alias); ok {
			t.Fatal("test bug: the fixed box serves the alias locally")
		}
		x.files["carol"] = map[string]string{x.host: poolRouteEntry(s, poolInc, poolSeq), x.alias: carolAlias}
		x.publish(t)
		x.holds(t, "betty")
		return x
	}
	t.Run("both members agree", func(t *testing.T) {
		x := scene(t, poolAliasEntry(s, "a."+s+".apps.example.test", poolInc, poolSeq, 0))
		for _, host := range []string{x.host, x.alias} {
			asked := x.aAct.asked.Load()
			x.wantServed(t, x.a, "annie", host, "betty")
			// The HA ingress forward (the activator names the holder), not
			// an alias backhaul to whichever box the home map elects.
			if x.aAct.asked.Load() != asked+1 {
				t.Fatalf("%s: annie's activator asked %d times; want once", host, x.aAct.asked.Load()-asked)
			}
		}
	})
	// (a) carol's stale alias (a lower pair) loses to betty's, which agrees
	// with the ingress route: the request still forwards to the holder.
	t.Run("losing lower lifetime", func(t *testing.T) {
		x := scene(t, poolAliasEntry(s, "a."+s+".apps.example.test", poolInc-1, poolSeq, 0))
		x.wantServed(t, x.a, "annie", x.alias, "betty")
	})
	// (b) carol's alias at a higher pair wins and disagrees with the
	// ingress route: ha-unavailable, nothing delivered (haingress.go's
	// NameDialable check, pinned so a change is visible).
	t.Run("winning higher lifetime", func(t *testing.T) {
		x := scene(t, poolAliasEntry(s, "a."+s+".apps.example.test", poolInc+1, poolSeq, 0))
		x.wantHAUnavailable(t, x.a, "annie", x.alias)
		x.wantServed(t, x.a, "annie", x.host, "betty")
	})
}
