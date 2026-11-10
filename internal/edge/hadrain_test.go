package edge

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/acme/autocert"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// Planned-handover drain acknowledgements (region HA spec §25.4 steps 1
// and 4, §25.7, R3.8, R3.9). Every box is a real Edge behind a real TLS
// listener over one bucket, as in the probe-burst scene.

// drainStore counts the edges-file reads one box makes, and can fail them.
type drainStore struct {
	release.Store
	mu    sync.Mutex
	lists int
	gets  int
	fail  bool
	// failList and failGet fail only that half.
	failList, failGet bool
}

func (d *drainStore) List(ctx context.Context, prefix string) ([]string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if prefix == edgesPrefix {
		d.lists++
		if d.fail || d.failList {
			return nil, errors.New("SlowDown: please reduce your request rate")
		}
	}
	return d.Store.List(ctx, prefix)
}

func (d *drainStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	d.mu.Lock()
	if strings.HasPrefix(key, edgesPrefix) {
		d.gets++
		if d.fail || d.failGet {
			d.mu.Unlock()
			return nil, "", errors.New("SlowDown: please reduce your request rate")
		}
	}
	d.mu.Unlock()
	return d.Store.Get(ctx, key)
}

func (d *drainStore) reads() (lists, gets int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.lists, d.gets
}

func (d *drainStore) setFail(v bool) {
	d.mu.Lock()
	d.fail = v
	d.mu.Unlock()
}

// drainBox is one box of a drain scene.
type drainBox struct {
	box, ip, host, region string
	be                    *backhaulEdge
	store                 *drainStore
	// door counts requests reaching this box's 443; app counts those its
	// app saw, by path.
	door atomic.Int64
	// old makes the box run a binary from before held requests: nothing
	// answers the control paths (404), whatever its stored file says.
	old atomic.Bool
	// tenant is what an old binary's tenant app answers on the control
	// path (200, this body) instead of a 404, when set.
	tenant string
	// replay makes the box answer every control request with the first
	// answer its edge gave.
	replay   bool
	replayed []byte
	mu       sync.Mutex
	app      []string
}

func (x *drainBox) edge() *Edge { return x.be.live.Load().edge }

func (x *drainBox) appSaw() []string {
	x.mu.Lock()
	defer x.mu.Unlock()
	return append([]string(nil), x.app...)
}

type drainScene struct {
	*noticeScene
	boxes []*drainBox
	// view makes every file a holder-view peer: one data bucket and key,
	// and a fresh generation.
	view bool
	// extra is more fields for a box's file, by box.
	extra map[string]map[string]any
}

func newDrainScene(t *testing.T) *drainScene {
	return &drainScene{noticeScene: newNoticeScene(t, true)}
}

// add boots a box serving host from an app that records every path.
func (s *drainScene) add(t *testing.T, box, ip, host, region string) *drainBox {
	t.Helper()
	return s.addWith(t, box, ip, host, region, nil)
}

// addWith is add with act as the box's activator and extra routes in its
// registry.
func (s *drainScene) addWith(t *testing.T, box, ip, host, region string, act Activator, extra ...registry.Route) *drainBox {
	t.Helper()
	x := &drainBox{box: box, ip: ip, host: host, region: region}
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		x.mu.Lock()
		x.app = append(x.app, r.URL.Path)
		x.mu.Unlock()
		io.WriteString(w, "the app")
	}))
	t.Cleanup(backend.Close)
	x.store = &drainStore{Store: release.NewDirStore(s.bucket)}
	be := &backhaulEdge{store: x.store, reg: openReg(t), box: box, act: act}
	if err := be.reg.Upsert(registry.Route{Host: host, Kind: "service", Addr: backend.Listener.Addr().String(), Status: "ready", Account: "bdk", App: box}); err != nil {
		t.Fatal(err)
	}
	for _, rt := range extra {
		if err := be.reg.Upsert(rt); err != nil {
			t.Fatal(err)
		}
	}
	be.local = autocert.DirCache(t.TempDir())
	tlsCfg := be.boot(t)
	x.be = be
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		x.door.Add(1)
		if x.old.Load() && haControlPath(r.URL.Path) {
			if x.tenant != "" {
				w.Header().Set("Content-Type", "application/json")
				io.WriteString(w, x.tenant)
				return
			}
			http.NotFound(w, r)
			return
		}
		if x.replay && haControlPath(r.URL.Path) {
			x.mu.Lock()
			saved := x.replayed
			x.mu.Unlock()
			if saved == nil {
				rec := httptest.NewRecorder()
				be.live.Load().edge.ServeHTTP(rec, r)
				saved = rec.Body.Bytes()
				x.mu.Lock()
				x.replayed = saved
				x.mu.Unlock()
			}
			w.Header().Set("Content-Type", "application/json")
			w.Write(saved)
			return
		}
		be.live.Load().edge.ServeHTTP(w, r)
	}))
	srv.Listener.Close()
	srv.Listener = s.listen(t, ip)
	srv.TLS = tlsCfg
	srv.StartTLS()
	t.Cleanup(srv.Close)
	s.ca.publish(t, s.seed, host)
	s.boxes = append(s.boxes, x)
	return x
}

// drainPub is one drain-state publication of a box's file: its state and
// its ha_drain identity (0: no drain object).
type drainPub struct {
	draining, drained bool
	id                uint64
}

// file writes x's edges file at gen with publication p, in transaction
// txn-1.
func (s *drainScene) file(t *testing.T, x *drainBox, gen time.Time, p drainPub) {
	t.Helper()
	s.fileHosts(t, x, gen, p, map[string]any{x.host: map[string]any{"role": "home"}})
}

