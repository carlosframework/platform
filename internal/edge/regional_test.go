package edge

import (
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// rgGet asks srv for host's root and returns the status and body.
func rgGet(t *testing.T, srv *httptest.Server, host string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, srv.URL+"/", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = host
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", host, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// TestRegionalEntryRechecksItsTarget is W10 (#447 spec §7.3, §13): A serves
// shop.example.com from Tie; the claim's GET then fails, so the pass keeps
// the row as it was. Each leg rewrites Tie's route row so that it no longer
// satisfies release.RegionalTarget and reloads: Reload's own recheck turns
// the kept row into a deny entry, so the name answers 503 and Tie is never
// reached. Restoring the row serves again.
func TestRegionalEntryRechecksItsTarget(t *testing.T) {
	tie := rgSocketBackend(t, shortSockDir(t), "tie")
	tcpAddr, tcpAccepts := rgTCPCounter(t)
	reg := openReg(t)
	put := func(t *testing.T, mutate func(*registry.Route), replica bool) {
		t.Helper()
		// Delete then insert: Upsert keeps a stored tunnel when the new
		// row names none, and the legs must each start from a clean row.
		if err := reg.Delete(rgTie); err != nil {
			t.Fatal(err)
		}
		rt := rgInstance(rgTie, tie.sock, rgApp, "")
		if mutate != nil {
			mutate(&rt)
		}
		if err := reg.Upsert(rt); err != nil {
			t.Fatal(err)
		}
		if replica {
			if err := reg.SetReplica(rgTie, true); err != nil {
				t.Fatal(err)
			}
		}
	}
	put(t, nil, false)
	store := release.NewDirStore(t.TempDir())
	rgWriteClaim(t, store, rgClaim())
	rgPass(t, store, reg, "")
	e, err := New(reg, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.probers.Stop)
	srv := httptest.NewServer(e)
	t.Cleanup(srv.Close)
	if code, body := rgGet(t, srv, rgApex); code != http.StatusOK || body != "tie" {
		t.Fatalf("bound: %d %q, want 200 tie", code, body)
	}

	unreadable := rgUnreadableStore{store, domains.ClaimKey(rgApex)}
	keptPassAndReload := func(t *testing.T) {
		t.Helper()
		if rep := rgPass(t, unreadable, reg, ""); rep.Complete {
			t.Error("a pass that could not read the claim reported complete")
		}
		if rows := rgRows(t, reg); rows[rgApex].Target != rgTie {
			t.Fatalf("rows = %+v, want the row kept, bound to %s", rows, rgTie)
		}
		if err := e.Reload(); err != nil {
			t.Fatal(err)
		}
	}
	for _, leg := range []struct {
		name    string
		mutate  func(*registry.Route)
		replica bool
	}{
		{"a another account", func(rt *registry.Route) { rt.Account = "xyz" }, false},
		{"b tunnel", func(rt *registry.Route) { rt.Tunnel = "chan" }, false},
		{"c fleet placement", func(rt *registry.Route) { rt.Region = "fleet/edge" }, false},
		{"d another region", func(rt *registry.Route) { rt.Region = "uk" }, false},
		{"e replica", nil, true},
		{"f socket empty with an addr", func(rt *registry.Route) { rt.Socket, rt.Addr = "", tcpAddr }, false},
	} {
		t.Run(leg.name, func(t *testing.T) {
			put(t, leg.mutate, leg.replica)
			keptPassAndReload(t)
			before := tie.n.Load()
			if code, _ := rgGet(t, srv, rgApex); code != http.StatusServiceUnavailable {
				t.Errorf("%s: %d, want 503", rgApex, code)
			}
			if code, _ := rgGet(t, srv, rgUnder); code != http.StatusServiceUnavailable {
				t.Errorf("%s: %d, want 503", rgUnder, code)
			}
			if tie.n.Load() != before || tcpAccepts.Load() != 0 {
				t.Errorf("a refused name reached a backend: tie %d -> %d, tcp accepts %d", before, tie.n.Load(), tcpAccepts.Load())
			}
			put(t, nil, false)
			keptPassAndReload(t)
			if code, body := rgGet(t, srv, rgApex); code != http.StatusOK || body != "tie" {
				t.Errorf("restored: %d %q, want 200 tie", code, body)
			}
		})
	}
}

// TestRegionalApexIsAllowedForCertificates is W9 (#447 spec §9): a box with
// only deny entries (no bound target in its region) still admits the
// regional apex for certificates, and the housekeeper's warm set carries it;
// the star key and a name under it are not admitted (the star is the
// wildcard manager's).
func TestRegionalApexIsAllowedForCertificates(t *testing.T) {
	store := release.NewDirStore(t.TempDir())
	rgWriteClaim(t, store, rgClaim())
	reg := openReg(t)
	rgPass(t, store, reg, "de")
	e, err := New(reg, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.probers.Stop)
	m := e.current()
	if len(m) != 2 || m[rgApex].regional != regionalDeny || m[rgStar].regional != regionalDeny {
		t.Fatalf("map = %+v, want deny entries for %s and %s only", m, rgApex, rgStar)
	}
	if !e.Allowed(rgApex) {
		t.Errorf("Allowed(%s) = false, want true", rgApex)
	}
	for _, h := range []string{rgStar, rgUnder} {
		if e.Allowed(h) {
			t.Errorf("Allowed(%s) = true, want false", h)
		}
	}
	warm := e.warmSet("apps.example.net", nil)
	if !slices.Contains(warm, rgApex) {
		t.Errorf("warmSet = %v, want %s", warm, rgApex)
	}
}

// A deny star whose name another box serves exactly, on a box that cannot
// dial it (no mesh key mirrored): the gate lets the star match through to
// the exact-home arm, the arm cannot answer, and the deny entry, which has no
// proxy, is refused there rather than served.
func TestRegionalDenyStarRefusedWhenTheExactHomeCannotBeDialled(t *testing.T) {
	store := release.NewDirStore(t.TempDir())
	rgWriteClaim(t, store, rgClaim())
	reg := openReg(t)
	rgPass(t, store, reg, "de")
	e, err := New(reg, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.probers.Stop)
	e.staticStore = store
	WithBoxLabel("carol")(e)
	putJSON(t, store, "control/edges/annie.json",
		`{"v":1,"box":"annie","eip":"127.0.0.1","hosts":{"bob.shop.example.com":{"role":"home"}}}`)
	homes := e.newHomeMap()
	refreshHomeMap(t, homes)
	e.homes.Store(homes)
	if key, next := homes.meshKeys(); len(key) != 0 || len(next) != 0 {
		t.Fatal("precondition: no mesh key is mirrored")
	}
	ev := armRegionalObserve(t)
	srv := httptest.NewServer(e)
	t.Cleanup(srv.Close)
	if code, _ := rgGet(t, srv, "bob.shop.example.com"); code != http.StatusServiceUnavailable {
		t.Errorf("bob.shop.example.com: %d, want 503", code)
	}
	if got := ev.snapshot(); got["exact-home"] < 1 || got["backhaul"] != 0 {
		t.Errorf("events %v, want the exact-home arm reached and no dial", got)
	}
}
