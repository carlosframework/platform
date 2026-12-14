package edge

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/assetcache"
	"github.com/carlosframework/platform/internal/imagewire"
	"github.com/carlosframework/platform/internal/imagewire/imagewiretest"
	"github.com/carlosframework/platform/internal/registry"
)

// Image requests through an edge that does not hold the route (edge image
// resize plan 1, Task 11), and whose Carlos-Image a visitor sees. Two real
// edges over one store, with the stub helper on each one's socket.

const (
	imgE2ESource = "/assets/a.jpg"
	imgE2EURL    = "/.carlos/img/w=80" + imgE2ESource
)

type imageE2E struct {
	*assetE2E
	jobs, farJobs *atomic.Int64
}

// newImageE2E is newAssetE2E with the home armed to resize, and the far edge
// as well or, with farArmed false, with neither images nor an asset cache.
// The app calls every response resized, in a header and a trailer.
func newImageE2E(t *testing.T, farArmed bool) *imageE2E {
	t.Helper()
	x := &imageE2E{assetE2E: newAssetE2E(t, assetE2EOpts{handler: func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Trailer", imageHeader)
		h.Set(imageHeader, "resized")
		h.Set("Cache-Control", "public, max-age=3600")
		h.Set("Content-Type", "image/jpeg")
		body := imgJPEG
		switch r.URL.Path {
		case "/assets/private.jpg":
			h.Set("Cache-Control", "private")
		case "/assets/down.jpg":
			w.WriteHeader(http.StatusServiceUnavailable)
		case "/assets/logo.svg":
			h.Set("Content-Type", "image/svg+xml")
			body = imgSVG
		case "/page":
			h.Set("Content-Type", "text/plain")
		}
		io.WriteString(w, body)
		h.Set(imageHeader, "resized")
	}})}
	x.policy.sizes = []int{80}
	x.policy.pass(x.policy.snap.Load().hosts[laHost].At)
	x.jobs, x.farJobs = imgE2EArm(t, x.a.edge), new(atomic.Int64)
	if farArmed {
		x.farJobs = imgE2EArm(t, x.b.edge)
	} else {
		x.b.edge.stopAssetSweep() // its cleanup finds it through assets
		x.b.edge.assets.Store(nil)
	}
	return x
}

func imgE2EArm(t *testing.T, e *Edge) (jobs *atomic.Int64) {
	t.Helper()
	return imgE2EArmWith(t, e, always(imagewiretest.Resize))
}

func imgE2EArmWith(t *testing.T, e *Edge, behave func(imagewire.Request, []byte) imagewiretest.Behaviour) (jobs *atomic.Int64) {
	t.Helper()
	sock, jobs := imagewiretest.Serve(t, genSockDir(t), behave)
	e.EnableImageResize(ImageResizeConfig{Helper: sock, Slots: 2, Open: (&imgOpener{}).open, Units: (&imgUnits{}).count,
		Engine: imagewire.Reply{Status: imagewire.StatusInfo, Engine: "stub-1", AVIF: true, Inputs: []string{"jpeg", "png", "webp"}}})
	waitUntil(t, "the starting drain to end", func() bool { return !e.images.Load().admit.isDraining() })
	return jobs
}

func TestImageThroughAnArmedFarEdge(t *testing.T)   { testImageThroughAFarEdge(t, true) }
func TestImageThroughAnUnarmedFarEdge(t *testing.T) { testImageThroughAFarEdge(t, false) }

// testImageThroughAFarEdge: the home answers, whatever it answers, and the
// visitor learns why. The far edge keeps nothing, makes nothing and bills
// nothing.
func testImageThroughAFarEdge(t *testing.T, armed bool) {
	x := newImageE2E(t, armed)
	want, _ := imagewiretest.Output(imagewire.Request{Options: "w=80", Class: "avif"}, nil)
	for _, c := range []struct {
		path   string
		status int
		image  string
	}{
		{imgE2EURL, 200, "resized"},
		{imgE2EURL, 200, "resized"},
		{"/.carlos/img/w=80/assets/logo.svg", 200, "passthrough"},
		{"/.carlos/img/w=81" + imgE2ESource, 403, ""},
		{"/.carlos/img/w=80/assets/private.jpg", 422, "source-not-cacheable"},
		{"/.carlos/img/w=80/assets/down.jpg", 503, "busy"},
	} {
		resp, body := x.fetch(t, x.b, c.path)
		if got := strings.Join(resp.Header.Values(imageHeader), "|"); resp.StatusCode != c.status || got != c.image {
			t.Fatalf("%s = %d with Carlos-Image %q, want %d with %q", c.path, resp.StatusCode, got, c.status, c.image)
		}
		if c.image == "resized" && (body != want || resp.Header.Get("Content-Type") != "image/avif") {
			t.Fatalf("%s answered %q as %s, want the home's resized copy", c.path, body, resp.Header.Get("Content-Type"))
		}
		// One delivery, billed at the home as a hop.
		home, far := x.wantMeteredOnce(t, "home")
		if home.hopRequests != 1 || home.hopBytes != int64(len(body)) || far.bytes != 0 {
			t.Fatalf("%s: metered home %+v far %+v, want one hop of %d bytes at the home", c.path, home, far, len(body))
		}
	}
	if x.jobs.Load() != 1 || x.farJobs.Load() != 0 {
		t.Fatalf("%d jobs at the home and %d at the far edge, want 1 and none", x.jobs.Load(), x.farJobs.Load())
	}
	if s := x.bStore.Stats(); s.Entries != 0 || s.Reserved != 0 {
		t.Fatalf("the far edge stored %+v", s)
	}
}

