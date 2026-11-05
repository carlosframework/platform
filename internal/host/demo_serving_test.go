package host

import (
	"context"
	"github.com/carlosframework/platform/internal/demobuild"
	"github.com/carlosframework/platform/internal/interactive"
	"golang.org/x/net/websocket"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/registry"
)

func TestDemoServingStream(t *testing.T) {
	store, err := openDemoTraffic(filepath.Join(t.TempDir(), "traffic.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	w := &demoWorker{traffic: store, cfg: demo.Config{Account: "shop", Fleet: "demo", Domain: "example.com", EdgeProtections: true}, box: "box"}
	now := time.Now()
	w.beginDemoServing()
	probe := w.demoHeartbeat(now).ServingProbe
	id := demo.TrafficIdentity{ID: "id", Lifetime: "life", Host: "shop.example.com"}
	rt := registry.Route{Host: id.Host, DemoHost: id.Host, DemoID: id.ID, DemoLifetime: id.Lifetime, DemoExpiresAt: now.Add(time.Hour).Unix(), FleetBox: "box", Region: "fleet/demo", Account: "shop"}
	c := demo.ServingControl{Revision: 1, Probe: probe, ValidUntil: now.Add(30 * time.Second).Unix(), Enabled: true, Demos: []demo.ServingDemo{{Identity: id, Caps: demo.TrafficCaps{Requests: 2, BodyBytes: 10}, ExpiresAt: rt.DemoExpiresAt, Initialize: true}}}
	if w.demoServingAllowed(rt, now) {
		t.Fatal("starts open")
	}
	if err = w.applyDemoServing(c, now); err != nil {
		t.Fatal(err)
	}
	if !w.demoServingAllowed(rt, time.Now()) {
		t.Fatal("valid control refused")
	}
	if err = store.Admit(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	if err = w.applyDemoServing(c, now); err == nil {
		t.Fatal("replay accepted")
	}
	w.closeDemoServing()
	if w.demoServingAllowed(rt, now) {
		t.Fatal("disconnect open")
	}
	w.beginDemoServing()
	if err = w.applyDemoServing(c, now); err == nil {
		t.Fatal("old session control accepted")
	}
	c.Probe = w.demoHeartbeat(now.Add(time.Second)).ServingProbe
	c.ValidUntil = now.Add(31 * time.Second).Unix()
	c.Demos[0].Initialize = false
	if err = w.applyDemoServing(c, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	var spent int64
	if err = store.db.QueryRow(`SELECT requests FROM demo_traffic`).Scan(&spent); err != nil || spent != 1 {
		t.Fatal("renewal/reconnect reset counter")
	}
	if w.demoServingAllowed(rt, now.Add(32*time.Second)) {
		t.Fatal("probe expired open")
	}
	w.beginDemoServing()
	c.ValidUntil = now.Add(30 * time.Second).Unix()
	c.Probe = w.demoHeartbeat(now).ServingProbe
	if err = w.applyDemoServing(c, now); err != nil {
		t.Fatal(err)
	}
	w.serving.wallNow = func() time.Time { return now.Add(-time.Second) }
	if w.demoServingAllowed(rt, time.Now()) {
		t.Fatal("clock rollback open")
	}
	w.serving.wallNow = nil
	w.beginDemoServing()
	c.Probe = w.demoHeartbeat(now).ServingProbe
	if _, err = store.db.Exec(`DELETE FROM demo_traffic`); err != nil {
		t.Fatal(err)
	}
	if err = w.applyDemoServing(c, now); err != nil || w.demoServingAllowed(rt, time.Now()) {
		t.Fatal("missing counter must close only its lifetime", err)
	}
	c.Demos[0].Initialize = true
	c.Revision++
	if err = w.applyDemoServing(c, now); err != nil || w.demoServingAllowed(rt, time.Now()) {
		t.Fatal("lost row must stay closed", err)
	}
}

func TestDemoServingStreamBoundsAndRestart(t *testing.T) {
	for _, fault := range []string{"missing", "old-revision", "expired", "delayed", "rollback", "non-increasing"} {
		t.Run(fault, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "traffic.db")
			store, err := openDemoTraffic(path)
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			w := &demoWorker{traffic: store, cfg: demo.Config{Domain: "example.com", EdgeProtections: true}}
			now := time.Now()
			w.beginDemoServing()
			id := demo.TrafficIdentity{ID: "shop", Lifetime: "life", Host: "shop.example.com"}
			c := demo.ServingControl{Revision: 2, Probe: w.demoHeartbeat(now).ServingProbe, ValidUntil: now.Add(30 * time.Second).Unix(), Enabled: true, Demos: []demo.ServingDemo{{Identity: id, Caps: demo.TrafficCaps{Requests: 2000, BodyBytes: 200000000}, ExpiresAt: now.Add(time.Hour).Unix(), Initialize: true}}}
			if err = w.applyDemoServing(c, now); err != nil {
				t.Fatal(err)
			}
			at := now.Add(time.Second)
			c.Probe = w.demoHeartbeat(at).ServingProbe
			c.ValidUntil = at.Add(30 * time.Second).Unix()
			c.Demos[0].Initialize = false
			switch fault {
			case "missing":
				c.Probe = 0
			case "old-revision":
				c.Revision = 1
			case "expired":
				c.ValidUntil = at.Unix()
			case "delayed":
				at = now.Add(32 * time.Second)
				c.ValidUntil = at.Add(30 * time.Second).Unix()
			case "rollback":
				at = now.Add(-time.Second)
			case "non-increasing":
				c.ValidUntil = now.Add(30 * time.Second).Unix()
			}
			if err = w.applyDemoServing(c, at); err == nil {
				t.Fatal("malformed control accepted")
			}
			if w.serving.enabled || w.serving.ack != 0 {
				t.Fatal("invalid control left serving/ack open")
			}
			restarted := &demoWorker{traffic: store, cfg: w.cfg}
			restarted.beginDemoServing()
			if restarted.serving.enabled || restarted.serving.revision != 2 {
				t.Fatal("restart lost revision or opened")
			}
			for i := 0; i < 10; i++ {
				restarted.demoHeartbeat(now.Add(time.Duration(i) * time.Second))
			}
			if len(restarted.serving.probes) != 4 {
				t.Fatal("probe retention unbounded")
			}
		})
	}
}

func TestDemoServingStreamDrainsBeforeAck(t *testing.T) {
	store, err := openDemoTraffic(filepath.Join(t.TempDir(), "traffic.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	w := &demoWorker{traffic: store, cfg: demo.Config{Domain: "example.com", EdgeProtections: true}}
	now := time.Now()
	w.beginDemoServing()
	c := demo.ServingControl{Revision: 1, Probe: w.demoHeartbeat(now).ServingProbe, ValidUntil: now.Add(30 * time.Second).Unix(), Enabled: true}
	if err = w.applyDemoServing(c, now); err != nil {
		t.Fatal(err)
	}
	var cancelled atomic.Bool
	w.serving.cancel = func(...demo.TrafficIdentity) { cancelled.Store(true) }
	w.demoServingGate().RLock()
	done := make(chan error, 1)
	c.Enabled = false
	c.Revision++
	go func() { done <- w.applyDemoServing(c, time.Now()) }()
	select {
	case <-done:
		t.Fatal("ack passed active write")
	case <-time.After(20 * time.Millisecond):
	}
	w.serving.mu.Lock()
	ack := w.serving.ack
	w.serving.mu.Unlock()
	if ack != 1 {
		t.Fatal("acknowledged before draining")
	}
	w.demoServingGate().RUnlock()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if w.serving.ack != 2 || w.serving.enabled || !cancelled.Load() {
		t.Fatal("off failed to cancel and acknowledge")
	}
}

func TestDemoServingStreamHeartbeat(t *testing.T) {
	store, err := openDemoTraffic(filepath.Join(t.TempDir(), "traffic.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	observed := make(chan time.Duration, 1)
	ts := httptest.NewServer(interactive.NewServer(func(ws *websocket.Conn) {
		defer ws.Close()
		var first, next demobuild.WorkerReady
		if websocket.JSON.Receive(ws, &first) != nil {
			return
		}
		at := time.Now()
		if first.ServingProbe == 0 || first.ServingAck != 0 {
			t.Error("initial heartbeat")
		}
		if websocket.JSON.Send(ws, demobuild.StreamMessage{Serving: &demo.ServingControl{Revision: 1, Probe: first.ServingProbe, ValidUntil: at.Add(30 * time.Second).Unix()}}) != nil {
			return
		}
		if websocket.JSON.Receive(ws, &next) != nil {
			return
		}
		if next.ServingProbe == first.ServingProbe || next.ServingAck != 1 {
			t.Error("renewal/ack not on heartbeat")
		}
		observed <- time.Since(at)
	}))
	defer ts.Close()
	w := &demoWorker{traffic: store, base: ts.URL, cfg: demo.Config{Fleet: "demo", Domain: "example.com"}, box: "box", credentials: func() (string, string, bool) { return "demo/box", "token", true }}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	_ = w.Connect(ctx)
	select {
	case elapsed := <-observed:
		if elapsed < 9*time.Second || elapsed > 13*time.Second {
			t.Fatalf("heartbeat interval %s", elapsed)
		}
	default:
		t.Fatal("no heartbeat renewal")
	}
	if w.serving.enabled || w.serving.connected {
		t.Fatal("disconnect did not close")
	}
}
