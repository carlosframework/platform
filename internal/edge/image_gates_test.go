package edge

import (
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/edgeguard"
	"github.com/carlosframework/platform/internal/imagewire"
	"github.com/carlosframework/platform/internal/imagewire/imagewiretest"
	"github.com/carlosframework/platform/internal/ratelimit"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/reqrec"
)

// The gates that judge a request by its path judge a resize by its source's
// path too, on every box the request passes (edge image resize plan 1, Task
// 10): a resize URL must not be a way round any of them. image_local_test.go
// has the private paths and the guard's block mode on a box that resizes.

func TestImageSourcePath(t *testing.T) {
	t.Parallel()
	for p, want := range map[string]string{
		imgURL:                            imgPath,
		"/.carlos/img/w=80/media/../x":    "/media/../x", // the handler refuses it; a gate must still see it
		"/.carlos/img//wp-admin/":         "/wp-admin/",
		"/.carlos/img/anything/wp-admin/": "/wp-admin/",
		"/.carlos/img/w=80":               "",
		"/.carlos/img/":                   "",
		"/.carlos/geo/wp-admin":           "",
		imgPath:                           "",
	} {
		if got, ok := imageSourcePath(p); got != want || ok != (want != "") {
			t.Errorf("imageSourcePath(%q) = %q, %v, want %q", p, got, ok, want)
		}
	}
}

// TestCoolDownRefusesAResizeOfAProbePath: in the default mode a cooling
// client's catalogue requests are refused, so its resizes of one are,
// whether or not the image is already stored here.
func TestCoolDownRefusesAResizeOfAProbePath(t *testing.T) {
	t.Parallel()
	s := newImgScene(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".php") {
			http.NotFound(w, r)
			return
		}
		imgAnswer(imgJPEG, "image/jpeg")(w, r)
	})
	a := imgAssets()
	a.Paths = []string{"/media/", "/wp-admin/"}
	s.local.set(laHost, a)
	s.e.guard = guardCatalogue
	g := burstArm(t, s.e)
	const cold, warm = "/.carlos/img/w=80/wp-admin/cold.jpg", "/.carlos/img/w=80/wp-admin/warm.jpg"
	wantImage(t, s.get(t, warm), 200, "resized", "miss") // not cooling: a probe path only watches
	g.clock.advance(time.Hour)                           // and that one match is forgotten
	until := g.trip(t, laHost)
	jobs, requests := s.jobs.Load(), s.b.n.Load()
	for _, target := range []string{cold, warm, "/wp-admin/warm.jpg"} {
		g.wantRefused(t, s.get(t, target), until)
		if m := g.lastMatch(t, target); m.Kind != reqrec.KindBlock || m.RuleID != edgeguard.BurstRule.ID {
			t.Errorf("%s was recorded as %+v, want the cool-down's refusal", target, m)
		}
	}
	s.wantWork(t, jobs, requests)
	wantImage(t, s.get(t, imgURL), 200, "resized", "miss") // an ordinary image is served to it
}

