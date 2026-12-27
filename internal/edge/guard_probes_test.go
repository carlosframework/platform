package edge

import (
	"net/http"
	"testing"

	"github.com/carlosframework/platform/internal/imageurl"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/reqrec"
)

// recordOnlyFor and blockProbesFor are switch maps with one switch on for
// each app in keys.
func recordOnlyFor(keys ...string) map[string]ProtectionSwitches {
	return switchesFor(ProtectionSwitches{RecordOnly: true}, keys)
}

func blockProbesFor(keys ...string) map[string]ProtectionSwitches {
	return switchesFor(ProtectionSwitches{BlockProbes: true}, keys)
}

func switchesFor(sw ProtectionSwitches, keys []string) map[string]ProtectionSwitches {
	m := map[string]ProtectionSwitches{}
	for _, k := range keys {
		m[k] = sw
	}
	return m
}

// The block-probes switch (discussion 2177): an app's owner says it serves
// none of the pages the probe rules name, so the edge refuses them.

// On, a probe gets the hard tier's answer, a 404 with a reference code, and
// never reaches the app. Off, which is every app until its owner says
// otherwise, it is recorded and let through.
func TestBlockProbesRefusesProbes(t *testing.T) {
	g := guardEdge(t, false, false, http.StatusOK, "app")
	if w := g.get("/wp-login.php"); w.Code != 200 || g.upstream.Load() != 1 {
		t.Fatalf("off: %d, upstream %d; want the app's answer", w.Code, g.upstream.Load())
	}

	g.e.SetProtectionSwitches(blockProbesFor("bab/shop"))
	for _, path := range []string{"/wp-login.php", "/blog/xmlrpc.php", "/wp-json/wp/v2/users"} {
		n, records := g.upstream.Load(), len(g.rec.match)
		w := g.get(path)
		ref := w.Header().Get("X-Carlos-Ref")
		if w.Code != 404 || ref == "" || g.upstream.Load() != n {
			t.Fatalf("%s: %d ref %q, upstream %d; want the edge's 404", path, w.Code, ref, g.upstream.Load()-n)
		}
		if len(g.rec.match) != records+1 {
			t.Fatalf("%s: %d records, want 1", path, len(g.rec.match)-records)
		}
		if m := g.rec.match[records]; m.Kind != reqrec.KindBlock || m.Tier != reqrec.TierProbe || m.Ref != ref {
			t.Fatalf("%s: match %+v, want a probe block", path, m)
		}
	}
}

// It refuses the probe rules that watch and nothing else: an admin page is
// one a real visitor opens, and an ordinary page matches no rule.
func TestBlockProbesSparesAdminAndOrdinaryPages(t *testing.T) {
	g := guardEdge(t, false, false, http.StatusOK, "app")
	g.e.SetProtectionSwitches(blockProbesFor("bab/shop"))
	for _, path := range []string{"/", "/admin", "/admin/login", "/administrator", "/events/php-conference"} {
		if w := g.get(path); w.Code != 200 || w.Body.String() != "app" {
			t.Fatalf("%s: %d %q, want the app's answer", path, w.Code, w.Body.String())
		}
	}
}

// Everything that turns refusing off beats it: the app's record-only switch,
// and a box set to watch or off.
func TestBlockProbesYieldsToRecordOnlyAndTheBox(t *testing.T) {
	for name, arm := range map[string]func(*Edge){
		"record only": func(e *Edge) {
			e.SetProtectionSwitches(map[string]ProtectionSwitches{"bab/shop": {RecordOnly: true, BlockProbes: true}})
		},
		"box watches": func(e *Edge) { e.guard = guardWatch },
		"box off":     func(e *Edge) { e.guard = guardOff },
	} {
		g := guardEdge(t, false, false, http.StatusOK, "app")
		g.e.SetProtectionSwitches(blockProbesFor("bab/shop"))
		arm(g.e)
		if w := g.get("/wp-login.php"); w.Code != 200 || g.upstream.Load() != 1 {
			t.Fatalf("%s: %d, upstream %d; want the app's answer", name, w.Code, g.upstream.Load())
		}
	}
}

// The switch is one app's, and an empty map turns it off again.
func TestBlockProbesIsPerApp(t *testing.T) {
	g := guardEdge(t, false, false, http.StatusOK, "app")
	for _, m := range []map[string]ProtectionSwitches{blockProbesFor("bab/other", "bdk/shop"), {"bab/shop": {}}, nil} {
		g.e.SetProtectionSwitches(blockProbesFor("bab/shop"))
		g.e.SetProtectionSwitches(m)
		if w := g.get("/wp-login.php"); w.Code != 200 {
			t.Fatalf("%v: %d, want the app's answer", m, w.Code)
		}
	}
}

// A static site's own file is served whatever the switch says: the edge can
// see that the page exists. A probe for one that does not is refused.
func TestBlockProbesServesAnExistingStaticFile(t *testing.T) {
	g := newBurstStaticRig(t, "", map[string]string{"index.html": "home", "old.php": "still here"})
	g.e.SetProtectionSwitches(blockProbesFor("bab/shop"))
	if w := g.get(burstHost, "/old.php"); w.Code != 200 || w.Body.String() != "still here" {
		t.Fatalf("the site's own file: %d %q", w.Code, w.Body.String())
	}
	if w := g.get(burstHost, "/wp-login.php"); w.Code != 404 || w.Header().Get("X-Carlos-Ref") == "" {
		t.Fatalf("a probe: %d ref %q, want the edge's 404", w.Code, w.Header().Get("X-Carlos-Ref"))
	}
}