func (s *drainScene) fileHosts(t *testing.T, x *drainBox, gen time.Time, p drainPub, hosts map[string]any) {
	t.Helper()
	f := map[string]any{"v": 1, "box": x.box, "eip": x.ip, "region": x.region, "generation": gen.UTC().Format(time.RFC3339), "hosts": hosts}
	if s.view {
		f["data_bucket"], f["secrets_key_fp"], f["generation"] = "data", "fp", time.Now().UTC().Format(time.RFC3339)
	}
	if p.draining {
		f["draining"] = true
	}
	if p.drained {
		f["ha_drained"] = true
	}
	if p.id != 0 {
		f["ha_drain"] = map[string]any{"txn": "txn-1", "id": p.id}
	}
	for k, v := range s.extra[x.box] {
		f[k] = v
	}
	b, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	putJSON(t, s.seed, edgesPrefix+x.box+".json", string(b))
}

// sync brings every box's mirror and home map up to date.
func (s *drainScene) sync(t *testing.T) {
	t.Helper()
	for _, x := range s.boxes {
		if err := x.be.mirror.Refresh(context.Background()); err != nil {
			t.Fatal(err)
		}
		refreshHomeMap(t, x.be.homes)
	}
	s.key, _ = s.boxes[0].be.homes.meshKeys()
}

var (
	drainGen0 = time.Date(2026, 11, 8, 12, 0, 0, 0, time.UTC)
	notDrain  = drainPub{}
	draining1 = drainPub{draining: true, id: 101}
	drained2  = drainPub{draining: true, drained: true, id: 102}
	askDrain1 = func(x *drainBox, peer string) (bool, error) {
		return x.edge().AskDrainSeen(context.Background(), peer, "txn-1", DrainPhaseDraining, 101)
	}
	askDrained = func(x *drainBox, peer string) (bool, error) {
		return x.edge().AskDrainSeen(context.Background(), peer, "txn-1", DrainPhaseDrained, 102)
	}
)

// A receiver refreshes its fold once for a publication it has not folded,
// answers what it sees, and answers every later ask for that publication
// from memory (R3.9). Fixed and cross-region receivers answer alike: the
// fold is member-blind.
func TestHADrainAckOneFoldReadPerPublication(t *testing.T) {
	for _, tc := range []struct{ name, receiver, region string }{
		{"fixed same region", "betty", "eu-west-1"},
		{"member", "g-0123456789abcdef0123", "eu-west-1"},
		{"fixed other region", "adi", "us-east-1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newDrainScene(t)
			a := s.add(t, "annie", "127.0.0.11", "shop.example.com", "eu-west-1")
			b := s.add(t, tc.receiver, "127.0.0.12", "blog.example.com", tc.region)
			s.file(t, a, drainGen0, notDrain)
			s.file(t, b, drainGen0, notDrain)
			s.sync(t)
			s.file(t, a, drainGen0.Add(time.Minute), draining1)
			l0, g0 := b.store.reads()
			if seen, err := askDrain1(a, b.box); err != nil || !seen {
				t.Fatalf("first ask: seen=%v err=%v, want seen", seen, err)
			}
			l1, g1 := b.store.reads()
			if l1-l0 != 1 || g1-g0 != 2 {
				t.Fatalf("first ask cost %d lists and %d gets, want one fold read (1 list, 2 gets)", l1-l0, g1-g0)
			}
			if !b.edge().PeerDraining("annie") {
				t.Fatal("the receiver's fold does not show annie draining after the ack")
			}
			for range 5 {
				if seen, err := askDrain1(a, b.box); err != nil || !seen {
					t.Fatalf("repeat ask: seen=%v err=%v", seen, err)
				}
			}
			if l, g := b.store.reads(); l != l1 || g != g1 {
				t.Fatalf("repeat asks read the store: %d lists, %d gets more", l-l1, g-g1)
			}
			// Asking drained of a draining publication is not seen.
			if seen, err := a.edge().AskDrainSeen(context.Background(), b.box, "txn-1", DrainPhaseDrained, 101); err != nil || seen {
				t.Fatalf("drained of a draining publication: seen=%v err=%v", seen, err)
			}
			s.file(t, a, drainGen0.Add(2*time.Minute), drained2)
			l1, g1 = b.store.reads()
			for range 2 {
				if seen, err := askDrained(a, b.box); err != nil || !seen {
					t.Fatalf("drained ask: seen=%v err=%v", seen, err)
				}
			}
			if l, g := b.store.reads(); l-l1 != 1 || g-g1 != 2 {
				t.Fatalf("drained round cost %d lists and %d gets, want one fold read", l-l1, g-g1)
			}
		})
	}
}

