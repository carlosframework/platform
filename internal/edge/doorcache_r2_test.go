package edge

// One-platform P15 R2 (Paul 2026-12-17, every cache, one rule): door
// traffic never reads or populates ANY shared edge cache. The asset catch,
// local and far, and the image variants (P1); a backhaul through a real
// sending edge, warm, cold and with failed hop auth (P3).

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/carlosframework/platform/internal/doorkey"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// assetCounter answers a cacheable script whose body counts the requests
// the app has seen: "n=<count>".
func assetCounter(n *atomic.Int64) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body := fmt.Sprintf("n=%d", n.Add(1))
		w.Header().Set("Content-Type", "application/javascript")
		w.Header().Set("Cache-Control", "public, max-age=3600")
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		io.WriteString(w, body)
	}
}

// doorMarks are the two ways a request is door traffic on arrival here:
// this box's door mark (for the scenes' abc/shop), and the bypass mark
// another edge set.
var doorMarks = map[string]func(*http.Request) *http.Request{
	"door caller": func(r *http.Request) *http.Request {
		return r.WithContext(context.WithValue(r.Context(), doorCallerKey{}, doorCaller{Account: "abc", App: "shop"}))
	},
	"bypass mark": func(r *http.Request) *http.Request { r.Header.Set(cacheBypassHeader, "1"); return r },
}

// P1: the local asset catch neither answers door traffic from its store nor
// fills its store from a door call's answer. The request is still served,
// by the app.
func TestDoorTrafficNeverUsesTheLocalAssetCatch(t *testing.T) {
	for what, mark := range doorMarks {
		t.Run(what, func(t *testing.T) {
			var n atomic.Int64
			s := newLAScene(t, assetCounter(&n))
			at := func(path string, door bool) string {
				req := httptest.NewRequest(http.MethodGet, "http://"+laHost+"/assets"+path+".js", nil)
				if door {
					req = mark(req)
				}
				rec := httptest.NewRecorder()
				s.e.ServeHTTP(rec, req)
				if rec.Code != http.StatusOK {
					t.Fatalf("GET %s (door %v) = %d %q", path, door, rec.Code, rec.Body.String())
				}
				if door && rec.Header().Get("Carlos-Cache") != "" {
					t.Fatalf("door GET %s answered Carlos-Cache %q", path, rec.Header().Get("Carlos-Cache"))
				}
				return rec.Body.String()
			}
			wantCacheIsolated(t, &n, func() string { return at("/p", false) },
				func(p string) string { return at(p, true) }, func(p string) string { return at(p, false) }, what)
		})
	}
}

// P1: the far catch backhauls door traffic plainly, the arriving bypass mark
// included: no hit from the far store, no fill asked of the home, nothing
// stored.
func TestDoorTrafficIsNeverFarCaught(t *testing.T) {
	for what, mark := range doorMarks {
		t.Run(what, func(t *testing.T) {
			s := newFarScene(t, assetOK(laBody))
			wantCache(t, s.get(t, "/assets/app.js"), "miss")
			wantCache(t, s.get(t, "/assets/app.js"), "hit")
			if seen := s.rec.get(); seen.n != 1 {
				t.Fatalf("precondition: the home saw %d requests, want 1", seen.n)
			}
			door := s.serve(mark(s.req(http.MethodGet, "/assets/app.js")))
			if door.Header().Get("Carlos-Cache") != "" || door.Body.String() != laBody {
				t.Fatalf("warm door call = %d Carlos-Cache %q %q, want the home's plain answer", door.Code, door.Header().Get("Carlos-Cache"), door.Body.String())
			}
			if seen := s.rec.get(); seen.n != 2 || seen.fill != "" {
				t.Fatalf("warm door call: the home saw %d requests (fill %q), want a plain backhaul", seen.n, seen.fill)
			}
			cold := s.serve(mark(s.req(http.MethodGet, "/assets/cold.js")))
			if cold.Header().Get("Carlos-Cache") != "" || cold.Body.String() != laBody {
				t.Fatalf("cold door call = %d Carlos-Cache %q", cold.Code, cold.Header().Get("Carlos-Cache"))
			}
			if seen := s.rec.get(); seen.n != 3 || seen.fill != "" {
				t.Fatalf("cold door call: the home saw %d requests (fill %q), want a plain backhaul", seen.n, seen.fill)
			}
			if _, ok := s.store.Get(s.key("/assets/cold.js")); ok {
				t.Fatal("the far store holds what a door call fetched")
			}
		})
	}
}

