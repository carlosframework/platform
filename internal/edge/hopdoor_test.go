package edge

// The door mark across a hop (#358): a door request backhauled to the
// instance's home box arrives there as a hop from the sending box, and the
// rate limiter must still see a door caller.

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/doorkey"
	"github.com/carlosframework/platform/internal/ratelimit"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// The door MAC and the hop MAC are over different bytes under the same key,
// so neither value verifies as the other.
func TestHopDoorDomainSeparated(t *testing.T) {
	key := bytes.Repeat([]byte{1}, 32)
	next := bytes.Repeat([]byte{2}, 32)
	const host = "shop.example.com"
	now := time.Now()

	if !verifyHopDoorEitherKey(key, nil, host, signHopDoor(key, host, now), now) {
		t.Fatal("a door mark must verify under the key that signed it")
	}
	if !verifyHopDoorEitherKey(key, next, host, signHopDoor(next, host, now), now) {
		t.Fatal("a door mark signed under .next must verify while both keys are mirrored")
	}
	if !verifyHopDoorEitherKey(key, next, "SHOP.example.com.", signHopDoor(key, host, now), now) {
		t.Fatal("the door mark must canonicalize the host as the hop does")
	}
	if verifyHopDoorEitherKey(key, nil, "other.example.com", signHopDoor(key, host, now), now) {
		t.Fatal("a door mark minted for one host verified for another")
	}
	if verifyHopDoorEitherKey(key, nil, host, signHopDoor(key, host, now.Add(-2*hopSkew)), now) {
		t.Fatal("a door mark outside the skew window verified")
	}
	if verifyHopDoorEitherKey(key, nil, host, signHopDoor(bytes.Repeat([]byte{3}, 32), host, now), now) {
		t.Fatal("a door mark under an unmirrored key verified")
	}

	if verifyHopDoorEitherKey(key, next, host, signHop(key, host, now), now) {
		t.Fatal("a hop signature verified as a door mark")
	}
	if verifyHopEitherKey(key, next, host, signHopDoor(key, host, now), now) {
		t.Fatal("a door mark verified as a hop signature")
	}
}

// The door mark goes on the context only beside a verified hop, and the
// header is deleted from every request, whatever it carried: no value, an
// empty one, or several.
func TestAcceptHopSetsDoorMark(t *testing.T) {
	e2eQuietLogs(t)
	const host = "app.test"
	e, _, key := hopEdge(t, "annie", host)
	now := time.Now()
	door := signHopDoor(key, host, now)
	hop := map[string]string{hopHeader: "1", hopAuthHeader: signHop(key, host, now)}
	badHop := map[string]string{hopHeader: "1", hopAuthHeader: "0:deadbeef"}

	cases := []struct {
		name         string
		hdr          map[string]string
		door         []string // the door header's values; nil sends none
		wantVerified bool
		wantDoor     bool
	}{
		{"verified hop with a door mark", hop, []string{door}, true, true},
		{"verified hop without a door mark", hop, nil, true, false},
		{"verified hop with a door mark for another host", hop, []string{signHopDoor(key, "other.test", now)}, true, false},
		{"verified hop with the hop signature as its door mark", hop, []string{signHop(key, host, now)}, true, false},
		{"verified hop with a garbage door mark", hop, []string{"0:deadbeef"}, true, false},
		{"verified hop with an empty door mark", hop, []string{""}, true, false},
		{"verified hop with an empty door mark before a valid one", hop, []string{"", door}, true, false},
		{"verified hop with a valid door mark before a client's", hop, []string{door, "client-controlled"}, true, false},
		{"verified hop with the valid door mark twice", hop, []string{door, door}, true, false},
		{"unverified hop with a valid door mark", badHop, []string{door}, false, false},
		{"unverified hop with an empty door mark before a client's", badHop, []string{"", "client-controlled"}, false, false},
		{"hop marker without auth, with a valid door mark", map[string]string{hopHeader: "1"}, []string{door}, false, false},
		{"door mark as the hop auth", map[string]string{hopHeader: "1", hopAuthHeader: door}, []string{door}, false, false},
		{"no hop marker, valid door mark", nil, []string{door}, false, false},
		{"no hop marker, empty door mark", nil, []string{""}, false, false},
		{"no hop marker, empty door mark before a client's", nil, []string{"", "client-controlled"}, false, false},
		{"no hop marker, empty door mark before a valid one", nil, []string{"", door}, false, false},
		{"stray auth and door mark, no hop marker", map[string]string{hopAuthHeader: signHop(key, host, now)}, []string{door}, false, false},
	}
	for _, c := range cases {
		r := httptest.NewRequest(http.MethodGet, "http://"+host+"/", nil)
		for k, v := range c.hdr {
			r.Header.Set(k, v)
		}
		if c.door != nil {
			r.Header[hopDoorHeader] = append([]string(nil), c.door...)
		}
		r, verified := e.acceptHop(r, host)
		if verified != c.wantVerified {
			t.Errorf("%s: verified = %v, want %v", c.name, verified, c.wantVerified)
		}
		if got := hopDoorFrom(r.Context()); got != c.wantDoor {
			t.Errorf("%s: hopDoorFrom = %v, want %v", c.name, got, c.wantDoor)
		}
		for _, h := range []string{hopHeader, hopAuthHeader, hopDoorHeader} {
			if v, ok := r.Header[h]; ok {
				t.Errorf("%s: %s survived acceptHop as %q", c.name, h, v)
			}
		}
	}
	if hopDoorFrom(context.Background()) {
		t.Fatal("an unmarked context reads as a door hop")
	}
}