// P1 (finding 1): draining and drained published in the same second. The
// drained ask names its own publication, so the remembered draining answer
// cannot stand in: the receiver reads again, drops its holders, and only
// then acknowledges.
func TestHADrainSameSecondDrainedIsReadAndEvicted(t *testing.T) {
	s := newDrainScene(t)
	a := s.add(t, "annie", "127.0.0.11", "shop.example.com", "eu-west-1")
	b := s.add(t, "betty", "127.0.0.12", "blog.example.com", "eu-west-1")
	var drops atomic.Int32
	b.edge().SetPeerDrainedHook(func(string) { drops.Add(1) })
	s.file(t, a, drainGen0, draining1)
	s.file(t, b, drainGen0, notDrain)
	s.sync(t)
	if seen, err := askDrain1(a, "betty"); err != nil || !seen {
		t.Fatalf("draining: seen=%v err=%v", seen, err)
	}
	owner := backhaulOwner{name: a.host, account: "bdk", app: "annie"}
	b.edge().backhaulHolders.remember(a.host, "annie", owner, time.Now())
	s.file(t, a, drainGen0, drained2) // the same generation
	l0, _ := b.store.reads()
	if seen, err := askDrained(a, "betty"); err != nil || !seen {
		t.Fatalf("same-second drained: seen=%v err=%v", seen, err)
	}
	if l, _ := b.store.reads(); l-l0 != 1 {
		t.Fatalf("same-second drained read %d times, want 1", l-l0)
	}
	if drops.Load() != 1 || b.edge().backhaulHolders.get(a.host, owner, time.Now()) != "" {
		t.Fatalf("acknowledged drained before evicting: hook %d, backhaul %q", drops.Load(), b.edge().backhaulHolders.get(a.host, owner, time.Now()))
	}
	// And a draining ask cannot be answered from a drained ask's memory, or
	// the reverse, across another transaction's identity.
	if seen, err := a.edge().AskDrainSeen(context.Background(), "betty", "txn-2", DrainPhaseDrained, 102); err != nil || seen {
		t.Fatalf("another transaction: seen=%v err=%v", seen, err)
	}
}

// A refresh that fails answers "not seen", caches nothing, and the next
// ask reads again.
func TestHADrainAckFailedRefreshNotSeen(t *testing.T) {
	s := newDrainScene(t)
	a := s.add(t, "annie", "127.0.0.11", "shop.example.com", "eu-west-1")
	b := s.add(t, "betty", "127.0.0.12", "blog.example.com", "eu-west-1")
	s.file(t, a, drainGen0, notDrain)
	s.file(t, b, drainGen0, notDrain)
	s.sync(t)
	s.file(t, a, drainGen0.Add(time.Minute), draining1)
	l0, _ := b.store.reads()
	b.store.setFail(true)
	for range 2 {
		if seen, err := askDrain1(a, "betty"); err != nil || seen {
			t.Fatalf("failed refresh: seen=%v err=%v, want an answer of not seen", seen, err)
		}
	}
	if l, _ := b.store.reads(); l-l0 != 2 {
		t.Fatalf("a failed refresh was cached: %d lists", l-l0)
	}
	if b.edge().PeerDraining("annie") {
		t.Fatal("the fold changed on a failed refresh")
	}
	b.store.setFail(false)
	if seen, err := askDrain1(a, "betty"); err != nil || !seen {
		t.Fatalf("after recovery: seen=%v err=%v", seen, err)
	}
}

// The fold answers only for the publication asked about: another
// publication (not yet written, or a cancelled drain) is not seen and not
// remembered.
func TestHADrainAckAnswersTheFold(t *testing.T) {
	s := newDrainScene(t)
	a := s.add(t, "annie", "127.0.0.11", "shop.example.com", "eu-west-1")
	b := s.add(t, "betty", "127.0.0.12", "blog.example.com", "eu-west-1")
	s.file(t, a, drainGen0, notDrain)
	s.file(t, b, drainGen0, notDrain)
	s.sync(t)
	for range 2 {
		if seen, err := askDrain1(a, "betty"); err != nil || seen {
			t.Fatalf("not published: seen=%v err=%v", seen, err)
		}
	}
	s.file(t, a, drainGen0, draining1)
	if seen, err := askDrain1(a, "betty"); err != nil || !seen {
		t.Fatalf("published: seen=%v err=%v", seen, err)
	}
	s.file(t, a, drainGen0.Add(time.Minute), notDrain)
	if seen, err := a.edge().AskDrainSeen(context.Background(), "betty", "txn-1", DrainPhaseDraining, 103); err != nil || seen {
		t.Fatalf("cancelled drain: seen=%v err=%v", seen, err)
	}
}