// TestTunnelledResizeMeetsTheHubsPathGates: the box behind a tunnel judges
// neither the guard nor the rate limit for what came through it, so the hub
// judges the source's path.
func TestTunnelledResizeMeetsTheHubsPathGates(t *testing.T) {
	t.Setenv("CARLOS_RATE_LIMIT", "enforce")
	app := newLABackend(t, imgAnswer(imgJPEG, "image/jpeg"))
	fwd := forwardRow(polHost, "home", fwdOwner)
	fwd.RateLimit = `{"paths":[{"prefix":"/media/","rate":1,"burst":1}]}`
	hubURL, hub, box := forwardHubAndBox(t, []registry.Route{fwd},
		[]registry.Route{{Host: polHost, Kind: "instance", Status: "ready", Addr: app.srv.Listener.Addr().String(),
			Account: fwdOwner, App: "shop", AssetGen: laGen, Version: laBuild}}, nil)
	frozen := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	hub.rateLimiter = ratelimit.NewLimiter(func() time.Time { return frozen }, 1000)
	hub.guard = guardBlock

	local := &fakeLocalAssets{hosts: map[string]HostAssets{}, builds: map[string]bool{}}
	a := imgAssets()
	a.Account, a.Paths = fwdOwner, []string{"/media/", "/pics/", "/wp-admin/"}
	local.set(polHost, a)
	local.declare(laBuild, true)
	box.assets.Store(&assetState{store: openLAStore(t), local: local, now: time.Now})
	sock, jobs := imagewiretest.Serve(t, genSockDir(t), always(imagewiretest.Resize))
	box.EnableImageResize(ImageResizeConfig{Helper: sock, Slots: 2, Open: (&imgOpener{}).open, Units: (&imgUnits{}).count,
		Engine: imagewire.Reply{Status: imagewire.StatusInfo, Engine: "stub-1", AVIF: true, Inputs: []string{"jpeg", "png", "webp"}}})
	waitUntil(t, "the starting drain to end", func() bool { return !box.images.Load().admit.isDraining() })

	ask := func(path string, want int) {
		t.Helper()
		if resp, body := fwdDo(t, hubURL, "GET", polHost, path, "", nil); resp.StatusCode != want {
			t.Fatalf("%s answered %d %.60q, want %d", path, resp.StatusCode, body, want)
		}
	}
	ask("/.carlos/img/w=80/pics/a.jpg", 200)
	ask("/.carlos/img/w=80/pics/a.jpg", 200) // not under the rule's path
	ask(imgURL, 200)                         // spends the one request /media/ allows
	ask(imgURL, 429)
	ask(imgPath, 429)
	if n := jobs.Load(); n != 2 {
		t.Fatalf("%d helper jobs, want one for each image", n)
	}
	before := app.n.Load()
	ask("/wp-admin/a.jpg", 404) // the block page; the app and the box would both serve it
	ask("/.carlos/img/w=80/wp-admin/a.jpg", 404)
	if app.n.Load() != before || jobs.Load() != 2 {
		t.Fatal("a request the guard refused was served")
	}
}

// TestImagePathsNeverReachTheAppWhenArmed: an upgrade and a held stream for
// an image URL are answered here like any other request for one, not passed
// on by the branches that serve those.
func TestImagePathsNeverReachTheAppWhenArmed(t *testing.T) {
	t.Parallel()
	s := newImgScene(t, imgAnswer(imgJPEG, "image/jpeg"))
	wantImage(t, s.get(t, imgURL, "Connection", "Upgrade", "Upgrade", "websocket"), 200, "resized", "miss")
	wantImage(t, s.get(t, "/.carlos/img/w=81/media/a.jpg", "Connection", "Upgrade", "Upgrade", "websocket"), 403, "", "")
	if got := s.b.lastReq(); got.URL.Path != imgPath || got.Header.Get("Upgrade") != "" {
		t.Fatalf("the app saw %s with %v, want the source alone", got.URL, got.Header)
	}
	s.wantWork(t, 1, 1)
}

func TestHeldImagePathsNeverReachTheAppWhenArmed(t *testing.T) {
	t.Parallel()
	up := newDispatchUpstream(t, okUpstream)
	act := &scriptActivator{}
	e, _, front := newDispatchEdge(t, act, heldTestConfig(), heldRoute(up.addr()))
	ask := func() int {
		return dispatchDo(t, front, http.MethodGet, heldTestHost, imgURL+"?carlos_hold=1", sseAccept, nil).StatusCode
	}
	if ask(); act.admits.Load() != 1 {
		t.Fatalf("unarmed, %d legs admitted; the test needs a request that is held", act.admits.Load())
	}
	e.images.Store(&imageState{})
	hits := up.hits.Load()
	if code := ask(); code != 404 {
		t.Fatalf("answered %d, want 404", code)
	}
	if act.admits.Load() != 1 || up.hits.Load() != hits {
		t.Fatal("a held stream for an image path reached the app")
	}
}

// TestDemoGuardSeesTheSourcePath: a demo's requests take their own way
// through the edge, with the same guard.
func TestDemoGuardSeesTheSourcePath(t *testing.T) {
	t.Parallel()
	var served []string
	e, rt, _ := demoTrafficFixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		served = append(served, r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, "{}")
	}))
	e.guard = guardBlock
	for _, path := range []string{"/wp-admin/a.jpg", "/.carlos/img/w=80/wp-admin/a.jpg", imgURL} {
		e.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "https://"+rt.Host+path, nil))
	}
	if !slices.Equal(served, []string{imgURL}) {
		t.Fatalf("the demo was asked for %q, want the one the guard has no rule for", served)
	}
}
