package host

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/demobuild"
	"github.com/carlosframework/platform/internal/democlaim"
	"github.com/carlosframework/platform/internal/interactive"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"golang.org/x/net/websocket"
)

func TestDemoMovedDelivery(t *testing.T) {
	cs := newCICountingStore(t)
	watch := release.NewChangeWatch(cs)
	key := ed25519.NewKeyFromSeed(make([]byte, 32))
	pub := key.Public().(ed25519.PublicKey)
	path := t.TempDir() + "/registry.db"
	reg, err := registry.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	row := democlaim.Moved{DemoID: "AAAAAAAAAAAAAAAAAAAAAA", Host: "shop.demos.example.com", TargetHost: "shop.bab.apps.example.com", ExpiresAt: time.Now().Add(time.Hour).Unix()}
	wire, _ := democlaim.SignMoved(key, []democlaim.Moved{row})
	_, err = cs.Put(t.Context(), democlaim.MovedKey, wire, "")
	if err != nil {
		t.Fatal(err)
	}
	pollWatch(t, watch)
	reader := newDemoMovedReader(watch)
	if err = reader.pass(t.Context(), cs, reg, pub, time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := cs.count("Get", democlaim.MovedKey); got != 1 {
		t.Fatalf("changed scope reads=%d", got)
	}
	cs.reset()
	for i := range 5 {
		if err = reader.pass(t.Context(), cs, reg, pub, time.Now().Add(time.Duration(i)*time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	if got := cs.count("Get", democlaim.MovedKey); got != 0 {
		t.Fatalf("unchanged reads=%d", got)
	}
	_, etag, _ := cs.Get(t.Context(), democlaim.MovedKey)
	if _, err = cs.Put(t.Context(), democlaim.MovedKey, []byte(`{}`), etag); err != nil {
		t.Fatal(err)
	}
	pollWatch(t, watch)
	if err = reader.pass(t.Context(), cs, reg, pub, time.Now()); err == nil {
		t.Fatal("invalid signature accepted")
	}
	got, err := reg.DemoMoved()
	if err != nil || !bytes.Equal(got, wire) {
		t.Fatal("lost verified notice")
	}
	reg.Close()
	reg, err = registry.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	got, err = reg.DemoMoved()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = democlaim.VerifyMoved(pub, got); err != nil {
		t.Fatal("restart", err)
	}
	changed := row
	changed.TargetHost = "other.bab.apps.example.com"
	bad, _ := democlaim.SignMoved(key, []democlaim.Moved{changed})
	if err = installDemoMoved(reg, pub, bad, time.Now()); err == nil {
		t.Fatal("host remapped")
	}
}

func TestDemoMovedRequiresWatch(t *testing.T) {
	cs := newCICountingStore(t)
	if err := newDemoMovedReader(nil).pass(t.Context(), cs, nil, nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	if len(cs.got()) != 0 {
		t.Fatal("unarmed reader touched bucket")
	}
	oldWatch := armedChangeWatch.Swap(nil)
	oldReady := armedDemoMovedReader.Swap(false)
	defer armedChangeWatch.Store(oldWatch)
	defer armedDemoMovedReader.Store(oldReady)
	env := map[string]string{"CARLOS_DEMO_DOMAIN": "demo.example.com", "CARLOS_CHANGE_INDEX": "read"}
	getenv := func(k string) string { return env[k] }
	baseCaps := edgesFileCapabilities(getenv)
	has := func() bool {
		return slices.Contains(withDemoMovedCapability(baseCaps, getenv), democlaim.MovedCapability)
	}
	if has() {
		t.Fatal("unarmed capability")
	}
	armedChangeWatch.Store(release.NewChangeWatch(cs))
	if has() {
		t.Fatal("reader not running")
	}
	armedDemoMovedReader.Store(true)
	if !has() {
		t.Fatal("first pass after arming did not publish capability")
	}
	if slices.Contains(baseCaps, democlaim.MovedCapability) || slices.Contains(edgesFileCapabilities(getenv), democlaim.MovedCapability) {
		t.Fatal("dynamic capability frozen into startup configuration")
	}
	for _, domain := range []string{"", "bad_domain.example.com", "DEMO.example.com", "demo.example.com:443", "demo.example.com/path"} {
		env["CARLOS_DEMO_DOMAIN"] = domain
		if has() {
			t.Fatalf("invalid demo domain %q advertised capability", domain)
		}
	}
	env["CARLOS_DEMO_DOMAIN"] = "demo.example.com"
	for _, mode := range []string{"", "0", "write"} {
		env["CARLOS_CHANGE_INDEX"] = mode
		if has() {
			t.Fatalf("change index mode %q advertised capability", mode)
		}
	}
	env["CARLOS_CHANGE_INDEX"] = "read"
	armedChangeWatch.Store(nil)
	if has() {
		t.Fatal("reader without watch advertised capability")
	}
	armedChangeWatch.Store(release.NewChangeWatch(cs))
	armedDemoMovedReader.Store(false)
	if has() {
		t.Fatal("stopped reader retained capability")
	}
}

func TestDemoMovedDeliveryStream(t *testing.T) {
	key := ed25519.NewKeyFromSeed(make([]byte, 32))
	reg, err := registry.Open(t.TempDir() + "/registry.db")
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	var rows []democlaim.Moved
	for i := range 400 {
		var id [16]byte
		binary.BigEndian.PutUint64(id[:8], uint64(i))
		rows = append(rows, democlaim.Moved{DemoID: base64.RawURLEncoding.EncodeToString(id[:]), Host: fmt.Sprintf("shop-%d.demos.example.com", i), TargetHost: fmt.Sprintf("shop-%d.bab.apps.example.com", i), ExpiresAt: time.Now().Add(time.Hour).Unix()})
	}
	wire, err := democlaim.SignMoved(key, rows)
	if err != nil {
		t.Fatal(err)
	}
	if len(wire) <= demobuild.MaxJobWire*2 {
		t.Fatal("fixture does not exercise enlarged frame")
	}
	notified := make(chan struct{}, 1)
	server := httptest.NewServer(interactive.NewServer(func(ws *websocket.Conn) {
		defer ws.Close()
		var ready demobuild.WorkerReady
		if websocket.JSON.Receive(ws, &ready) != nil {
			return
		}
		if ready.MovedCapability != democlaim.MovedCapability {
			t.Error("missing stream capability")
			return
		}
		if err := websocket.JSON.Send(ws, demobuild.StreamMessage{Moved: wire, Reconcile: true}); err != nil {
			t.Error(err)
			return
		}
		_ = websocket.JSON.Receive(ws, &ready)
	}))
	defer server.Close()
	store := &retirementReadStore{Store: release.NewDirStore(t.TempDir())}
	worker := &demoWorker{reg: reg, pub: key.Public().(ed25519.PublicKey), base: server.URL, store: store, box: "box", cfg: demo.Config{Fleet: "demo", BuildConcurrency: 1}, credentials: func() (string, string, bool) { return "demo/box", "token", true }, notify: func() { notified <- struct{}{} }}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- worker.Connect(ctx) }()
	defer func() { cancel(); <-done }()
	select {
	case <-notified:
	case <-time.After(5 * time.Second):
		t.Fatal("stream did not install snapshot")
	}
	got, err := reg.DemoMoved()
	if err != nil || !bytes.Equal(got, wire) {
		t.Fatal("stream snapshot differs", err)
	}
	if store.reads.Load() != 0 {
		t.Fatal("fleet edge polled bucket")
	}
}

func TestDemoMovedInvalidGenerationConsumed(t *testing.T) {
	for _, fault := range []string{"signature", "monotonic", "previous-key"} {
		t.Run(fault, func(t *testing.T) {
			cs := newCICountingStore(t)
			watch := release.NewChangeWatch(cs)
			key := ed25519.NewKeyFromSeed(make([]byte, 32))
			reg, err := registry.Open(t.TempDir() + "/registry.db")
			if err != nil {
				t.Fatal(err)
			}
			defer reg.Close()
			prior, _ := democlaim.SignMoved(key, []democlaim.Moved{{DemoID: "AAAAAAAAAAAAAAAAAAAAAA", Host: "shop.demos.example.com", TargetHost: "shop.bab.apps.example.com", ExpiresAt: time.Now().Add(time.Hour).Unix()}})
			if err = reg.CompareDemoMoved(nil, prior); err != nil {
				t.Fatal(err)
			}
			wire := []byte(`{}`)
			if fault != "signature" {
				wire, _ = democlaim.SignMoved(key, []democlaim.Moved{})
			}
			pub := key.Public().(ed25519.PublicKey)
			if fault == "previous-key" {
				seed := make([]byte, 32)
				seed[0] = 1
				next := ed25519.NewKeyFromSeed(seed)
				pub = next.Public().(ed25519.PublicKey)
				wire, _ = democlaim.SignMoved(next, []democlaim.Moved{})
			}
			if _, err = cs.Put(t.Context(), democlaim.MovedKey, wire, ""); err != nil {
				t.Fatal(err)
			}
			pollWatch(t, watch)
			cs.reset()
			reader := newDemoMovedReader(watch)
			for i := range 20 {
				_ = reader.pass(t.Context(), cs, reg, pub, time.Now().Add(time.Duration(i)*2*time.Second))
			}
			if n := cs.count("Get", democlaim.MovedKey); n != 1 {
				t.Fatalf("unchanged rejected generation: got %d GETs, want 1", n)
			}
			got, err := reg.DemoMoved()
			if err != nil || !bytes.Equal(got, prior) {
				t.Fatal("lost prior mapping", err)
			}
		})
	}
}

type movedTransportStore struct {
	release.Store
	gets int
	fail bool
}

func (s *movedTransportStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	s.gets++
	if s.fail {
		return nil, "", errors.New("transport unavailable")
	}
	return s.Store.Get(ctx, key)
}
func TestDemoMovedTransportBackstop(t *testing.T) {
	cs := newCICountingStore(t)
	watch := release.NewChangeWatch(cs)
	key := ed25519.NewKeyFromSeed(make([]byte, 32))
	wire, _ := democlaim.SignMoved(key, []democlaim.Moved{})
	if _, err := cs.Put(t.Context(), democlaim.MovedKey, wire, ""); err != nil {
		t.Fatal(err)
	}
	pollWatch(t, watch)
	reg, err := registry.Open(t.TempDir() + "/registry.db")
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	store := &movedTransportStore{Store: cs, fail: true}
	reader := newDemoMovedReader(watch)
	now := time.Now()
	if err = reader.pass(t.Context(), store, reg, key.Public().(ed25519.PublicKey), now); err == nil {
		t.Fatal("transport failure ignored")
	}
	store.fail = false
	for i := range 20 {
		if err = reader.pass(t.Context(), store, reg, key.Public().(ed25519.PublicKey), now.Add(time.Duration(i)*2*time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	if store.gets != 1 {
		t.Fatalf("transport retried without backoff: %d", store.gets)
	}
	if err = reader.pass(t.Context(), store, reg, key.Public().(ed25519.PublicKey), now.Add(release.ChangeIndexBackstop)); err != nil {
		t.Fatal(err)
	}
	if store.gets != 2 {
		t.Fatalf("transport did not retry at backstop: %d", store.gets)
	}
	for i := range 5 {
		_ = reader.pass(t.Context(), store, reg, key.Public().(ed25519.PublicKey), now.Add(time.Duration(i+1)*time.Hour))
	}
	if store.gets != 2 {
		t.Fatal("successful generation reread")
	}
}