// P1 (finding 2): an ordinary poll that is still running the drained
// effects holds every ask: none can acknowledge drained until they finish.
func TestHADrainedAckWaitsForEffects(t *testing.T) {
	s := newDrainScene(t)
	a := s.add(t, "annie", "127.0.0.11", "shop.example.com", "eu-west-1")
	b := s.add(t, "betty", "127.0.0.12", "blog.example.com", "eu-west-1")
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	b.edge().SetPeerDrainedHook(func(string) {
		once.Do(func() { close(entered) })
		<-release
	})
	s.file(t, a, drainGen0, draining1)
	s.file(t, b, drainGen0, notDrain)
	s.sync(t)
	s.file(t, a, drainGen0.Add(time.Minute), drained2)
	polled := make(chan error, 1)
	go func() { polled <- b.be.homes.Refresh(context.Background()) }()
	<-entered
	// The new snapshot is published; the effects are not finished.
	if !b.edge().PeerDraining("annie") {
		t.Fatal("the poll had not published the drained fold")
	}
	asked := make(chan bool, 1)
	go func() {
		seen, _ := askDrained(a, "betty")
		asked <- seen
	}()
	select {
	case seen := <-asked:
		t.Fatalf("acknowledged (%v) while the drained effects were still running", seen)
	case <-time.After(300 * time.Millisecond):
	}
	close(release)
	if err := <-polled; err != nil {
		t.Fatal(err)
	}
	select {
	case seen := <-asked:
		if !seen {
			t.Fatal("not seen after the effects completed")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the ask never answered")
	}
}

// P2 (finding 3): the edge's own backhaul holder entries naming a drained
// box go on a fixed, cross-region receiver with no activator wired, before
// it acknowledges, and its next routing decision does not choose the box.
func TestHADrainedClearsBackhaulHolders(t *testing.T) {
	s := newDrainScene(t)
	a := s.add(t, "annie", "127.0.0.11", "shop.example.com", "eu-west-1")
	c := s.add(t, "carol", "127.0.0.13", "docs.example.com", "eu-west-1")
	b := s.add(t, "adi", "127.0.0.12", "blog.example.com", "us-east-1")
	s.view = true
	s.file(t, a, drainGen0, draining1)
	s.file(t, c, drainGen0, notDrain)
	s.file(t, b, drainGen0, notDrain)
	s.sync(t)
	owner := backhaulOwner{name: c.host, account: "bdk", app: "carol"}
	other := backhaulOwner{name: "x.example.com", account: "bdk", app: "x"}
	b.edge().backhaulHolders.remember(c.host, "annie", owner, time.Now())
	b.edge().backhaulHolders.remember("x.example.com", "carol", other, time.Now())
	if _, box := b.edge().backhaulTarget(c.host, c.ip, "carol", owner); box != "annie" {
		t.Fatalf("the learned holder was not used before the drain: %s", box)
	}
	s.file(t, a, drainGen0.Add(time.Minute), drained2)
	if seen, err := askDrained(a, "adi"); err != nil || !seen {
		t.Fatalf("drained ask: seen=%v err=%v", seen, err)
	}
	if dial, box := b.edge().backhaulTarget(c.host, c.ip, "carol", owner); box != "carol" || dial != c.ip {
		t.Fatalf("after drained the next routing chose %s (%s), want carol", box, dial)
	}
	if b.edge().backhaulHolders.get("x.example.com", other, time.Now()) != "carol" {
		t.Fatal("an entry naming another box was dropped")
	}
	// After the acknowledgement nothing installs annie again (Astra B1.2).
	if b.edge().backhaulHolders.remember(c.host, "annie", owner, time.Now()) {
		t.Fatal("a holder answer naming the drained box was remembered after the ack")
	}
	if _, box := b.edge().backhaulTarget(c.host, c.ip, "carol", owner); box != "carol" {
		t.Fatalf("after the ack the routing chose %s", box)
	}
	// A later publication that no longer says drained clears the refusal,
	// on the fold, through the undrained hook.
	var undrained []string
	b.edge().SetPeerUndrainedHook(func(ref string) { undrained = append(undrained, ref) })
	s.file(t, a, drainGen0.Add(2*time.Minute), notDrain)
	refreshHomeMap(t, b.be.homes)
	if len(undrained) != 1 || undrained[0] != "annie" {
		t.Fatalf("undrained hook %v, want [annie]", undrained)
	}
	if !b.edge().backhaulHolders.remember(c.host, "annie", owner, time.Now()) {
		t.Fatal("annie stayed refused after a publication that is not drained")
	}
}

// P2 (finding 4): two members that publish no hosts still reach each
// other, by a name the deployment's certificate mirror holds, with TLS
// verified. A stale member's lingering host with no certificate is never
// the name.
func TestHADrainHostlessMembers(t *testing.T) {
	s := newDrainScene(t)
	a := s.add(t, "g-aaaaaaaaaaaaaaaaaaaa", "127.0.0.11", "shop.example.com", "eu-west-1")
	b := s.add(t, "g-bbbbbbbbbbbbbbbbbbbb", "127.0.0.12", "blog.example.com", "eu-west-1")
	stale := &drainBox{box: "g-cccccccccccccccccccc", ip: "127.0.0.13", region: "eu-west-1"}
	s.fileHosts(t, a, drainGen0, draining1, map[string]any{})
	s.fileHosts(t, b, drainGen0, notDrain, map[string]any{})
	// A terminated member's unchanged file: an old generation and a host
	// whose certificate the mirror does not hold (sorts first).
	s.fileHosts(t, stale, drainGen0.Add(-time.Hour), notDrain, map[string]any{"aaa-gone.example.com": map[string]any{"role": "home"}})
	s.sync(t)
	_, host, err := a.be.homes.controlTarget(b.box, a.edge().certs.Load())
	if err != nil || host != "blog.example.com" {
		t.Fatalf("control name %q (%v), want the lowest mirrored name", host, err)
	}
	if seen, err := askDrain1(a, b.box); err != nil || !seen {
		t.Fatalf("hostless members: seen=%v err=%v", seen, err)
	}
	// With no usable certificate there is no name, and no unverified send.
	if _, _, err := a.be.homes.controlTarget(b.box, nil); err == nil {
		t.Fatal("a control target without a certificate mirror")
	}

	// The deployment's certificates stored only under their "+rsa" cache
	// keys (certEntryNames): the hostname is still found, the handshake
	// verifies, and the ask is answered.
	for _, x := range []*drainBox{a, b} {
		body, _, err := s.seed.Get(context.Background(), certKey(x.host))
		if err != nil {
			t.Fatal(err)
		}
		if err := s.seed.Delete(context.Background(), certKey(x.host)); err != nil {
			t.Fatal(err)
		}
		putBucket(t, s.seed, x.host+"+rsa", body)
	}
	s.sync(t)
	for _, x := range []*drainBox{a, b} {
		snap := x.be.mirror.snapshot()
		if _, bare := snap.certs[x.host]; bare {
			t.Fatalf("%s still holds a bare-name entry", x.box)
		}
		if _, rsa := snap.certs[x.host+"+rsa"]; !rsa {
			t.Fatalf("%s holds no +rsa entry", x.box)
		}
	}
	dial, host, err := a.be.homes.controlTarget(b.box, a.edge().certs.Load())
	if err != nil || host != "blog.example.com" {
		t.Fatalf("+rsa only: control name %q (%v), want blog.example.com", host, err)
	}
	// A new connection, so the ask makes its own verified handshake.
	a.edge().backhaulTransport(dial).CloseIdleConnections()
	if seen, err := a.edge().AskDrainSeen(context.Background(), b.box, "txn-1", DrainPhaseDraining, 101); err != nil || !seen {
		t.Fatalf("+rsa only: seen=%v err=%v", seen, err)
	}
}

// Folding a drained file runs the drained effects once per publication.
func TestHADrainedFoldDropsHolders(t *testing.T) {
	s := newDrainScene(t)
	a := s.add(t, "annie", "127.0.0.11", "shop.example.com", "eu-west-1")
	b := s.add(t, "betty", "127.0.0.12", "blog.example.com", "eu-west-1")
	var mu sync.Mutex
	var dropped []string
	b.edge().SetPeerDrainedHook(func(ref string) {
		mu.Lock()
		dropped = append(dropped, ref)
		mu.Unlock()
	})
	s.file(t, a, drainGen0, draining1)
	s.file(t, b, drainGen0, notDrain)
	s.sync(t)
	refreshHomeMap(t, b.be.homes)
	if len(dropped) != 0 {
		t.Fatalf("draining alone dropped %v", dropped)
	}
	s.file(t, a, drainGen0.Add(time.Minute), drained2)
	if seen, err := askDrained(a, "betty"); err != nil || !seen {
		t.Fatalf("drained ask: seen=%v err=%v", seen, err)
	}
	// A timed rewrite of the same publication runs nothing again.
	s.file(t, a, drainGen0.Add(2*time.Minute), drained2)
	refreshHomeMap(t, b.be.homes)
	refreshHomeMap(t, b.be.homes)
	mu.Lock()
	defer mu.Unlock()
	if len(dropped) != 1 || dropped[0] != "annie" {
		t.Fatalf("dropped %v, want [annie] once per publication", dropped)
	}
	if !b.edge().PeerDraining("annie") || b.edge().PeerDraining("betty") || b.edge().PeerDraining("nobody") {
		t.Fatal("PeerDraining does not follow the fold")
	}
}

// The control paths carry their own signature (R3.8). A forged, stale,
// tampered, misaddressed, oversized or hop-signed request is refused with a
// bare 404 and reads nothing; none reaches the app.
func TestHADrainRefusesForgery(t *testing.T) {
	s := newDrainScene(t)
	a := s.add(t, "annie", "127.0.0.11", "shop.example.com", "eu-west-1")
	b := s.add(t, "betty", "127.0.0.12", "blog.example.com", "eu-west-1")
	s.file(t, a, drainGen0, draining1)
	s.file(t, b, drainGen0, notDrain)
	s.sync(t)
	now := time.Now()
	body := []byte(`{"from":"annie","txn":"txn-1","phase":"draining","id":101,"nonce":"00112233445566778899aabbccddeeff"}`)
	good := func() (string, string, []byte) {
		return signHAControl(s.key, "betty", http.MethodPost, HADrainPath, "txn-1", now, body), "txn-1", body
	}
	post := func(method, auth, txn string, body []byte) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "http://blog.example.com"+HADrainPath, bytes.NewReader(body))
		if auth != "" {
			r.Header.Set(haControlAuthHeader, auth)
		}
		if txn != "" {
			r.Header.Set(haControlTxnHeader, txn)
		}
		w := httptest.NewRecorder()
		b.edge().ServeHTTP(w, r)
		return w
	}
	auth, txn, _ := good()
	if w := post(http.MethodPost, auth, txn, body); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"seen":true`) {
		t.Fatalf("a good ask: %d %q", w.Code, w.Body.String())
	}
	other := []byte("0123456789abcdef0123456789abcdef")
	big := bytes.Repeat([]byte("x"), haControlMaxBody+1)
	type req = struct {
		method, auth, txn string
		body              []byte
	}
	signed := func(b []byte) req {
		return req{http.MethodPost, signHAControl(s.key, "betty", http.MethodPost, HADrainPath, "txn-1", now, b), "txn-1", b}
	}
	for name, tc := range map[string]req{
		"no auth":        {http.MethodPost, "", txn, body},
		"no txn":         {http.MethodPost, auth, "", body},
		"other txn":      {http.MethodPost, auth, "txn-2", body},
		"other key":      {http.MethodPost, signHAControl(other, "betty", http.MethodPost, HADrainPath, "txn-1", now, body), txn, body},
		"other receiver": {http.MethodPost, signHAControl(s.key, "annie", http.MethodPost, HADrainPath, "txn-1", now, body), txn, body},
		"other path":     {http.MethodPost, signHAControl(s.key, "betty", http.MethodPost, HATakePath, "txn-1", now, body), txn, body},
		"other method":   {http.MethodPut, auth, txn, body},
		"stale":          {http.MethodPost, signHAControl(s.key, "betty", http.MethodPost, HADrainPath, "txn-1", now.Add(-2*hopSkew), body), txn, body},
		"tampered body":  {http.MethodPost, auth, txn, bytes.Replace(body, []byte("annie"), []byte("betty"), 1)},
		"hop signature":  {http.MethodPost, signHop(s.key, "blog.example.com", now), txn, body},
		"oversized":      {http.MethodPost, signHAControl(s.key, "betty", http.MethodPost, HADrainPath, "txn-1", now, big), txn, big},
		"no nonce":       signed(bytes.Replace(body, []byte(`,"nonce":"00112233445566778899aabbccddeeff"`), nil, 1)),
		"short nonce":    signed(bytes.Replace(body, []byte(`"00112233445566778899aabbccddeeff"`), []byte(`"0011"`), 1)),
		"upper nonce":    signed(bytes.Replace(body, []byte(`"00112233445566778899aabbccddeeff"`), []byte(`"00112233445566778899AABBCCDDEEFF"`), 1)),
	} {
		if w := post(tc.method, tc.auth, tc.txn, tc.body); w.Code != http.StatusNotFound || w.Body.Len() != 0 {
			t.Errorf("%s: answered %d %q, want a bare 404", name, w.Code, w.Body.String())
		}
	}
	if got := b.appSaw(); len(got) != 0 {
		t.Fatalf("the app saw %v", got)
	}
}

// Both control paths are reserved on every ingress: a client request for
// either is refused at the front door and never forwarded, whether it
// names a host served here or one homed on another box.
func TestHAControlPathsReservedOnEveryIngress(t *testing.T) {
	s := newDrainScene(t)
	a := s.add(t, "annie", "127.0.0.11", "shop.example.com", "eu-west-1")
	b := s.add(t, "betty", "127.0.0.12", "blog.example.com", "eu-west-1")
	s.file(t, a, drainGen0, notDrain)
	s.file(t, b, drainGen0, notDrain)
	s.sync(t)
	send := func(x *drainBox, host, path string, hop bool) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "http://"+host+path, strings.NewReader(`{"from":"annie"}`))
		r.Header.Set(haControlAuthHeader, "1:00")
		if hop {
			r.Header.Set(hopHeader, "1")
			r.Header.Set(hopAuthHeader, signHop(s.key, host, time.Now()))
		}
		w := httptest.NewRecorder()
		x.edge().ServeHTTP(w, r)
		return w
	}
	// The harness forwards an ordinary path through betty to annie.
	if w := send(b, a.host, "/ordinary", false); w.Code != http.StatusOK || a.door.Load() != 1 {
		t.Fatalf("control forward: %d, annie's door %d", w.Code, a.door.Load())
	}
	before := a.door.Load()
	for _, p := range []string{HADrainPath, HATakePath, HADrainPath + "/", HATakePath + "/x", "/.carlos//ha-drain", "/.carlos/./ha-take"} {
		for name, tc := range map[string]struct {
			x    *drainBox
			host string
			hop  bool
		}{
			"through a second edge": {b, a.host, false},
			"served here":           {a, a.host, false},
			"as a verified hop":     {a, a.host, true},
		} {
			if w := send(tc.x, tc.host, p, tc.hop); w.Code != http.StatusNotFound || w.Body.Len() != 0 {
				t.Errorf("%s %s: answered %d %q, want a bare 404", name, p, w.Code, w.Body.String())
			}
		}
	}
	if a.door.Load() != before {
		t.Fatalf("a control path was forwarded: annie's door moved by %d", a.door.Load()-before)
	}
	for _, x := range []*drainBox{a, b} {
		for _, p := range x.appSaw() {
			if strings.Contains(p, "ha-") {
				t.Fatalf("%s's app saw %s", x.box, p)
			}
		}
	}
}

// ha_drained is local-denied in placement, as draining is.
func TestWakeSnapshotHADrained(t *testing.T) {
	peer := wakeFile("peer")
	peer["ha_drained"] = true
	wantWakeRefs(t, wakeMap(t, wakeFile("self"), peer), "self")
	bad := wakeFile("peer")
	bad["ha_drained"] = "yes"
	wantWakeRefs(t, wakeMap(t, wakeFile("self"), bad), "self")
}

// The signature binds each part on its own: receiver, method, path,
// transaction, timestamp and body.
func TestHAControlSignatureBindsEachPart(t *testing.T) {
	key := []byte("0123456789abcdef0123456789abcdef")
	now := time.Now()
	body := []byte(`{"x":1}`)
	sig := signHAControl(key, "betty", http.MethodPost, HADrainPath, "txn-1", now, body)
	if !verifyHAControlEitherKey(key, nil, "betty", http.MethodPost, HADrainPath, "txn-1", sig, body, now) {
		t.Fatal("a good signature did not verify")
	}
	if !verifyHAControlEitherKey(nil, key, "betty", http.MethodPost, HADrainPath, "txn-1", sig, body, now) {
		t.Fatal("the next key did not verify")
	}
	for name, ok := range map[string]bool{
		"receiver": verifyHAControlEitherKey(key, nil, "annie", http.MethodPost, HADrainPath, "txn-1", sig, body, now),
		"method":   verifyHAControlEitherKey(key, nil, "betty", http.MethodPut, HADrainPath, "txn-1", sig, body, now),
		"path":     verifyHAControlEitherKey(key, nil, "betty", http.MethodPost, HATakePath, "txn-1", sig, body, now),
		"txn":      verifyHAControlEitherKey(key, nil, "betty", http.MethodPost, HADrainPath, "txn-2", sig, body, now),
		"body":     verifyHAControlEitherKey(key, nil, "betty", http.MethodPost, HADrainPath, "txn-1", sig, []byte(`{"x":2}`), now),
		"skew":     verifyHAControlEitherKey(key, nil, "betty", http.MethodPost, HADrainPath, "txn-1", sig, body, now.Add(2*hopSkew)),
		"hop":      verifyHopEitherKey(key, nil, "betty", sig, now),
		"notice":   verifyBurstNoticeEitherKey(key, nil, "betty", sig, body, now),
	} {
		if ok {
			t.Errorf("a signature verified with another %s", name)
		}
	}
}

// oldSchemaFile is an edges file as a writer from before ha_handover
// decodes it: the field is not in its struct.
type oldSchemaFile struct {
	V          int            `json:"v"`
	Box        string         `json:"box"`
	EIP        string         `json:"eip"`
	Region     string         `json:"region"`
	Generation string         `json:"generation"`
	Hosts      map[string]any `json:"hosts"`
}

// oldWriterPass is an older writer's restart against x's stored file, the
// shape of seedEdgesFileGate then the pass's write gate: it seeds its gate
// by decoding the stored object into its own struct (dropping
// ha_handover), builds the same file from its unchanged state, and skips
// the PUT when the two match. It reports whether it wrote.
func (s *drainScene) oldWriterPass(t *testing.T, x *drainBox) bool {
	t.Helper()
	stored, _, err := release.NewDirStore(s.bucket).Get(context.Background(), edgesPrefix+x.box+".json")
	if err != nil {
		t.Fatal(err)
	}
	var seed oldSchemaFile
	if err := json.Unmarshal(stored, &seed); err != nil {
		t.Fatal(err)
	}
	seed.Generation = ""
	gate, _ := json.Marshal(seed)
	next, _ := json.Marshal(oldSchemaFile{V: 1, Box: x.box, EIP: x.ip, Region: x.region,
		Hosts: map[string]any{x.host: map[string]any{"role": "home"}}})
	if string(gate) == string(next) {
		return false
	}
	putJSON(t, s.seed, edgesPrefix+x.box+".json", string(next))
	return true
}

// The withdrawal's acknowledgement is the proof the floor's file cannot be
// (held floor capability ruling, 2026-11-10). Every box with a file is
// asked, whatever the file's age:
//   - a box rolled back to a binary from before held requests keeps the
//     newer binary's capable file (its writer drops the field it does not
//     know and skips the PUT), but cannot answer: the ask fails, naming it;
//   - a quiet live box whose file is hours old answers, so the drain can
//     go on;
//   - a dead box's capable leftover file is asked and cannot answer.
func TestHADrainAckEveryFiledBox(t *testing.T) {
	s := newDrainScene(t)
	s.extra = map[string]map[string]any{"olden": {"ha_handover": 1}, "gone": {"ha_handover": 1}, "quiet": {"ha_handover": 1}}
	a := s.add(t, "annie", "127.0.0.11", "shop.example.com", "eu-west-1")
	olden := s.add(t, "olden", "127.0.0.12", "blog.example.com", "eu-west-1")
	quiet := s.add(t, "quiet", "127.0.0.13", "news.example.com", "us-east-1")
	old := time.Now().Add(-6 * time.Hour)
	s.file(t, a, drainGen0, notDrain)
	s.file(t, olden, old, notDrain)
	s.file(t, quiet, old, notDrain)
	// gone: a terminated box's leftover file, nothing listening.
	gone := &drainBox{box: "gone", ip: "127.0.0.14", host: "gone.example.com", region: "eu-west-1"}
	s.file(t, gone, old, notDrain)
	s.sync(t)

	olden.old.Store(true)
	if s.oldWriterPass(t, olden) {
		t.Fatal("the old writer wrote: an unchanged restart skips the PUT")
	}
	stored, _, err := release.NewDirStore(s.bucket).Get(context.Background(), edgesPrefix+"olden.json")
	if err != nil || !strings.Contains(string(stored), `"ha_handover":1`) {
		t.Fatalf("the rolled-back box's stored file lost the capability: %s %v", stored, err)
	}

	if peers, want := a.edge().DrainAckPeers(), []string{"gone", "olden", "quiet"}; !slices.Equal(peers, want) {
		t.Fatalf("peers %v; want %v", peers, want)
	}
	s.file(t, a, drainGen0.Add(time.Minute), draining1)
	if seen, err := askDrain1(a, "quiet"); err != nil || !seen {
		t.Fatalf("the quiet live box: seen=%v err=%v, want seen", seen, err)
	}
	if seen, err := askDrain1(a, "olden"); err == nil || seen || !strings.Contains(err.Error(), "olden answered 404") {
		t.Fatalf("the rolled-back box: seen=%v err=%v, want its 404 named", seen, err)
	}
	if seen, err := askDrain1(a, "gone"); err == nil || seen || !strings.Contains(err.Error(), "gone") {
		t.Fatalf("the dead box: seen=%v err=%v, want a failed ask naming it", seen, err)
	}
}

// The answer's wire shape, pinned: {"seen":<bool>,"sig":"<hex HMAC>"} with
// the HMAC-SHA256 under the mesh key over the answer domain, the receiver,
// the asker, the transaction, the phase, the id, the nonce and the answer,
// each followed by a newline.
func TestHADrainAnswerWireShape(t *testing.T) {
	s := newDrainScene(t)
	a := s.add(t, "annie", "127.0.0.11", "shop.example.com", "eu-west-1")
	b := s.add(t, "betty", "127.0.0.12", "blog.example.com", "eu-west-1")
	s.file(t, a, drainGen0, draining1)
	s.file(t, b, drainGen0, notDrain)
	s.sync(t)
	nonce := "00112233445566778899aabbccddeeff"
	body := []byte(`{"from":"annie","txn":"txn-1","phase":"draining","id":101,"nonce":"` + nonce + `"}`)
	r := httptest.NewRequest(http.MethodPost, "http://blog.example.com"+HADrainPath, bytes.NewReader(body))
	r.Header.Set(haControlAuthHeader, signHAControl(s.key, "betty", http.MethodPost, HADrainPath, "txn-1", time.Now(), body))
	r.Header.Set(haControlTxnHeader, "txn-1")
	w := httptest.NewRecorder()
	b.edge().ServeHTTP(w, r)
	mac := hmac.New(sha256.New, s.key)
	io.WriteString(mac, "carlos-ha-drain-answer\x00\nbetty\nannie\ntxn-1\ndraining\n101\n"+nonce+"\ntrue\n")
	want := `{"seen":true,"sig":"` + hex.EncodeToString(mac.Sum(nil)) + `"}` + "\n"
	if w.Code != http.StatusOK || w.Body.String() != want {
		t.Fatalf("answer %d %q, want %q", w.Code, w.Body.String(), want)
	}
}

// The asker takes only an answer signed for its own ask (held floor
// capability ruling, 2026-11-10). A tenant app behind an old binary that
// answers {"seen":true}, an unsigned or wrongly signed body, and another
// ask's answer replayed (its nonce differs) are each not acknowledged. A
// correct signed answer is.
func TestHADrainAnswerMustBeSignedForTheAsk(t *testing.T) {
	s := newDrainScene(t)
	a := s.add(t, "annie", "127.0.0.11", "shop.example.com", "eu-west-1")
	s.add(t, "betty", "127.0.0.12", "blog.example.com", "eu-west-1")
	old := s.add(t, "olden", "127.0.0.13", "news.example.com", "eu-west-1")
	rep := s.add(t, "rerun", "127.0.0.14", "shop2.example.com", "eu-west-1")
	for _, x := range s.boxes {
		s.file(t, x, drainGen0, notDrain)
	}
	s.sync(t)
	s.file(t, a, drainGen0.Add(time.Minute), draining1)
	if seen, err := askDrain1(a, "betty"); err != nil || !seen {
		t.Fatalf("a signed answer: seen=%v err=%v", seen, err)
	}
	old.old.Store(true)
	for _, body := range []string{
		`{"seen":true}`,
		`{"seen":true,"sig":""}`,
		`{"seen":true,"sig":"` + strings.Repeat("00", 32) + `"}`,
		`{"sig":"` + strings.Repeat("00", 32) + `"}`,
		`<!doctype html><html>an app</html>`,
	} {
		old.tenant = body
		if seen, err := askDrain1(a, "olden"); err == nil || seen {
			t.Fatalf("tenant answer %s: seen=%v err=%v, want refused", body, seen, err)
		}
	}
	rep.replay = true
	if seen, err := askDrain1(a, "rerun"); err != nil || !seen {
		t.Fatalf("the first, recorded answer: seen=%v err=%v", seen, err)
	}
	if seen, err := askDrain1(a, "rerun"); err == nil || seen || !strings.Contains(err.Error(), "not signed for this ask") {
		t.Fatalf("a replayed answer: seen=%v err=%v, want refused", seen, err)
	}
}

// Astra r2 F2.1: the member's fold is a last-good map. After a failed
// LIST, a LIST whose every GET fails, or with no poll since olden first
// published, the fold does not hold olden. So the fold cannot be the
// population: the verb's list is, and the member asks every box on it. An
// ask for a box the fold lacks reads the fold once; if olden still cannot
// be read, the ask fails naming it. Once the store answers again, within
// the same bound, olden is read and answers (the recovery case).
func TestHADrainAckListedBoxTheFoldLacks(t *testing.T) {
	for _, tc := range []string{"failed LIST", "every GET fails", "no poll since"} {
		t.Run(tc, func(t *testing.T) {
			s := newDrainScene(t)
			a := s.add(t, "annie", "127.0.0.11", "shop.example.com", "eu-west-1")
			olden := s.add(t, "olden", "127.0.0.12", "blog.example.com", "eu-west-1")
			s.file(t, a, drainGen0, notDrain)
			// annie's fold is read before olden publishes.
			if err := a.be.mirror.Refresh(context.Background()); err != nil {
				t.Fatal(err)
			}
			refreshHomeMap(t, a.be.homes)
			s.file(t, olden, drainGen0, notDrain)
			if err := olden.be.mirror.Refresh(context.Background()); err != nil {
				t.Fatal(err)
			}
			refreshHomeMap(t, olden.be.homes)
			s.key, _ = a.be.homes.meshKeys()
			s.file(t, a, drainGen0.Add(time.Minute), draining1)
			switch tc {
			case "failed LIST":
				a.store.mu.Lock()
				a.store.failList = true
				a.store.mu.Unlock()
			case "every GET fails":
				a.store.mu.Lock()
				a.store.failGet = true
				a.store.mu.Unlock()
			}
			if tc != "no poll since" {
				// A poll runs and fails: the fold keeps its last-good map.
				if err := a.be.homes.Refresh(context.Background()); err == nil {
					t.Fatal("the failing poll succeeded")
				}
			}
			if slices.Contains(a.edge().DrainAckPeers(), "olden") {
				t.Fatal("the fold already holds olden: the case is vacuous")
			}
			if tc != "no poll since" {
				if seen, err := askDrain1(a, "olden"); err == nil || seen || !strings.Contains(err.Error(), "olden") {
					t.Fatalf("a listed box the fold cannot read: seen=%v err=%v, want a failed ask naming it", seen, err)
				}
				a.store.mu.Lock()
				a.store.failList, a.store.failGet = false, false
				a.store.mu.Unlock()
			}
			// The ask reads the fold once and olden answers.
			if seen, err := askDrain1(a, "olden"); err != nil || !seen {
				t.Fatalf("recovery: seen=%v err=%v", seen, err)
			}
		})
	}
}