// An app on a fleet is refused for at the hub, which cannot see what the
// fleet box serves: the owner's word stands in for that. The client is
// cooling from the burst limit too, which never refuses for a fleet app, and
// that exemption does not weaken this.
func TestBlockProbesCoversFleetApps(t *testing.T) {
	t.Setenv("CARLOS_EDGE_PROTECT", "")
	box := &countingBox{}
	hubURL, hub, _ := forwardHubAndBox(t, []registry.Route{forwardRow(burstHost, "home", fwdOwner)}, nil, box)
	rec := &lockedRecorder{}
	hub.EnableRequestRecords(rec)
	for i := 0; i < burstThreshold; i++ {
		fwdDo(t, hubURL, "GET", burstHost, scanPath(i), "", nil)
	}
	if n := box.count(burstHost); n != burstThreshold {
		t.Fatalf("off: the box saw %d of %d probes", n, burstThreshold)
	}

	rt, ok := hub.lookupUpstream(burstHost)
	if !ok {
		t.Fatal("the hub has no route for the fleet app")
	}
	hub.SetProtectionSwitches(blockProbesFor(burstAppKey(rt.route)))
	before := box.count(burstHost)
	resp, _ := fwdDo(t, hubURL, "GET", burstHost, "/wp-login.php", "", nil)
	if resp.StatusCode != 404 || resp.Header.Get("X-Carlos-Ref") == "" || box.count(burstHost) != before {
		t.Fatalf("on: %d ref %q, box %d; want the hub's 404", resp.StatusCode, resp.Header.Get("X-Carlos-Ref"), box.count(burstHost)-before)
	}
	if m := matchFor(t, rec, "/wp-login.php"); m.Kind != reqrec.KindBlock || m.Tier != reqrec.TierProbe {
		t.Fatalf("match %+v, want a probe block", m)
	}
	if resp, _ := fwdDo(t, hubURL, "GET", burstHost, "/admin", "", nil); resp.StatusCode != 200 {
		t.Fatalf("/admin: %d, want the box's answer", resp.StatusCode)
	}
}

// A request in flight across a change is judged by the switches it started
// with, both of them: turning record only and block probes off together never
// lets one through as (off, on), which neither setting asked for.
func TestProtectionSwitchesChangeTogether(t *testing.T) {
	g := guardEdge(t, false, false, http.StatusOK, "app")
	rt := registry.Route{Host: "app.test", App: "shop", Kind: "instance"}
	both := map[string]ProtectionSwitches{"bab/shop": {RecordOnly: true, BlockProbes: true}}
	g.e.SetProtectionSwitches(both)
	st := g.e.newGuardState(rt)
	g.e.SetProtectionSwitches(nil)
	if st.switches != both["bab/shop"] {
		t.Fatalf("a request in flight saw %+v", st.switches)
	}
	if got := g.e.newGuardState(rt).switches; got != (ProtectionSwitches{}) {
		t.Fatalf("the next request saw %+v", got)
	}
}

func exceptFor(list string, keys ...string) map[string]ProtectionSwitches {
	return switchesFor(ProtectionSwitches{BlockProbes: true, ProbesExcept: list}, keys)
}

// An address the owner excepted reaches the app, and is still recorded as a
// probe that was let through. Everything else on the app is blocked as
// before, a hard rule under the exception included.
func TestBlockProbesExceptions(t *testing.T) {
	g := guardEdge(t, false, false, http.StatusOK, "app")
	g.e.SetProtectionSwitches(exceptFor("/wordpress", "bab/shop"))
	for _, path := range []string{"/wordpress", "/wordpress/2026", "/wordpress/index.php", "/WordPress/"} {
		n, records := g.upstream.Load(), len(g.rec.match)
		if w := g.get(path); w.Code != 200 || g.upstream.Load() != n+1 {
			t.Fatalf("%s: %d, want the app's answer", path, w.Code)
		}
		if len(g.rec.match) != records+1 || g.rec.match[records].Kind != reqrec.KindWatch {
			t.Fatalf("%s: records %+v, want one watch", path, g.rec.match[records:])
		}
	}
	for _, path := range []string{"/wp-login.php", "/wordpressx/a.php", "/wordpress/.env", "/wordpress/../wp-login.php"} {
		n := g.upstream.Load()
		if w := g.get(path); w.Code != 404 || g.upstream.Load() != n {
			t.Fatalf("%s: %d, want the edge's 404", path, w.Code)
		}
	}
	// An image resize is judged by its source, so it is excepted by it too.
	for source, kind := range map[string]reqrec.Kind{"/wordpress/a.php": reqrec.KindWatch, "/a.php": reqrec.KindBlock} {
		records := len(g.rec.match)
		g.get(imageurl.Prefix + "w=100" + source)
		if len(g.rec.match) != records+1 || g.rec.match[records].Kind != kind {
			t.Fatalf("a resize of %s: records %+v, want one %s", source, g.rec.match[records:], kind)
		}
	}
	// Another app's exceptions are its own.
	g.e.SetProtectionSwitches(map[string]ProtectionSwitches{
		"bab/shop": {BlockProbes: true}, "bab/other": {BlockProbes: true, ProbesExcept: "/wordpress"},
	})
	if w := g.get("/wordpress"); w.Code != 404 {
		t.Fatalf("another app's exception let a probe through: %d", w.Code)
	}
}

// An exception only takes back what block probes added. A box set to block
// refuses probes by its own mode, whatever an app's owner excepts.
func TestBlockProbesExceptionsYieldToTheBox(t *testing.T) {
	g := guardEdge(t, false, false, http.StatusOK, "app")
	g.e.guard = guardBlock
	g.e.SetProtectionSwitches(exceptFor("/wordpress", "bab/shop"))
	if w := g.get("/wordpress"); w.Code != 404 {
		t.Fatalf("a box set to block let it through: %d", w.Code)
	}
}