// TestHomeProtectionBlocksAnImagePath: the home runs its own guard on a hop,
// whatever the far edge's lets through.
func TestHomeProtectionBlocksAnImagePath(t *testing.T) {
	for _, armed := range []bool{true, false} {
		x := newImageE2E(t, armed)
		x.a.edge.guard, x.b.edge.guard = guardBlock, guardWatch
		const path = "/.carlos/img/w=80/assets/.env"
		direct, _ := x.fetch(t, x.a, "/assets/.env")
		for name, be := range map[string]*backhaulEdge{"home": x.a, "far": x.b} {
			resp, body := x.fetch(t, be, path)
			if resp.StatusCode != direct.StatusCode || resp.Header.Get("X-Carlos-Ref") == "" || strings.Contains(body, "jpeg") {
				t.Errorf("far armed %v, at the %s: %d %.60q, want the home's block page (%d)", armed, name, resp.StatusCode, body, direct.StatusCode)
			}
		}
		if x.app.n.Load() != 0 || x.jobs.Load() != 0 || x.farJobs.Load() != 0 {
			t.Errorf("far armed %v: %d app requests, %d and %d jobs, want none", armed, x.app.n.Load(), x.jobs.Load(), x.farJobs.Load())
		}
	}
}

// TestAppCarlosImageNeverReachesAVisitor: only an edge says Carlos-Image.
func TestAppCarlosImageNeverReachesAVisitor(t *testing.T) {
	for _, armed := range []bool{true, false} {
		x := newImageE2E(t, armed)
		for name, be := range map[string]*backhaulEdge{"home": x.a, "far": x.b} {
			for path, want := range map[string]string{
				"/page":                             "",
				imgE2ESource:                        "", // a fill, then a stored copy
				"/.carlos/img/w=80/assets/logo.svg": "passthrough",
			} {
				for range 2 {
					resp, _ := x.fetch(t, be, path)
					if got := strings.Join(resp.Header.Values(imageHeader), "|"); resp.StatusCode != 200 || got != want {
						t.Errorf("far armed %v, %s at the %s: %d with Carlos-Image %q, want %q", armed, path, name, resp.StatusCode, got, want)
					}
					if v, ok := resp.Trailer[imageHeader]; ok {
						t.Errorf("far armed %v, %s at the %s: a Carlos-Image trailer %q", armed, path, name, v)
					}
				}
			}
		}
	}
}

// TestAppCarlosImageIsNotOnACachedPage.
func TestAppCarlosImageIsNotOnACachedPage(t *testing.T) {
	t.Parallel()
	s := newPCScene(t, pageOK(pcBody, imageHeader, "resized"))
	for _, cache := range []string{"miss", "hit"} {
		rec := s.get("/p")
		wantCache(t, rec, cache)
		if v := rec.Header().Values(imageHeader); len(v) > 0 {
			t.Errorf("a page %s carries the app's Carlos-Image %q", cache, v)
		}
	}
}

// TestStoredAppCarlosImageIsNotReplayed: an entry a release from before the
// header stored still has the app's, in the store of either edge and after
// the store is reopened.
func TestStoredAppCarlosImageIsNotReplayed(t *testing.T) {
	x := newImageE2E(t, true)
	const path = "/assets/old.jpg"
	for _, box := range []struct {
		name  string
		be    *backhaulEdge
		store *assetcache.Store
		dir   string
		local LocalAssets
	}{
		{"home", x.a, x.aStore, x.aDir, x.policy},
		{"far", x.b, x.bStore, x.bDir, x.farPolicy},
	} {
		f, err := box.store.Reserve(x.entryKey(path), int64(len(imgSVG)))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(f, imgSVG); err != nil {
			t.Fatal(err)
		}
		if err := f.Commit(assetcache.Meta{Header: http.Header{"Content-Type": {"image/svg+xml"}, "Cache-Control": {"public, max-age=3600"}, imageHeader: {"resized"}},
			Lifetime: time.Hour, Expires: time.Now().Add(time.Hour)}, false); err != nil {
			t.Fatal(err)
		}
		box.be.edge.stopAssetSweep()
		armForTest(t, box.be.edge, openStoreAt(t, box.dir), box.local)
		resp, _ := x.fetch(t, box.be, path)
		wantE2ECache(t, resp, "hit")
		if v := resp.Header.Values(imageHeader); len(v) > 0 {
			t.Errorf("a hit at the %s edge carries the app's Carlos-Image %q", box.name, v)
		}
	}
	// The image handler's own word stands over the same entry.
	resp, _ := x.fetch(t, x.a, "/.carlos/img/w=80"+path)
	if got := strings.Join(resp.Header.Values(imageHeader), "|"); got != "passthrough" {
		t.Errorf("a resize of it says %q, want passthrough", got)
	}
	if x.app.n.Load() != 0 {
		t.Errorf("the app saw %d requests, want none", x.app.n.Load())
	}
}