// End to end over two edges: a door caller on betty reaches an instance homed
// on annie whose bucket for betty's address is empty, and is served. A public
// client at that same address, over the same hop, is refused.
func TestBackhauledDoorCallExempt(t *testing.T) {
	e2eQuietLogs(t)
	t.Setenv("CARLOS_RATE_LIMIT", "enforce")
	bucket := t.TempDir()
	seed := release.NewDirStore(bucket)
	ca := newE2ECA(t)
	if err := MintMeshKey(context.Background(), seed); err != nil {
		t.Fatal(err)
	}
	for _, host := range []string{e2eHomedHost, e2eSenderHost} {
		ca.publish(t, seed, host)
	}
	appSrv, app := newDoorUpstream(t, e2eHomeMarker)
	senderSrv, _ := newDoorUpstream(t, e2eSenderMarker)
	a := newBackhaulEdge(t, bucket, "annie", ca, nil, nil)
	if err := a.edge.reg.Upsert(registry.Route{Host: e2eHomedHost, Kind: "instance", Addr: appSrv.Listener.Addr().String(),
		Status: "ready", Account: "acme", App: "shop", RateLimit: `{"rate":1,"burst":1}`}); err != nil {
		t.Fatal(err)
	}
	if err := a.edge.Reload(); err != nil {
		t.Fatal(err)
	}
	// Annie's limiter on a stopped clock, so the bucket never refills and
	// every refusal below holds however slowly the test runs. Swapped before
	// annie has served anything.
	frozen := time.Now()
	a.edge.rateLimiter = ratelimit.NewLimiter(func() time.Time { return frozen }, 100_000)
	b := newBackhaulEdge(t, bucket, "betty", ca, nil, map[string]string{e2eSenderHost: senderSrv.Listener.Addr().String()})

	aEIP, port, err := net.SplitHostPort(a.tlsAddr)
	if err != nil {
		t.Fatal(err)
	}
	bEIP, _, _ := net.SplitHostPort(b.tlsAddr)
	oldPort, oldCAs := backhaulPort, backhaulRootCAs
	backhaulPort, backhaulRootCAs = port, ca.pool
	t.Cleanup(func() { backhaulPort, backhaulRootCAs = oldPort, oldCAs })
	putJSON(t, seed, "control/edges/annie.json", fmt.Sprintf(
		`{"v":1,"box":"annie","eip":%q,"hosts":{%q:{"role":"home","account":"acme","app":"shop"}}}`, aEIP, e2eHomedHost))
	putJSON(t, seed, "control/edges/betty.json", fmt.Sprintf(
		`{"v":1,"box":"betty","eip":%q,"hosts":{%q:{"role":"home","account":"acme","app":"other"}}}`, bEIP, e2eSenderHost))
	for _, be := range []*backhaulEdge{a, b} {
		if err := be.mirror.Refresh(context.Background()); err != nil {
			t.Fatal(err)
		}
		refreshHomeMap(t, be.homes)
	}

	fx := newDoorKeyFixture(t)
	raw, entry := fx.mint(t, "acme", "shop")
	putJSON(t, seed, doorkey.RecordKey("acme", "shop"), string(fx.record(t, "acme", "shop", 1, entry)))
	b.edge.doorKeys = fx.mirror(b.store)
	refreshDoorKeys(t, b.edge.doorKeys)
	b.edge.doorAddr = doorTestAddr
	// A public client at betty's own address, which is what the door
	// presents: both reach annie as the same client.
	b.peerAs.Store(doorTestAddr)

	public := func() *http.Response {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, "https://"+e2eHomedHost+"/", nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := b.client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp
	}
	if resp := public(); resp.StatusCode != http.StatusOK {
		t.Fatalf("first public request = %d, want 200", resp.StatusCode)
	}
	if resp := public(); resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("second public request = %d, want 429 (the bucket is empty)", resp.StatusCode)
	}

	for i := range 3 {
		req := httptest.NewRequest(http.MethodGet, "http://"+e2eHomedHost+"/", nil)
		req.Host = e2eHomedHost
		req.RemoteAddr = "@"
		req.Header.Set(doorkey.Header, raw)
		rec := httptest.NewRecorder()
		b.edge.serveDoor(rec, req)
		if rec.Code != http.StatusOK || rec.Body.String() != e2eHomeMarker {
			t.Fatalf("door request %d over the hop = %d %q, want 200 from the home edge's app", i, rec.Code, rec.Body.String())
		}
		_, hdr, _ := app.seen()
		for _, h := range []string{hopHeader, hopAuthHeader, hopDoorHeader} {
			if v := hdr.Values(h); len(v) != 0 {
				t.Fatalf("door request %d: %s = %q reached the app", i, h, v)
			}
		}
	}

	if resp := public(); resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("public request after the door calls = %d, want 429", resp.StatusCode)
	}
}