// P1: the image handler answers door traffic as it answers a marked
// request, never from the variant store and never filling it, and never
// passes the prefix to the app.
func TestDoorTrafficNeverUsesTheImageStore(t *testing.T) {
	for what, mark := range doorMarks {
		t.Run(what, func(t *testing.T) {
			s := newImgScene(t, imgAnswer(imgJPEG, "image/jpeg"))
			door := func() {
				t.Helper()
				req := mark(httptest.NewRequest(http.MethodGet, "http://"+laHost+imgURL, nil))
				req.Header.Set("Accept", imgChrome)
				rec := httptest.NewRecorder()
				s.e.ServeHTTP(rec, req)
				if rec.Code != http.StatusNotFound || rec.Header().Get("Cache-Control") != "no-store" || rec.Header().Get("Carlos-Cache") != "" {
					t.Fatalf("door image = %d Cache-Control %q Carlos-Cache %q, want a no-store 404", rec.Code, rec.Header().Get("Cache-Control"), rec.Header().Get("Carlos-Cache"))
				}
			}
			door() // cold: nothing made, nothing asked of the app
			s.wantWork(t, 0, 0)
			wantImage(t, s.get(t, imgURL, "Accept", imgChrome), 200, "resized", "miss")
			door() // warm: the stored variant is not served
			s.wantWork(t, 1, 1)
			wantImage(t, s.get(t, imgURL, "Accept", imgChrome), 200, "resized", "hit")
			s.wantIdle(t)
		})
	}
}

// P3: a door call on betty for an app homed on annie goes over a real
// backhaul, and annie's LRU, warm or cold, neither answers it nor stores
// its answer, with the hop verified and with annie's mesh key out of step
// with betty's (the hop and its door mark fail, and the request goes on as
// an ordinary one).
func TestBackhauledDoorCallNeverUsesTheHomeCache(t *testing.T) {
	for _, failedAuth := range []bool{false, true} {
		t.Run(fmt.Sprintf("failed hop auth %v", failedAuth), func(t *testing.T) {
			e2eQuietLogs(t)
			bucket := t.TempDir()
			seed := release.NewDirStore(bucket)
			ca := newE2ECA(t)
			if err := MintMeshKey(context.Background(), seed); err != nil {
				t.Fatal(err)
			}
			ca.publish(t, seed, e2eHomedHost)
			app, n := cacheableCounter(t)
			a := newBackhaulEdge(t, bucket, "annie", ca, nil, nil)
			if err := a.edge.reg.Upsert(registry.Route{Host: e2eHomedHost, Kind: "service", Status: "ready",
				Addr: app.Listener.Addr().String(), Account: "acme", App: "shop"}); err != nil {
				t.Fatal(err)
			}
			if err := a.edge.Reload(); err != nil {
				t.Fatal(err)
			}
			a.edge.EnableCache(NewCache(DefaultCacheMaxEntries, DefaultCacheMaxBodyBytes))
			b := newBackhaulEdge(t, bucket, "betty", ca, nil, nil)

			aEIP, port, err := net.SplitHostPort(a.tlsAddr)
			if err != nil {
				t.Fatal(err)
			}
			oldPort, oldCAs := backhaulPort, backhaulRootCAs
			backhaulPort, backhaulRootCAs = port, ca.pool
			t.Cleanup(func() { backhaulPort, backhaulRootCAs = oldPort, oldCAs })
			putJSON(t, seed, "control/edges/annie.json", fmt.Sprintf(
				`{"v":1,"box":"annie","eip":%q,"hosts":{%q:{"role":"home","account":"acme","app":"shop"}}}`, aEIP, e2eHomedHost))
			for _, be := range []*backhaulEdge{a, b} {
				if err := be.mirror.Refresh(context.Background()); err != nil {
					t.Fatal(err)
				}
				refreshHomeMap(t, be.homes)
			}
			if failedAuth {
				// Mesh-key disagreement: annie holds a key betty never had.
				a.homes.keyMu.Lock()
				a.homes.keyCurrent, a.homes.keyNext = bytes.Repeat([]byte{9}, 32), nil
				a.homes.keyMu.Unlock()
			}

			fx := newDoorKeyFixture(t)
			raw, entry := fx.mint(t, "acme", "shop")
			putJSON(t, seed, doorkey.RecordKey("acme", "shop"), string(fx.record(t, "acme", "shop", 1, entry)))
			b.edge.doorKeys = fx.mirror(b.store)
			refreshDoorKeys(t, b.edge.doorKeys)
			b.edge.doorAddr = doorTestAddr

			// Ordinary traffic straight to annie: the home's own cache.
			ordinary := func(path string) string {
				t.Helper()
				req, err := http.NewRequest(http.MethodGet, "https://"+e2eHomedHost+path, nil)
				if err != nil {
					t.Fatal(err)
				}
				resp, err := a.client.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				defer resp.Body.Close()
				body, _ := io.ReadAll(resp.Body)
				if resp.StatusCode != http.StatusOK {
					t.Fatalf("ordinary GET %s = %d %q", path, resp.StatusCode, body)
				}
				return string(body)
			}
			door := func(path string) string {
				t.Helper()
				req := httptest.NewRequest(http.MethodGet, "http://"+e2eHomedHost+path, nil)
				req.Host = e2eHomedHost
				req.RemoteAddr = "@"
				req.Header.Set(doorkey.Header, raw)
				rec := httptest.NewRecorder()
				b.edge.serveDoor(rec, req)
				if rec.Code != http.StatusOK {
					t.Fatalf("door GET %s over the backhaul = %d %q", path, rec.Code, rec.Body.String())
				}
				return rec.Body.String()
			}
			wantCacheIsolated(t, n, func() string { return ordinary("/p") }, door, ordinary, "backhauled door")
		})
	}
}