// TestImageThroughAFleetTunnel: a fleet's box resizes its app's images, and
// the visitor learns how from the hub in front of it. The app's own
// Carlos-Image is still nobody's to see.
func TestImageThroughAFleetTunnel(t *testing.T) {
	x := newImageE2E(t, false)
	hubURL, _, _ := forwardHubAndBox(t, []registry.Route{forwardRow(laHost, "home", fwdOwner)}, nil, x.a.edge)
	want, _ := imagewiretest.Output(imagewire.Request{Options: "w=80", Class: "avif"}, nil)
	for _, c := range []struct {
		path   string
		status int
		image  string
	}{
		{imgE2EURL, 200, "resized"},
		{"/.carlos/img/w=80/assets/logo.svg", 200, "passthrough"},
		{"/.carlos/img/w=81" + imgE2ESource, 403, ""},
		{"/.carlos/img/w=80/assets/private.jpg", 422, "source-not-cacheable"},
		{imgE2ESource, 200, ""},
		{"/page", 200, ""},
	} {
		resp, body := fwdDo(t, hubURL, http.MethodGet, laHost, c.path, "", nil)
		if got := strings.Join(resp.Header.Values(imageHeader), "|"); resp.StatusCode != c.status || got != c.image {
			t.Errorf("%s = %d with Carlos-Image %q, want %d with %q", c.path, resp.StatusCode, got, c.status, c.image)
		}
		if c.image == "resized" && string(body) != want {
			t.Errorf("%s answered %q, want the box's resized copy", c.path, body)
		}
		if v, ok := resp.Trailer[imageHeader]; ok {
			t.Errorf("%s: a Carlos-Image trailer %q", c.path, v)
		}
	}
}

// TestCarlosImageByTunnelArm: the hub passes on a fleet's or a link's box's
// Carlos-Image for an image request, and nothing a `-tunnel` client says.
func TestCarlosImageByTunnelArm(t *testing.T) {
	const tunnelled, placed, set = "tunnelled.example.com", "placed.example.com", "set.example.com"
	s := newLinkScene(t, nil,
		linkForwardRow(linkTestHost, linkTestID, fwdOwner),
		forwardRow(linkFleetHost, "home", fwdOwner),
		registry.Route{Host: placed, Kind: "instance", Status: "ready", Region: registry.PlacementTarget("home"), Account: fwdOwner, App: "shop"},
		registry.Route{Host: tunnelled, Kind: "instance", Status: "ready", Tunnel: "t1", Account: fwdOwner, App: "shop"},
		registry.Route{Host: set, Kind: registry.KindForward, Region: registry.PlacementTarget("home"), Account: fwdOwner, App: "shop",
			Stateless: true, FleetBoxes: `["box-1"]`, Copies: 1, ReplicaRevision: 1, ReplicaIncarnation: "life"},
	)
	for host, want := range map[string]struct {
		arm   Arm
		image string
	}{
		linkTestHost:  {ArmLink, "resized"},
		linkFleetHost: {ArmForward, "resized"},
		placed:        {ArmFleet, "resized"},
		set:           {ArmReplica, "resized"},
		tunnelled:     {ArmTunnel, ""},
	} {
		up, ok := s.hub.current()[host]
		if !ok || up.tenancy.Arm != want.arm {
			t.Fatalf("%s: entry %v on arm %v, want %v", host, ok, up.tenancy.Arm, want.arm)
		}
		proxy := up.proxy
		if b, ok := proxy.(replicaBodyProxy); ok {
			proxy = b.next
		}
		for path, image := range map[string]string{imgE2EURL: want.image, imgE2ESource: "", "/": ""} {
			resp := &http.Response{StatusCode: 200, Header: http.Header{imageHeader: {"resized"}}, Trailer: http.Header{imageHeader: nil},
				Body: http.NoBody, Request: withPageMarkHolder(httptest.NewRequest(http.MethodGet, "http://"+host+path, nil))}
			if err := proxy.(assetScrubbedProxy).proxy.ModifyResponse(resp); err != nil {
				t.Fatal(err)
			}
			if got := strings.Join(resp.Header.Values(imageHeader), "|"); got != image {
				t.Errorf("%s (arm %v) %s passes on Carlos-Image %q, want %q", host, want.arm, path, got, image)
			}
			if _, ok := resp.Trailer[imageHeader]; ok {
				t.Errorf("%s (arm %v) %s passes on a Carlos-Image trailer", host, want.arm, path)
			}
		}
	}
}
