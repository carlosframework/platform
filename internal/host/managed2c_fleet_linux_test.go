//go:build linux

package host

// Managed fleets 2c-lite Task 2: the n-box world (managed2b2_onebox_linux_
// test.go) proving three-box readiness, later-box key adoption and partial
// failure, plus the world pieces Tasks 3 and 11 build on: the hub's
// applied state (hubReload), a box's start path (startOn) and the
// readiness steps (heartbeats, worker passes, the ready leg).
//
// Task 11: the same world removes boxes and fleets through the member
// doors, loses boxes in the fake cloud, restarts the console on its
// database and sends late requests to a held box; each test drives the
// production console worker, relabel pass and orphan sweep, the production
// hub and each box's production hold path and root commit.

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/compute"
	"github.com/carlosframework/platform/internal/console"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/edgeproof"
	"github.com/carlosframework/platform/internal/managedboot"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// consoleRegistry is the console's registry, read-only, for one read.
func (w *oneBoxWorld) consoleRegistry() *registry.Registry {
	w.t.Helper()
	reg, err := registry.OpenReadOnly(w.regPath)
	if err != nil {
		w.t.Fatal(err)
	}
	w.t.Cleanup(func() { reg.Close() })
	return reg
}

// heldChannels is the console registry's FleetChannelsHeld.
func (w *oneBoxWorld) heldChannels() map[string]int64 {
	w.t.Helper()
	held, err := w.consoleRegistry().FleetChannelsHeld()
	if err != nil {
		w.t.Fatal(err)
	}
	return held
}

// registryKeyFP is the fleet secrets key fingerprint the console's
// registry holds for shop.
func (w *oneBoxWorld) registryKeyFP() string {
	w.t.Helper()
	f, err := w.consoleRegistry().GetFleetContext(w.ctx, "shop")
	if err != nil || f == nil {
		w.t.Fatalf("registry fleet: %+v %v", f, err)
	}
	return f.SecretsKeyFP
}

// keyObject is the fleet key object in the shared bucket, validated.
func (w *oneBoxWorld) keyObject() managedboot.FleetKey {
	w.t.Helper()
	raw, _, err := w.bucket.Get(w.ctx, managedboot.FleetKeyObject)
	if err != nil {
		w.t.Fatalf("key object: %v", err)
	}
	k, err := managedboot.ParseFleetKey(raw, "shop")
	if err != nil {
		w.t.Fatalf("key object: %v", err)
	}
	return k
}

// request is one tenant request for host through the hub (the production
// edge's ServeHTTP, as its TLS listener hands it a request): the status and
// the box whose channel carried it ("" when none did).
func (w *oneBoxWorld) request(host string) (int, string) {
	w.t.Helper()
	rec := httptest.NewRecorder()
	w.hubEdge.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "https://"+host+"/", nil))
	return rec.Code, rec.Header().Get("X-Carlos-Test-Box")
}

// routedTo fails unless a request for host through the hub lands on label
// ("" for none: the hub answers 503 itself, a dark fleet).
func (w *oneBoxWorld) routedTo(host, label string) {
	w.t.Helper()
	code, got := w.request(host)
	if got != label || (label == "" && code != http.StatusServiceUnavailable) {
		w.t.Fatalf("request for %s: %d via %q, want %q", host, code, got, label)
	}
}

// heartbeats is one status tick on each label at at; it returns each
// box's managed_key code.
func (w *oneBoxWorld) heartbeats(at time.Time, labels ...string) map[string]string {
	w.t.Helper()
	out := map[string]string{}
	for _, l := range labels {
		out[l] = w.heartbeatFor(l, at)
	}
	return out
}

// settle is the console's readiness passes on fresh heartbeats: one status
// tick on each label at at, a worker pass, and a second one 10 seconds on.
func (w *oneBoxWorld) settle(at time.Time, labels ...string) {
	w.t.Helper()
	w.heartbeats(at, labels...)
	w.pass(at)
	w.pass(at.Add(10 * time.Second))
}

// admit is label's ready leg: one read of its ready object through the
// store door, relayed to root, which must admit the box.
func (w *oneBoxWorld) admit(label string) {
	w.t.Helper()
	b := w.box(label)
	if !b.join.readyLeg(w.ctx, w.store, time.Now(), 1, true) {
		w.t.Fatalf("%s: the ready leg did not admit", label)
	}
	if managed, admitted, err := b.door.ManagedAdmission(w.ctx); !managed || !admitted || err != nil {
		w.t.Fatalf("%s root admission: %v %v %v", label, managed, admitted, err)
	}
}

// showBox is label's line in show; fatal when it has none.
func (s obShow) box(t *testing.T, label string) (state string, checks map[string]struct{ State, Reason string }, lastError string) {
	t.Helper()
	for _, b := range s.Boxes {
		if b.Label == label {
			return b.State, b.Checks, b.LastError
		}
	}
	t.Fatalf("show has no %s: %+v", label, s.Boxes)
	return "", nil, ""
}

// assertReady fails unless every label is ready in show with every check
// passing.
func (w *oneBoxWorld) assertReady(labels ...string) {
	w.t.Helper()
	out := w.show()
	for _, l := range labels {
		state, checks, _ := out.box(w.t, l)
		if state != "ready" || len(checks) != 6 {
			w.t.Fatalf("%s: %s, checks %+v", l, state, checks)
		}
		for name, c := range checks {
			if c.State != "pass" {
				w.t.Fatalf("%s check %s: %+v", l, name, c)
			}
		}
	}
}

// addBoxes is carlos fleets boxes add --boxes n shop through the CLI door
// (request id from tag), then one worker pass; it returns what launched.
func (w *oneBoxWorld) addBoxes(n int, tag byte) []string {
	w.t.Helper()
	body := fmt.Sprintf(`{"boxes":%d,"request_id":%q}`, n, strings.Repeat(string(tag), 22))
	if code, out := w.api("POST", "/api/cli/fleets/"+obAccount+"/shop/managed-boxes", body); code != 202 && code != 200 {
		w.t.Fatalf("boxes add: %d %s", code, out)
	}
	return w.launchAll()
}

// beat is label's last published heartbeat.
func (w *oneBoxWorld) beat(label string) status.Box {
	w.t.Helper()
	raw, _, err := w.store.Get(w.ctx, "fleets/shop/status/boxes/"+label+".json")
	var b status.Box
	if err != nil || json.Unmarshal(raw, &b) != nil {
		w.t.Fatalf("%s heartbeat: %v", label, err)
	}
	return b
}

// signedHold is a hold for label's launch, signed with the console's
// release key, and its hub request, MAC'd now with the deployment's mesh
// key as the console's hold sender MACs it.
func (w *oneBoxWorld) signedHold(label, holdID string) (wire []byte, auth string) {
	w.t.Helper()
	wire, err := managedboot.SignHold(w.releaseKey, managedboot.HoldRecord{Schema: 1, Kind: managedboot.HoldKind, Fleet: "shop", Label: label,
		Op: w.box(label).join.id.Op, HoldID: holdID, DrainStart: w.at.UnixNano(), IssuedAt: w.at.UTC()})
	if err != nil {
		w.t.Fatal(err)
	}
	cur, _, err := edgeproof.LoadKeys(w.ctx, w.store)
	if err != nil {
		w.t.Fatal(err)
	}
	return wire, edge.SignFleetHold(cur, nil, "shop/"+label, wire, time.Now())
}

// postHold posts a signed hold to the hub's hold door over its listener,
// as the console reaches it: the hub's status and reply body.
func (w *oneBoxWorld) postHold(wire []byte, auth string) (int, []byte) {
	w.t.Helper()
	r, err := http.NewRequest(http.MethodPost, w.hubSrv.URL+edge.FleetHoldPath, bytes.NewReader(wire))
	if err != nil {
		w.t.Fatal(err)
	}
	r.Host = obHubHost
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set(edge.FleetProbeAuthHeader, auth)
	resp, err := http.DefaultClient.Do(r)
	if err != nil {
		w.t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, body
}

// sendHold is signedHold posted once.
func (w *oneBoxWorld) sendHold(label, holdID string) (int, []byte) {
	w.t.Helper()
	return w.postHold(w.signedHold(label, holdID))
}

// readyOneBox is a one-box fleet with box-1 ready and admitted.
func readyOneBox(t *testing.T) *oneBoxWorld {
	t.Helper()
	w := newManagedFleetWorld(t, 1)
	w.bootLabel("box-1", w.createAndLaunch())
	w.settle(w.now.Add(time.Minute), "box-1")
	w.assertReady("box-1")
	w.admit("box-1")
	return w
}

// TestManaged2CThreeBoxes: create --boxes 3 launches three boxes; they boot
// in the order box-2, box-3, box-1 against the one fleet bucket. box-2's
// create-only PUT wins; box-3 read before it landed, so its own PUT loses
// and it reads again and adopts; box-1 reads and adopts. One key object,
// one key on every box, the registry's fingerprint the object's; three ok
// heartbeats, six checks passing on each, the operation done with no
// error; shop, placed on box-2 after ready, reconciles only there.
func TestManaged2CThreeBoxes(t *testing.T) {
	w := newManagedFleetWorld(t, 3)
	// box-3's first read of the key object is answered before box-2's PUT
	// lands: absent.
	w.keyBucket = func(label string, b *mbKeyBucket) {
		if label == "box-3" {
			b.get = func(n int) ([]byte, string, error, bool) { return nil, "", os.ErrNotExist, n == 1 }
		}
	}
	w.createAndLaunch()
	if got := slices.Sorted(maps.Keys(w.userData)); !slices.Equal(got, []string{"box-1", "box-2", "box-3"}) || w.cloud.Calls()["Launch"] != 3 {
		t.Fatalf("launched %v in %d calls", got, w.cloud.Calls()["Launch"])
	}
	for _, l := range []string{"box-2", "box-3", "box-1"} {
		w.bootLabel(l, w.userData[l])
	}
	keys, err := w.bucket.List(w.ctx, "")
	if err != nil || !slices.Equal(keys, []string{managedboot.FleetKeyObject}) {
		t.Fatalf("fleet bucket: %v %v", keys, err)
	}
	obj := w.keyObject()
	for l, want := range map[string][3]int{"box-2": {1, 1, 0}, "box-3": {2, 1, 1}, "box-1": {1, 0, 0}} {
		k := w.box(l).keys
		k.mu.Lock()
		got := [3]int{k.gets, k.puts, k.lost}
		k.mu.Unlock()
		if got != want {
			t.Errorf("%s key bucket gets, puts, lost PUTs: %v, want %v", l, got, want)
		}
		if env := w.hostEnvFor(l); env["CARLOS_SECRETS_KEY"] != obj.Private {
			t.Errorf("%s did not install the stored key", l)
		}
	}
	fp, err := appconfig.PublicFingerprint(obj.Public)
	if err != nil || w.registryKeyFP() != fp || obj.Fingerprint != fp {
		t.Fatalf("registry fingerprint %q, object's %q (%q, %v)", w.registryKeyFP(), fp, obj.Fingerprint, err)
	}

	at := w.now.Add(time.Minute)
	for l, key := range w.heartbeats(at, "box-1", "box-2", "box-3") {
		if key != managedboot.KeyStatusOK {
			t.Fatalf("%s heartbeat managed_key %q", l, key)
		}
	}
	w.pass(at)
	w.pass(at.Add(10 * time.Second))
	w.assertReady("box-1", "box-2", "box-3")
	if out := w.show(); out.Operation == nil || out.Operation.State != "done" || out.Operation.Outcome != "success" || out.Operation.Error != "" {
		t.Fatalf("operation: %+v", out.Operation)
	}
	for _, l := range []string{"box-1", "box-2", "box-3"} {
		w.admit(l)
	}

	rec := w.shopRecordFor("box-2")
	for _, l := range []string{"box-1", "box-2", "box-3"} {
		w.reconcileFor(l)
		got, err := w.box(l).reg.Get(rec.Host)
		if err != nil || (got != nil) != (l == "box-2") {
			t.Fatalf("%s placed shop: %+v %v", l, got, err)
		}
	}
	if err := w.hubReload(); err != nil {
		t.Fatal(err)
	}
	// Through the hub: the labelled row goes to box-2, which starts it and
	// holds its lease; box-1 cannot start the same instance while it runs.
	if code, box := w.request(rec.Host); code != 200 || box != "box-2" {
		t.Fatalf("request for shop: %d via %q, want 200 via box-2", code, box)
	}
	got, _ := w.box("box-2").reg.Get(rec.Host)
	if err := w.startOn("box-1", *got); err == nil {
		t.Fatal("box-1 started shop while box-2 holds its lease")
	}
	if starts, _ := w.box("box-1").door.units.counts(); starts != 0 {
		t.Fatalf("box-1 root started %d units", starts)
	}
}

// TestManaged2CLaterBox: one box ready; boxes add --boxes 1 launches box-2,
// whose key step reads the object once and adopts it (no PUT; a box mints
// only before a PUT); the key door answers changed=false; box-2 becomes
// ready and the registry fingerprint does not move. While box-2 joins the
// registry holds its channel and only its channel (box-1 is never held);
// once it is ready nothing is.
func TestManaged2CLaterBox(t *testing.T) {
	w := readyOneBox(t)
	fp := w.registryKeyFP()
	if fp == "" {
		t.Fatal("no registry fingerprint after box-1")
	}
	launched := w.addBoxes(1, 'b')
	if len(launched) != 1 || w.userData["box-2"] != launched[0] {
		t.Fatalf("boxes add launched %d (%v)", len(launched), slices.Collect(maps.Keys(w.userData)))
	}
	w.bootLabel("box-2", launched[0])
	if held := w.heldChannels(); len(held) != 1 || held["shop/box-2"] == 0 {
		t.Fatalf("held while box-2 joins: %v", held)
	}
	if gets, puts, deletes := w.box("box-2").keys.counts(); gets != 1 || puts != 0 || deletes != 0 {
		t.Fatalf("box-2 key step: %d GETs, %d PUTs, %d deletes", gets, puts, deletes)
	}
	answers := w.box("box-2").keyDoor.log()
	if len(answers) != 1 || answers[0].code != 200 || answers[0].reply.Changed || answers[0].reply.Fingerprint != fp {
		t.Fatalf("key door answers: %+v", answers)
	}
	if env := w.hostEnvFor("box-2"); env["CARLOS_SECRETS_KEY"] != w.hostEnvFor("box-1")["CARLOS_SECRETS_KEY"] {
		t.Fatal("box-2 installed another key")
	}
	w.settle(w.at.Add(time.Minute), "box-1", "box-2")
	w.assertReady("box-1", "box-2")
	w.admit("box-2")
	if got := w.registryKeyFP(); got != fp {
		t.Fatalf("registry fingerprint moved: %q, was %q", got, fp)
	}
	if held := w.heldChannels(); len(held) != 0 {
		t.Fatalf("held with both ready: %v", held)
	}
}

// TestManaged2CJoiningHeld: the production hub's unlabelled fallback
// skips held channels, with the held set taken only on a reload. --boxes 2:
// both boxes join, both channels are held, and an unlabelled request is
// answered as a dark fleet (no box sees it). box-2 becomes ready first, so
// the held box-1, which sorts first, is the channel the fallback would
// otherwise take: until the hub reloads the request is still dark; after
// it, it goes to box-2. A failed reload keeps that state after box-1 is
// ready too; the next good reload sends it to box-1.
func TestManaged2CJoiningHeld(t *testing.T) {
	w := newManagedFleetWorld(t, 2)
	w.createAndLaunch()
	for _, l := range []string{"box-1", "box-2"} {
		w.bootLabel(l, w.userData[l])
	}
	rec := w.shopInstance("shop.example.com", "")
	if err := w.hubReload(); err != nil {
		t.Fatal(err)
	}
	if held := w.heldChannels(); len(held) != 2 || held["shop/box-1"] == 0 || held["shop/box-2"] == 0 {
		t.Fatalf("held while both join: %v", held)
	}
	w.routedTo(rec.Host, "")

	w.settle(w.now.Add(time.Minute), "box-2")
	w.assertReady("box-2")
	if state, _, _ := w.show().box(t, "box-1"); state != "joining" {
		t.Fatalf("box-1: %s", state)
	}
	w.admit("box-2")
	w.reconcileFor("box-2")
	if held := w.heldChannels(); len(held) != 1 || held["shop/box-1"] == 0 {
		t.Fatalf("held with box-2 ready: %v", held)
	}
	w.routedTo(rec.Host, "")
	if err := w.hubReload(); err != nil {
		t.Fatal(err)
	}
	w.routedTo(rec.Host, "box-2")

	w.hubReloadErr = errors.New("injected reload failure")
	w.settle(w.at.Add(time.Minute), "box-1", "box-2")
	w.assertReady("box-1", "box-2")
	if held := w.heldChannels(); len(held) != 0 {
		t.Fatalf("held with both ready: %v", held)
	}
	if err := w.hubReload(); err == nil {
		t.Fatal("the failing reload succeeded")
	}
	w.routedTo(rec.Host, "box-2")
	w.hubReloadErr = nil
	if err := w.hubReload(); err != nil {
		t.Fatal(err)
	}
	w.routedTo(rec.Host, "box-1")
	if got := w.box("box-1").servedHosts(); len(got) != 1 {
		t.Fatalf("box-1 saw %v", got)
	}
}

// TestManaged2CBoxSideFailure: --boxes 3 with every read of the key object
// by box-3 failing: box-3 reports object_unreadable, its storage check
// fails, and at the deadline cleanup terminates box-3 alone (every
// Terminate names its cloud ID). box-1 and box-2 are ready, admitted and
// each serves its own instance; the operation is done with
// managed_partial_failure.
func TestManaged2CBoxSideFailure(t *testing.T) {
	prevPause := mbKeyPause
	mbKeyPause = 0
	t.Cleanup(func() { mbKeyPause = prevPause })
	w := newManagedFleetWorld(t, 3)
	w.keyBucket = func(label string, b *mbKeyBucket) {
		if label == "box-3" {
			b.get = func(int) ([]byte, string, error, bool) { return nil, "", errors.New("injected read failure"), true }
		}
	}
	w.createAndLaunch()
	for _, l := range []string{"box-1", "box-2", "box-3"} {
		w.bootLabel(l, w.userData[l])
	}
	if env := w.hostEnvFor("box-3"); env["CARLOS_SECRETS_KEY"] != "" {
		t.Fatal("box-3 installed a key it could not read")
	}
	at := w.now.Add(time.Minute)
	keys := w.heartbeats(at, "box-1", "box-2", "box-3")
	if keys["box-1"] != managedboot.KeyStatusOK || keys["box-2"] != managedboot.KeyStatusOK || keys["box-3"] != managedboot.KeyStatusObjectUnreadable {
		t.Fatalf("heartbeat managed_key: %v", keys)
	}
	w.pass(at)
	w.pass(at.Add(10 * time.Second))
	w.assertReady("box-1", "box-2")
	if state, checks, _ := w.show().box(t, "box-3"); state != "joining" || checks["storage"].State != "fail" {
		t.Fatalf("box-3: %s %+v", state, checks)
	}
	if _, _, err := w.store.Get(w.ctx, "fleets/shop/boxes/box-3/ready.json"); err == nil {
		t.Fatal("ready object written for box-3")
	}
	w.admit("box-1")
	w.admit("box-2")

	deadline := w.now.Add(20 * time.Minute)
	w.settle(deadline, "box-1", "box-2")
	w.pass(deadline.Add(15 * time.Second))
	out := w.show()
	if state, _, lastErr := out.box(t, "box-3"); state == "ready" || lastErr != "managed_readiness_timeout" {
		t.Fatalf("box-3 after the deadline: %s %q", state, lastErr)
	}
	box3 := w.cloud.cloudID("box-3")
	terms := w.cloud.terminations()
	if box3 == "" || len(terms) == 0 || slices.ContainsFunc(terms, func(id string) bool { return id != box3 }) {
		t.Fatalf("Terminate calls %v, want only box-3's %q", terms, box3)
	}
	if out.Operation == nil || out.Operation.State != "done" || out.Operation.Error != "managed_partial_failure" {
		t.Fatalf("operation: %+v", out.Operation)
	}
	w.assertReady("box-1", "box-2")
	// Each survivor serves its own instance through the hub, holding its
	// lease; neither can start the other's.
	hosts := map[string]string{"box-1": w.shopInstance("shop.example.com", "box-1").Host, "box-2": w.shopInstance("shop-2.example.com", "box-2").Host}
	if err := w.hubReload(); err != nil {
		t.Fatal(err)
	}
	for _, l := range []string{"box-1", "box-2"} {
		w.reconcileFor(l)
		if code, box := w.request(hosts[l]); code != 200 || box != l {
			t.Fatalf("request for %s: %d via %q, want 200 via %s", hosts[l], code, box, l)
		}
	}
	for l, other := range map[string]string{"box-1": "box-2", "box-2": "box-1"} {
		rt, _ := w.box(other).reg.Get(hosts[other])
		if rt == nil {
			t.Fatalf("%s has no row for %s", other, hosts[other])
		}
		if err := w.startOn(l, *rt); err == nil {
			t.Fatalf("%s started %s while %s holds its lease", l, hosts[other], other)
		}
		if starts, _ := w.box(l).door.units.counts(); starts != 1 {
			t.Fatalf("%s root started %d units", l, starts)
		}
	}
}

// TestManaged2CKeyObjectMissing: a ready fleet's key object is deleted;
// boxes add --boxes 1 boots box-2, which finds no object, mints and writes
// one create-only, and the key door refuses it (409): box-2 reports
// registration_refused and never becomes ready, the registry fingerprint
// does not move and box-1's key is untouched. The known dead end of B1:
// recovery is key replacement (rule 10, deferred).
func TestManaged2CKeyObjectMissing(t *testing.T) {
	w := readyOneBox(t)
	fp := w.registryKeyFP()
	box1Key := w.hostEnvFor("box-1")["CARLOS_SECRETS_KEY"]
	if err := w.bucket.Delete(w.ctx, managedboot.FleetKeyObject); err != nil {
		t.Fatal(err)
	}
	w.bootLabel("box-2", w.addBoxes(1, 'b')[0])
	k := w.box("box-2").keys
	k.mu.Lock()
	gets, puts, won := k.gets, k.puts, k.won
	k.mu.Unlock()
	if gets != 1 || puts != 1 || won != 1 {
		t.Fatalf("box-2 key step: %d GETs, %d PUTs, %d won", gets, puts, won)
	}
	answers := w.box("box-2").keyDoor.log()
	if len(answers) != 1 || answers[0].code != 409 {
		t.Fatalf("key door answers: %+v", answers)
	}
	if env := w.hostEnvFor("box-2"); env["CARLOS_SECRETS_KEY"] != "" {
		t.Fatal("box-2 installed a key the console refused")
	}
	at := w.at.Add(time.Minute)
	if keys := w.heartbeats(at, "box-1", "box-2"); keys["box-2"] != managedboot.KeyStatusRegistrationRefused {
		t.Fatalf("box-2 heartbeat managed_key %q", keys["box-2"])
	}
	for i, step := range []time.Time{at, w.now.Add(20 * time.Minute), w.now.Add(25 * time.Minute)} {
		if i > 0 {
			w.heartbeats(step, "box-1", "box-2")
		}
		w.pass(step)
		w.pass(step.Add(10 * time.Second))
		if state, _, _ := w.show().box(t, "box-2"); state == "ready" {
			t.Fatalf("box-2 ready at %v", step.Sub(w.now))
		}
		if _, _, err := w.store.Get(w.ctx, "fleets/shop/boxes/box-2/ready.json"); err == nil {
			t.Fatal("ready object written for box-2")
		}
	}
	if !w.box("box-2").join.Joining() {
		t.Fatal("box-2 admitted")
	}
	if got := w.registryKeyFP(); got != fp || w.keyObject().Fingerprint == fp {
		t.Fatalf("registry fingerprint %q (was %q), bucket object's %q", got, fp, w.keyObject().Fingerprint)
	}
	if got := w.hostEnvFor("box-1")["CARLOS_SECRETS_KEY"]; got != box1Key {
		t.Fatal("box-1's key changed")
	}
	w.assertReady("box-1")
}

// TestManaged2CWorldHold witnesses the world pieces Task 11's removal
// tests stand on, through the production hub's hold door. A hold for box-2
// goes down box-2's channel only: 502 while box-2 has no hold branch, then
// committed by box-2's root, the first id kept; the same signed request
// again, or one MAC'd a minute ahead, is refused (the door's replay memory
// and freshness bound). Root then refuses box-2's
// starts (a second instance routed to it through the hub gets the start
// failure and starts nothing), box-1 is not held, and box-2's heartbeat
// carries the hold id with held_active counting its running unit: still 1
// with w.unitStuck after shop's record moved and its row is gone, 0 once
// the unit stops, which releases its lease, so box-1 can start shop.
func TestManaged2CWorldHold(t *testing.T) {
	w := newManagedFleetWorld(t, 2)
	w.createAndLaunch()
	for _, l := range []string{"box-1", "box-2"} {
		w.bootLabel(l, w.userData[l])
	}
	w.settle(w.now.Add(time.Minute), "box-1", "box-2")
	w.assertReady("box-1", "box-2")
	w.admit("box-1")
	w.admit("box-2")
	rec := w.shopRecordFor("box-2")
	late := w.shopInstance("shop-2.example.com", "box-2")
	w.reconcileFor("box-2")
	if err := w.hubReload(); err != nil {
		t.Fatal(err)
	}
	if code, box := w.request(rec.Host); code != 200 || box != "box-2" {
		t.Fatalf("shop before the hold: %d via %q", code, box)
	}
	w.heartbeatFor("box-2", w.at)
	if b := w.beat("box-2"); b.ManagedHold != "" || b.ManagedHeldActive != nil || b.Routes.Resident+b.Routes.Hibernating == 0 {
		t.Fatalf("unheld heartbeat: hold %q, held_active %v, routes %+v", b.ManagedHold, b.ManagedHeldActive, b.Routes)
	}

	// (Each hold below has its own id: SignHold is deterministic, so the
	// same hold MAC'd in the same second is the same request, which the
	// door's replay memory refuses, as the replay check below shows.)
	unanswered, _ := managedboot.NewHoldID()
	first, _ := managedboot.NewHoldID()
	w.setNoHoldBranch("box-2", true)
	if code, _ := w.sendHold("box-2", unanswered); code != http.StatusBadGateway {
		t.Fatalf("hold to a box with no hold branch: %d", code)
	}
	if id, _, err := w.box("box-2").door.ManagedHoldState(w.ctx); id != "" || err != nil {
		t.Fatalf("held without a hold branch: %q %v", id, err)
	}
	w.setNoHoldBranch("box-2", false)
	wire, auth := w.signedHold("box-2", first)
	code, body := w.postHold(wire, auth)
	reply, err := managedboot.ParseHoldReply(body)
	if code != 200 || err != nil || reply.Label != "box-2" || reply.HoldID != first {
		t.Fatalf("hold: %d %s %v", code, body, err)
	}
	if code, _ = w.postHold(wire, auth); code != http.StatusUnauthorized {
		t.Fatalf("replayed hold: %d", code)
	}
	cur, _, err := edgeproof.LoadKeys(w.ctx, w.store)
	if err != nil {
		t.Fatal(err)
	}
	if code, _ = w.postHold(wire, edge.SignFleetHold(cur, nil, "shop/box-2", wire, time.Now().Add(time.Minute))); code != http.StatusUnauthorized {
		t.Fatalf("hold MAC'd a minute ahead: %d", code)
	}
	second, _ := managedboot.NewHoldID()
	if code, body = w.sendHold("box-2", second); code != 200 || !strings.Contains(string(body), first) {
		t.Fatalf("second hold: %d %s", code, body)
	}
	if code, box := w.request(late.Host); code != http.StatusServiceUnavailable || box != "box-2" {
		t.Fatalf("a start routed to the held box: %d via %q", code, box)
	}
	if starts, refused := w.box("box-2").door.units.counts(); starts != 1 || refused != 1 {
		t.Fatalf("box-2 root starts %d, refused %d", starts, refused)
	}
	if id, _, err := managedboot.RootHoldAs(w.box("box-1").door.root, w.box("box-1").door.owner); id != "" || err != nil {
		t.Fatalf("box-1 held: %q %v", id, err)
	}

	heldActive := func(want int) {
		t.Helper()
		w.heartbeatFor("box-2", w.at)
		b := w.beat("box-2")
		if b.ManagedHold != first || b.ManagedHeldActive == nil || *b.ManagedHeldActive != want {
			t.Fatalf("held heartbeat: hold %q, held_active %v, want %d", b.ManagedHold, b.ManagedHeldActive, want)
		}
	}
	heldActive(1)
	for _, host := range []string{rec.Host, late.Host} {
		moved, etag, err := provision.GetRecordETag(w.ctx, w.store, obAccount, "shop", host)
		if err != nil {
			t.Fatal(err)
		}
		moved.FleetBox, moved.FleetBoxMoved = "box-1", true
		if err = provision.UpdateRecord(w.ctx, w.store, *moved, etag); err != nil {
			t.Fatal(err)
		}
	}
	w.unitStuck["box-2"] = true
	w.reconcileFor("box-2")
	if got, _ := w.box("box-2").reg.Get(rec.Host); got != nil {
		t.Fatal("box-2 kept shop's row after the move")
	}
	heldActive(1)
	if b := w.beat("box-2"); b.Routes.Resident+b.Routes.Hibernating+b.Routes.Static != 0 {
		t.Fatalf("routes after the move: %+v", b.Routes)
	}
	w.reconcileFor("box-1")
	moved, _ := w.box("box-1").reg.Get(rec.Host)
	if moved == nil {
		t.Fatal("box-1 did not place the moved shop")
	}
	if err = w.startOn("box-1", *moved); err == nil {
		t.Fatal("box-1 started shop while the stuck unit on box-2 holds its lease")
	}
	delete(w.unitStuck, "box-2")
	w.reconcileFor("box-2")
	heldActive(0)
	if err = w.startOn("box-1", *moved); err != nil {
		t.Fatalf("box-1 cannot start shop once box-2's unit stopped: %v", err)
	}
}

// The approved member copy (C-ids of the plan's copy table) the acceptance
// tests read back, verbatim, with shop's arguments.
const (
	obC22 = "removed. its machine is terminated and the box is detached"
	obC27 = "cannot remove fleet shop while apps are placed on it: shop. move them with carlos apps place, then try again. nothing changed"
	obC33 = "no boxes. add one with carlos fleets boxes add --boxes 1 shop"
	obC37 = "its machine was terminated outside the console. its instances move to the fleet's other boxes. add a box to restore capacity with carlos fleets boxes add --boxes 1 shop"
	obC63 = "removal stopped. the box did not confirm within 15 minutes that it takes no new instances, so its machine was not terminated. try again with carlos fleets boxes remove shop box-2"
)

// readyFleet is a fleet of n boxes, box-1 to box-n, all ready and admitted.
func readyFleet(t *testing.T, n int) *oneBoxWorld {
	t.Helper()
	w := newManagedFleetWorld(t, n)
	w.createAndLaunch()
	labels := w.labels()
	for _, l := range labels {
		w.bootLabel(l, w.userData[l])
	}
	w.settle(w.now.Add(time.Minute), labels...)
	w.assertReady(labels...)
	for _, l := range labels {
		w.admit(l)
	}
	return w
}

// placeShop is the console's app shop of account 42, placed on the fleet
// (the placement column the fleet's inventory and the fleet removal's
// placed-apps check read).
func (w *oneBoxWorld) placeShop() {
	w.t.Helper()
	if _, err := w.db.CreateAppIn(42, "shop", "member@example.com", time.Now()); err != nil {
		w.t.Fatal(err)
	}
	if err := w.db.SetAppPlacement(42, "shop", "fleet/shop"); err != nil {
		w.t.Fatal(err)
	}
}

// labels is every launched box's label, sorted.
func (w *oneBoxWorld) labels() []string {
	return slices.Sorted(maps.Keys(w.userData))
}

// obGate holds one tenant request on a box's channel (w.gates): arrived is
// closed once the request is on the box, which goes on when the gate opens
// (or its request is cancelled).
type obGate struct {
	arrived, release chan struct{}
	once             sync.Once
}

// open releases the held request; idempotent.
func (g *obGate) open() { g.once.Do(func() { close(g.release) }) }

// gate holds the next request for host that reaches label's channel. The
// gate opens at cleanup at the latest, so a failed test never leaves the
// box's handler blocked.
func (w *oneBoxWorld) gate(label, host string) *obGate {
	g := &obGate{arrived: make(chan struct{}), release: make(chan struct{})}
	w.holdMu.Lock()
	w.gates[label+"/"+host] = g
	w.holdMu.Unlock()
	w.t.Cleanup(g.open)
	return g
}

// holds is every hold the console has posted to the hub so far.
func (w *oneBoxWorld) holds() []managedboot.HoldRecord {
	w.holdMu.Lock()
	defer w.holdMu.Unlock()
	return append([]managedboot.HoldRecord(nil), w.holdSends...)
}

// restartConsole is a console restart: a new process's server on the same
// database file, configuration and config watch, which the TLS listener
// serves from then on. Nothing the old server held in memory survives.
func (w *oneBoxWorld) restartConsole() {
	w.t.Helper()
	st, err := console.Open(w.dbPath)
	if err != nil {
		w.t.Fatal(err)
	}
	w.t.Cleanup(func() { st.Close() })
	// NewServer clones the default transport, which must be the process's
	// own while it does: the world's hub road is put back after.
	road := http.DefaultTransport
	http.DefaultTransport = road.(hubTransport).next
	srv, err := console.NewServer(w.cfg, st)
	http.DefaultTransport = road
	if err != nil {
		w.t.Fatal(err)
	}
	if err = srv.SetManagedConfigWatch(w.ctx, w.watch); err != nil {
		w.t.Fatal(err)
	}
	w.srv, w.db = srv, st
	w.live.Store(srv)
}

// setAccountLimit rewrites the managed fleets config with an account
// limit of n boxes and lets the console see it.
func (w *oneBoxWorld) setAccountLimit(n int) {
	w.t.Helper()
	_, etag, err := w.store.Get(w.ctx, release.ManagedFleetsConfigKey)
	if err == nil {
		_, err = w.store.Put(w.ctx, release.ManagedFleetsConfigKey, obManagedConfig(n), etag)
	}
	if err == nil {
		err = release.BumpChangeIndex(w.ctx, w.store, release.ManagedFleetsConfigKey)
	}
	if err == nil {
		_, err = w.watch.Poll(w.ctx)
	}
	if err != nil {
		w.t.Fatal(err)
	}
}

// removeBox is carlos fleets boxes remove shop label through the CLI door.
// These boxes report no saved copies, so the door asks and the owner says
// yes.
func (w *oneBoxWorld) removeBox(label string) (int, string) {
	w.t.Helper()
	path := "/api/cli/fleets/" + obAccount + "/shop/boxes/" + label + "/remove"
	code, body := w.api("POST", path, "{}")
	if code == 409 && strings.Contains(string(body), `"no_saved_copy"`) {
		code, body = w.api("POST", path, acceptedNoSavedCopy(w.t, body))
	}
	return code, string(body)
}

// removeFleet is carlos fleets remove shop through the CLI door.
func (w *oneBoxWorld) removeFleet() (int, string) {
	w.t.Helper()
	code, body := w.api("POST", "/api/cli/fleets/"+obAccount+"/shop/remove", "{}")
	return code, string(body)
}

// obNotes is show's member copy: each box's state, note and removal, and
// the fleet's own note.
type obNotes struct {
	Boxes []struct{ Label, State, Note, Removal string }
	Note  string
}

func (w *oneBoxWorld) notes() obNotes {
	w.t.Helper()
	code, body := w.api("GET", "/api/cli/fleets/"+obAccount+"/shop", "")
	var out obNotes
	if code != 200 || json.Unmarshal(body, &out) != nil {
		w.t.Fatalf("show: %d %s", code, body)
	}
	return out
}

// boxNote is label's state, note and removal in show.
func (w *oneBoxWorld) boxNote(label string) (state, note, removal string) {
	w.t.Helper()
	for _, b := range w.notes().Boxes {
		if b.Label == label {
			return b.State, b.Note, b.Removal
		}
	}
	w.t.Fatalf("show has no %s", label)
	return "", "", ""
}

// labelOf is the box that host's record is labelled for.
func (w *oneBoxWorld) labelOf(host string) string {
	w.t.Helper()
	rec, _, err := provision.GetRecordETag(w.ctx, w.store, obAccount, "shop", host)
	if err != nil || rec == nil {
		w.t.Fatalf("record %s: %v", host, err)
	}
	return rec.FleetBox
}

// registryBox is label's row in the console's registry.
func (w *oneBoxWorld) registryBox(label string) registry.FleetBox {
	w.t.Helper()
	boxes, err := w.consoleRegistry().ListFleetBoxes("shop")
	if err != nil {
		w.t.Fatal(err)
	}
	for _, b := range boxes {
		if b.Label == label {
			return b
		}
	}
	w.t.Fatalf("registry has no %s", label)
	return registry.FleetBox{}
}

// beatAt is label's status tick at at, as published.
func (w *oneBoxWorld) beatAt(label string, at time.Time) status.Box {
	w.t.Helper()
	w.heartbeatFor(label, at)
	return w.beat(label)
}

// heldReport fails unless label's last heartbeat carries holdID with
// held_active want and zero registry counts.
func (w *oneBoxWorld) heldReport(label, holdID string, want int) {
	w.t.Helper()
	b := w.beat(label)
	if b.ManagedHold != holdID || b.ManagedHeldActive == nil || *b.ManagedHeldActive != want || b.Routes.Resident+b.Routes.Hibernating+b.Sidecars != 0 {
		w.t.Fatalf("%s heartbeat: hold %q (want %q), held_active %v (want %d), routes %+v, sidecars %d", label, b.ManagedHold, holdID, b.ManagedHeldActive, want, b.Routes, b.Sidecars)
	}
}

// rootHold is the hold label's root reports committed ("" when none).
func (w *oneBoxWorld) rootHold(label string) string {
	w.t.Helper()
	d := w.box(label).door
	id, held, err := managedboot.RootHoldAs(d.root, d.owner)
	if err != nil || held != (id != "") {
		w.t.Fatalf("%s root hold: %q %v %v", label, id, held, err)
	}
	return id
}

// terminated fails unless Terminate was called exactly once per label in
// labels, in that order, each with that box's persisted cloud ID and its
// launch identity, and never otherwise.
func (w *oneBoxWorld) terminated(labels ...string) {
	w.t.Helper()
	w.cloud.mu.Lock()
	ids, idents := append([]string(nil), w.cloud.terminated...), append([]compute.Identity(nil), w.cloud.identities...)
	w.cloud.mu.Unlock()
	if len(ids) != len(labels) {
		w.t.Fatalf("Terminate calls %v (%+v), want one each for %v", ids, idents, labels)
	}
	for i, l := range labels {
		if want := w.cloud.cloudID(l); ids[i] != want || idents[i] != (compute.Identity{Deployment: "test", Fleet: "shop", Label: l, Operation: idents[i].Operation}) || idents[i].Operation == "" {
			w.t.Fatalf("Terminate %d: %s %+v, want %s's %s", i, ids[i], idents[i], l, want)
		}
	}
}

// gone fails unless label is removed: terminated in show with C22, its
// ready object deleted and its registry row detached.
func (w *oneBoxWorld) gone(label string) {
	w.t.Helper()
	if state, note, removal := w.boxNote(label); state != "terminated" || note != obC22 || removal != "done" {
		w.t.Fatalf("%s in show: %s %q %q", label, state, note, removal)
	}
	if _, _, err := w.store.Get(w.ctx, "fleets/shop/boxes/"+label+"/ready.json"); !errors.Is(err, os.ErrNotExist) {
		w.t.Fatalf("%s ready object: %v", label, err)
	}
	if row := w.registryBox(label); row.Status != "detached" {
		w.t.Fatalf("%s registry row: %+v", label, row)
	}
}

// kill is label's machine terminated outside the console: the fake cloud
// reports it terminated, and its channel and heartbeats stop.
func (w *oneBoxWorld) kill(label string) {
	w.t.Helper()
	w.cloud.SetState(w.cloud.cloudID(label), compute.StateTerminated)
	w.box(label).stop()
}

// TestManaged2CRemoveAndReAdd: three ready boxes; shop's two instances run
// on box-3. carlos fleets boxes remove shop box-3 moves both records to the
// other boxes and holds box-3's channel; the console sends one hold, which
// box-3's root commits. box-3's shop unit stops with its row, so shop is
// served by its new box from then on; its second unit is slow to stop
// (stuckHosts), so box-3's heartbeats carry the hold id with held_active 1
// and zero routes and box-3 stays removing. Once that unit exits the next
// heartbeat carries the hold id with held_active 0: the console terminates
// box-3 once, with its persisted cloud ID and launch identity, confirms it,
// deletes its ready object and detaches it. fleets remove is refused C27
// while shop is placed (trashed too, ruling F12); with shop purged it
// removes box-1 and box-2 the same way, keeping the fleet, its bucket and
// its key object. Then boxes add --boxes 1, at an account limit of one box
// (every removed box released its quota), boots box-4 on the same bucket
// with no box running: one key read, no key write, the registry
// fingerprint unchanged, and box-4 ready (spec Phase 2 addendum P2).
func TestManaged2CRemoveAndReAdd(t *testing.T) {
	w := readyFleet(t, 3)
	fp, key := w.registryKeyFP(), w.keyObject()
	w.placeShop()
	shop := w.shopInstance("shop.example.com", "box-3")
	slow := w.shopInstance("shop-2.example.com", "box-3")
	for _, l := range w.labels() {
		w.reconcileFor(l)
	}
	if err := w.hubReload(); err != nil {
		t.Fatal(err)
	}
	for _, host := range []string{shop.Host, slow.Host} {
		if code, box := w.request(host); code != 200 || box != "box-3" {
			t.Fatalf("%s before the removal: %d via %q", host, code, box)
		}
	}
	w.stuckHosts["box-3/"+slow.Host] = true
	w.heartbeats(w.at, w.labels()...)

	if code, body := w.removeBox("box-3"); code != 200 || !strings.Contains(body, `"started"`) {
		t.Fatalf("boxes remove: %d %s", code, body)
	}
	for _, host := range []string{shop.Host, slow.Host} {
		if l := w.labelOf(host); l != "box-1" && l != "box-2" {
			t.Fatalf("%s labelled %q after the drain", host, l)
		}
	}
	if held := w.heldChannels(); len(held) != 1 || held["shop/box-3"] == 0 {
		t.Fatalf("held while box-3 is removed: %v", held)
	}
	if err := w.hubReload(); err != nil {
		t.Fatal(err)
	}
	for _, l := range w.labels() {
		w.reconcileFor(l)
	}
	// served checks that shop is served by the box its record names, never
	// by box-3.
	served := func() {
		t.Helper()
		if code, box := w.request(shop.Host); code != 200 || box != w.labelOf(shop.Host) {
			t.Fatalf("shop during the removal: %d via %q, its record names %s", code, box, w.labelOf(shop.Host))
		}
	}
	served()

	// The hold: sent once records no longer name box-3, committed by its root.
	w.pass(w.at.Add(time.Minute))
	sent := w.holds()
	if len(sent) != 1 || sent[0].Label != "box-3" || sent[0].Fleet != "shop" || sent[0].HoldID == "" {
		t.Fatalf("holds sent: %+v", sent)
	}
	holdID := sent[0].HoldID
	if got := w.rootHold("box-3"); got != holdID {
		t.Fatalf("box-3 root committed %q, the console sent %q", got, holdID)
	}
	// The slow unit still runs after its row is gone: box-3 keeps waiting.
	for i := 0; i < 2; i++ {
		w.heartbeatFor("box-3", w.at.Add(time.Minute))
		w.heldReport("box-3", holdID, 1)
		w.pass(w.at.Add(time.Minute))
		if state, _, removal := w.boxNote("box-3"); state != "removing" || removal != "active" {
			t.Fatalf("box-3 while its unit runs: %s %s", state, removal)
		}
		served()
	}
	if calls := w.cloud.Calls(); calls["Terminate"] != 0 {
		t.Fatalf("terminated while a unit ran: %v", calls)
	}
	// The unit exits: the next zero report drains box-3, then the console
	// terminates, confirms and detaches it.
	delete(w.stuckHosts, "box-3/"+slow.Host)
	w.reconcileFor("box-3")
	w.heartbeatFor("box-3", w.at.Add(time.Minute))
	w.heldReport("box-3", holdID, 0)
	w.pass(w.at.Add(time.Minute))
	w.pass(w.at.Add(10 * time.Second))
	w.pass(w.at.Add(time.Minute))
	w.terminated("box-3")
	w.gone("box-3")
	if n := len(w.holds()); n != 1 {
		t.Fatalf("%d holds sent, want 1", n)
	}
	w.box("box-3").stop()
	served()

	// fleets remove: refused while shop is placed on the fleet, also once it
	// is in the trash; accepted once shop is purged.
	unchanged := func(stage string) {
		t.Helper()
		for _, l := range []string{"box-1", "box-2"} {
			if state, _, removal := w.boxNote(l); state != "ready" || removal != "" || w.registryBox(l).DrainingSince != 0 {
				t.Fatalf("%s: %s %s %s, draining %d", stage, l, state, removal, w.registryBox(l).DrainingSince)
			}
		}
	}
	if code, body := w.removeFleet(); code != 409 || !strings.Contains(body, obC27) {
		t.Fatalf("fleets remove with shop placed: %d %s", code, body)
	}
	unchanged("placed")
	if err := w.db.TrashAppRow(42, "shop", time.Now()); err != nil {
		t.Fatal(err)
	}
	if code, body := w.removeFleet(); code != 409 || !strings.Contains(body, obC27) {
		t.Fatalf("fleets remove with shop in the trash: %d %s", code, body)
	}
	unchanged("trashed")
	if err := w.db.PurgeAppRow(42, "shop"); err != nil {
		t.Fatal(err)
	}
	for _, host := range []string{shop.Host, slow.Host} {
		if err := provision.DeleteRecord(w.ctx, w.store, obAccount, "shop", host); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.hubReload(); err != nil {
		t.Fatal(err)
	}
	for _, l := range []string{"box-1", "box-2"} {
		w.reconcileFor(l)
	}
	w.heartbeats(w.at, "box-1", "box-2")
	if code, body := w.removeFleet(); code != 200 || !strings.Contains(body, `"started":2`) {
		t.Fatalf("fleets remove: %d %s", code, body)
	}
	w.pass(w.at.Add(time.Minute))
	if got := w.holds(); len(got) != 3 || got[1].HoldID == got[2].HoldID || got[1].HoldID == holdID {
		t.Fatalf("holds sent: %+v", got)
	}
	for _, l := range []string{"box-1", "box-2"} {
		if w.rootHold(l) == "" {
			t.Fatalf("%s not held", l)
		}
		w.heartbeatFor(l, w.at.Add(time.Minute))
	}
	w.pass(w.at.Add(time.Minute))
	w.pass(w.at.Add(10 * time.Second))
	w.pass(w.at.Add(time.Minute))
	w.terminated("box-3", "box-1", "box-2")
	for _, l := range w.labels() {
		w.gone(l)
	}
	if out := w.notes(); out.Note != obC33 {
		t.Fatalf("show's fleet note: %q", out.Note)
	}
	for _, l := range []string{"box-1", "box-2"} {
		w.box(l).stop()
	}
	if f, err := w.consoleRegistry().GetFleetContext(w.ctx, "shop"); err != nil || f == nil || !f.Managed {
		t.Fatalf("registry fleet after the removal: %+v %v", f, err)
	}
	if keys, err := w.bucket.List(w.ctx, ""); err != nil || !slices.Equal(keys, []string{managedboot.FleetKeyObject}) || w.keyObject() != key {
		t.Fatalf("fleet bucket after the removal: %v %v", keys, err)
	}

	// boxes add brings the fleet back on the same bucket, with no box running.
	w.setAccountLimit(1)
	launched := w.addBoxes(1, 'c')
	if len(launched) != 1 || w.userData["box-4"] != launched[0] {
		t.Fatalf("boxes add launched %d: %v", len(launched), w.labels())
	}
	w.bootLabel("box-4", launched[0])
	if gets, puts, deletes := w.box("box-4").keys.counts(); gets != 1 || puts != 0 || deletes != 0 {
		t.Fatalf("box-4 key step: %d GETs, %d PUTs, %d deletes", gets, puts, deletes)
	}
	if answers := w.box("box-4").keyDoor.log(); len(answers) != 1 || answers[0].code != 200 || answers[0].reply.Changed || answers[0].reply.Fingerprint != fp {
		t.Fatalf("key door answers: %+v", answers)
	}
	w.settle(w.at.Add(time.Minute), "box-4")
	w.assertReady("box-4")
	w.admit("box-4")
	if got := w.registryKeyFP(); got != fp || w.hostEnvFor("box-4")["CARLOS_SECRETS_KEY"] != key.Private {
		t.Fatalf("registry fingerprint %q, was %q; or box-4 installed another key", got, fp)
	}
}

// obLostCopy34 is C34's frame (suspected, no evidence yet): its time is the
// box's last report.
const obLostCopy34 = ". the console is checking its machine"

// TestManaged2CLostBox: three ready boxes, shop's instance on box-2, an
// account limit of three boxes, so boxes add is refused. box-2's machine is
// terminated outside the console and box-2 stops reporting. The relabel
// pass at +19 minutes suspects nothing; at +21 minutes it stamps box-2 lost
// (C34) and, as main's relabel does for a lost box, moves shop's record to
// a surviving box. The next worker pass looks box-2's machine up once by
// its persisted cloud ID, finds it terminated with box-2's tags and
// confirms the loss (C37); box-2 stops counting toward the limit, so boxes
// add is accepted. The move step finds no record naming box-2, the box
// drains, and cleanup deletes its ready object and detaches it with no
// Terminate call. shop is served by the box its record names.
func TestManaged2CLostBox(t *testing.T) {
	w := readyFleet(t, 3)
	w.placeShop()
	shop := w.shopInstance("shop.example.com", "box-2")
	for _, l := range w.labels() {
		w.reconcileFor(l)
	}
	if err := w.hubReload(); err != nil {
		t.Fatal(err)
	}
	w.setAccountLimit(3)
	add := func() (int, string) {
		code, body := w.api("POST", "/api/cli/fleets/"+obAccount+"/shop/managed-boxes", fmt.Sprintf(`{"boxes":1,"request_id":%q}`, strings.Repeat("d", 22)))
		return code, string(body)
	}
	if code, body := add(); code != 409 || !strings.Contains(body, "box limit") {
		t.Fatalf("boxes add at the limit: %d %s", code, body)
	}
	base := w.cloud.Calls()
	t0 := w.at
	w.kill("box-2")

	w.heartbeats(t0.Add(19*time.Minute), "box-1", "box-3")
	if err := w.srv.RunFleetRelabelPass(w.ctx, t0.Add(19*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if state, note, _ := w.boxNote("box-2"); state != "ready" || note != "" || w.labelOf(shop.Host) != "box-2" {
		t.Fatalf("box-2 at +19 min: %s %q, shop on %s", state, note, w.labelOf(shop.Host))
	}
	at := t0.Add(21 * time.Minute)
	w.heartbeats(at, "box-1", "box-3")
	if err := w.srv.RunFleetRelabelPass(w.ctx, at); err != nil {
		t.Fatal(err)
	}
	if state, note, _ := w.boxNote("box-2"); state != "ready" || !strings.HasPrefix(note, "not reporting since ") || !strings.HasSuffix(note, obLostCopy34) {
		t.Fatalf("box-2 at +21 min: %s %q", state, note)
	}
	moved := w.labelOf(shop.Host)
	if moved != "box-1" && moved != "box-3" {
		t.Fatalf("shop on %q after box-2 was suspected", moved)
	}
	// The confirmed loss is a removal stamp (reason lost): STATE removing.
	w.pass(at.Add(10 * time.Second))
	if state, note, _ := w.boxNote("box-2"); state != "removing" || note != obC37 {
		t.Fatalf("box-2 after the lookup: %s %q", state, note)
	}
	if calls := w.cloud.Calls(); calls["Lookup"]-base["Lookup"] != 1 || calls["Terminate"] != base["Terminate"] {
		t.Fatalf("provider calls %v, before %v", calls, base)
	}
	if code, body := add(); code != 202 && code != 200 {
		t.Fatalf("boxes add once box-2 is confirmed gone: %d %s", code, body)
	}
	w.pass(w.at.Add(10 * time.Second))
	w.pass(w.at.Add(10 * time.Second))
	if w.labelOf(shop.Host) != moved {
		t.Fatalf("shop moved again, to %s", w.labelOf(shop.Host))
	}
	w.terminated()
	w.gone("box-2")
	if calls := w.cloud.Calls(); calls["Lookup"]-base["Lookup"] != 1 || calls["Terminate"] != base["Terminate"] {
		t.Fatalf("provider calls %v, before %v", calls, base)
	}
	if err := w.hubReload(); err != nil {
		t.Fatal(err)
	}
	w.reconcileFor(moved)
	if code, box := w.request(shop.Host); code != 200 || box != moved {
		t.Fatalf("shop after box-2 was detached: %d via %q, want %s", code, box, moved)
	}
}

// obLostOutcome is what a one-survivor loss leaves behind, for comparing a
// run with a console restart against one without.
type obLostOutcome struct {
	ShopOn, Box1, Box2, Note2, Row2 string
	Moves                           int
	Calls                           map[string]int
}

// TestManaged2CLostOneSurvivor (Review Focus 4): two ready boxes, shop's
// instance on box-2; box-2's machine is terminated outside the console.
// The orphan sweep's hourly tick at +5 minutes, before the relabel pass
// would call box-2 lost, finds the machine terminated and stamps box-2;
// the next worker pass looks it up and confirms the loss. The move step,
// which with one active survivor still reads the fleet whole, moves shop's
// record to box-1 before box-2 drains; box-1 serves shop and box-2 is
// detached with no Terminate call. In the restart run the move step's
// record write lands and the console is cut off right after it, before
// its drain CAS, as a crash between the two would leave it; the console
// then restarts and the next attempt, with nothing left to move, drains
// box-2. Both runs end the same: one move, the same rows
// and the same provider calls.
func TestManaged2CLostOneSurvivor(t *testing.T) {
	run := func(t *testing.T, restart bool) obLostOutcome {
		var logs obLog
		logs.capture(t)
		w := readyFleet(t, 2)
		w.placeShop()
		shop := w.shopInstance("shop.example.com", "box-2")
		for _, l := range w.labels() {
			w.reconcileFor(l)
		}
		if err := w.hubReload(); err != nil {
			t.Fatal(err)
		}
		base := w.cloud.Calls()
		t0 := w.at
		w.kill("box-2")

		at := t0.Add(5 * time.Minute)
		w.heartbeats(at, "box-1")
		report, err := w.srv.RunManagedOrphanSweep(w.ctx, at)
		if err != nil || len(report.Findings) != 1 || report.Findings[0].Kind != "live_but_terminated" || report.Findings[0].Label != "box-2" {
			t.Fatalf("sweep: %+v %v", report, err)
		}
		if _, note, _ := w.boxNote("box-2"); !strings.HasSuffix(note, obLostCopy34) || w.labelOf(shop.Host) != "box-2" {
			t.Fatalf("box-2 after the sweep: %q, shop on %s", note, w.labelOf(shop.Host))
		}
		w.pass(at.Add(10 * time.Second))
		if state, note, _ := w.boxNote("box-2"); state != "removing" || note != obC37 {
			t.Fatalf("box-2 after the lookup: %s %q", state, note)
		}
		// The move step: its record write must land while box-2's
		// persisted row is still ready with no drain recorded. In the
		// restart run the console is cut off right after that write, as a
		// crash there leaves it: no drain CAS.
		var atWrite obStored
		var atWriteErr error
		ctx, cut := context.WithCancel(w.ctx)
		defer cut()
		w.consoleStore.afterPut(provision.RecordKey(obAccount, "shop", shop.Host), func() {
			atWrite, atWriteErr = w.storedErr("box-2")
			if restart {
				cut()
			}
		})
		w.at = w.at.Add(10 * time.Second)
		err = w.srv.RunManagedFleetsPass(ctx, w.at)
		if atWriteErr != nil || atWrite.State != "ready" || atWrite.Removal == nil || !atWrite.Removal.DrainedAt.IsZero() {
			t.Fatalf("box-2's row when shop's record was written: %+v %v", atWrite, atWriteErr)
		}
		if w.labelOf(shop.Host) != "box-1" {
			t.Fatalf("shop on %s after the move step", w.labelOf(shop.Host))
		}
		drained := func(stage string) {
			t.Helper()
			if row := w.stored("box-2"); row.State != "terminating" || row.Removal == nil || row.Removal.DrainedAt.IsZero() {
				t.Fatalf("%s: box-2's row %s, removal %+v", stage, row.State, row.Removal)
			}
		}
		if !restart {
			if err != nil {
				t.Fatalf("the move step's pass: %v", err)
			}
			drained("after the move step")
		} else {
			if err == nil || ctx.Err() == nil {
				t.Fatalf("the move step's pass after the cut: %v", err)
			}
			if row := w.stored("box-2"); row.State != "ready" || row.Removal == nil || !row.Removal.DrainedAt.IsZero() || w.registryBox("box-2").Status != "active" {
				t.Fatalf("box-2 drained without its CAS: %s %+v", row.State, row.Removal)
			}
			w.restartConsole()
			w.pass(w.at.Add(time.Minute))
			drained("after the restart")
		}
		w.pass(w.at.Add(10 * time.Second))
		w.terminated()
		w.gone("box-2")
		if err := w.hubReload(); err != nil {
			t.Fatal(err)
		}
		w.reconcileFor("box-1")
		if code, box := w.request(shop.Host); code != 200 || box != "box-1" {
			t.Fatalf("shop after the loss: %d via %q", code, box)
		}
		calls := w.cloud.Calls()
		for k, v := range base {
			calls[k] -= v
		}
		out := obLostOutcome{ShopOn: w.labelOf(shop.Host), Row2: w.registryBox("box-2").Status, Calls: calls,
			Moves: logs.count("fleet relabel shop: shop.example.com from box-2 to box-1")}
		out.Box1, _, _ = w.boxNote("box-1")
		out.Box2, out.Note2, _ = w.boxNote("box-2")
		return out
	}
	var straight, restarted obLostOutcome
	t.Run("straight", func(t *testing.T) { straight = run(t, false) })
	t.Run("restart", func(t *testing.T) { restarted = run(t, true) })
	if straight.Moves != 1 || !reflect.DeepEqual(straight, restarted) {
		t.Fatalf("a restart between the move and the drain changed the outcome:\n straight %+v\n restart  %+v", straight, restarted)
	}
}

// obStored is label's managed_boxes row as the console persisted it: its
// state and its removal stamp, read from the database file directly.
type obStored struct {
	State   string
	Removal *struct {
		DrainStart int64     `json:"drain_start"`
		WaitUntil  time.Time `json:"wait_until"`
		HoldID     string    `json:"hold_id"`
		DrainedAt  time.Time `json:"drained_at"`
		Stopped    string    `json:"stopped"`
	} `json:"removal"`
}

// storedErr is label's persisted row (stored), with no test failure, for
// use inside a console call (a store hook).
func (w *oneBoxWorld) storedErr(label string) (obStored, error) {
	var out obStored
	var launch []byte
	err := w.sqlDo(func(db *sql.DB) error {
		return db.QueryRowContext(w.ctx, `SELECT state, launch FROM managed_boxes WHERE fleet='shop' AND label=?`, label).Scan(&out.State, &launch)
	})
	if err == nil {
		err = json.Unmarshal(launch, &out)
	}
	return out, err
}

// stored is label's persisted managed_boxes row.
func (w *oneBoxWorld) stored(label string) obStored {
	w.t.Helper()
	out, err := w.storedErr(label)
	if err != nil {
		w.t.Fatalf("%s row: %v", label, err)
	}
	return out
}

// sqlDo runs f on a connection of the test's own to the console database.
func (w *oneBoxWorld) sqlDo(f func(*sql.DB) error) error {
	db, err := sql.Open("sqlite", w.dbPath)
	if err != nil {
		return err
	}
	defer db.Close()
	return f(db)
}

// sqlExec runs one statement on the console database (a test trigger).
func (w *oneBoxWorld) sqlExec(stmt string) {
	w.t.Helper()
	if err := w.sqlDo(func(db *sql.DB) error { _, err := db.ExecContext(w.ctx, stmt); return err }); err != nil {
		w.t.Fatalf("%s: %v", stmt, err)
	}
}

// placementOf is app's placement column in the console database.
func (w *oneBoxWorld) placementOf(app string) string {
	w.t.Helper()
	var placement string
	if err := w.sqlDo(func(db *sql.DB) error {
		return db.QueryRowContext(w.ctx, `SELECT placement FROM apps WHERE account_id=42 AND app=?`, app).Scan(&placement)
	}); err != nil {
		w.t.Fatalf("%s placement: %v", app, err)
	}
	return placement
}

// obClock is a console clock the test moves: the managed doors' and the
// worker's clock reading (Server.managedClock, which has no exported
// setter; set through reflect, a test-only seam).
type obClock struct{ ns atomic.Int64 }

func (c *obClock) now() time.Time  { return time.Unix(0, c.ns.Load()).UTC() }
func (c *obClock) set(t time.Time) { c.ns.Store(t.UnixNano()) }

// useClock makes srv's managed doors read c, as its worker passes do, so
// a removal's wait and its passes share one monotonic clock.
func (w *oneBoxWorld) useClock(srv *console.Server, c *obClock) {
	w.t.Helper()
	f := reflect.ValueOf(srv).Elem().FieldByName("managedClock")
	now := c.now
	if !f.IsValid() || f.Type() != reflect.TypeOf(now) {
		w.t.Fatal("console.Server has no managedClock func() time.Time field")
	}
	reflect.NewAt(f.Type(), unsafe.Pointer(f.UnsafeAddr())).Elem().Set(reflect.ValueOf(now))
}

// obLog captures the process log for a test: the console's operator lines.
type obLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *obLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

// capture sends the log here, and to the test's own output, until t ends.
func (l *obLog) capture(t *testing.T) {
	prev := log.Writer()
	log.SetOutput(io.MultiWriter(l, prev))
	t.Cleanup(func() { log.SetOutput(prev) })
}

// count is how many logged lines contain s.
func (l *obLog) count(s string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Count(l.buf.String(), s)
}

// TestManaged2CConsoleRestartMidRemove (Review Focus 2): a fresh console on
// the same database at every step of a removal, and the removal completes
// with one hold and at most one Terminate before the hourly phase.
//
//   - Between the drain and the removal stamp: the first boxes remove
//     drains box-2 (shop moves to box-1) and its stamp write fails (a test
//     trigger on managed_boxes, as a crash before that write leaves it).
//     After a restart box-2 is ready and draining with no removal; worker
//     passes neither terminate it nor clear the drain; the re-run is
//     accepted and its stamp adopts the original drain start.
//   - During the wait before the hold is sent, and after it is committed
//     (box-2's slow unit keeps held_active at 1).
//   - After the terminating CAS, and at every confirm check after the one
//     Terminate (+1, +3, +8 minutes) while the machine keeps reporting
//     running: no second Terminate. At the first hourly-phase check (+18
//     minutes) the removal may send one more, which it does; the machine
//     then reports terminated and the next check confirms and detaches.
func TestManaged2CConsoleRestartMidRemove(t *testing.T) {
	w := readyFleet(t, 2)
	w.placeShop()
	shop := w.shopInstance("shop.example.com", "box-2")
	for _, l := range w.labels() {
		w.reconcileFor(l)
	}
	if err := w.hubReload(); err != nil {
		t.Fatal(err)
	}
	if code, box := w.request(shop.Host); code != 200 || box != "box-2" {
		t.Fatalf("shop before the removal: %d via %q", code, box)
	}
	w.stuckHosts["box-2/"+shop.Host] = true
	w.heartbeats(w.at, w.labels()...)

	// The drain commits, the removal stamp does not.
	w.sqlExec(`CREATE TRIGGER t11_no_stamp BEFORE UPDATE ON managed_boxes WHEN json_extract(NEW.launch,'$.removal') IS NOT NULL BEGIN SELECT RAISE(ABORT,'cut before the removal stamp'); END`)
	if code, body := w.removeBox("box-2"); code != http.StatusServiceUnavailable || !strings.Contains(body, "could not start the removal. try again") {
		t.Fatalf("boxes remove with the stamp cut: %d %s", code, body)
	}
	w.sqlExec(`DROP TRIGGER t11_no_stamp`)
	drain := w.registryBox("box-2").DrainingSince
	if drain == 0 || w.labelOf(shop.Host) != "box-1" {
		t.Fatalf("after the cut: draining since %d, shop on %s", drain, w.labelOf(shop.Host))
	}
	w.restartConsole()
	noRemoval := func(stage string) {
		t.Helper()
		row := w.stored("box-2")
		if state, _, removal := w.boxNote("box-2"); row.State != "ready" || row.Removal != nil || state != "ready" || removal != "" {
			t.Fatalf("%s: row %+v, show %s %q", stage, row, state, removal)
		}
		if got := w.registryBox("box-2").DrainingSince; got != drain {
			t.Fatalf("%s: draining since %d, was %d", stage, got, drain)
		}
		if calls := w.cloud.Calls(); calls["Terminate"] != 0 || len(w.holds()) != 0 {
			t.Fatalf("%s: %v, %d holds", stage, calls, len(w.holds()))
		}
	}
	noRemoval("after the restart")
	w.pass(w.at.Add(time.Minute))
	w.pass(w.at.Add(time.Minute))
	noRemoval("after two worker passes")
	if code, body := w.removeBox("box-2"); code != 200 || !strings.Contains(body, `"started"`) {
		t.Fatalf("boxes remove again: %d %s", code, body)
	}
	if row := w.stored("box-2"); row.Removal == nil || row.Removal.DrainStart != drain || w.registryBox("box-2").DrainingSince != drain {
		t.Fatalf("the re-run's stamp %+v, the drain began %d", row.Removal, drain)
	}
	if err := w.hubReload(); err != nil {
		t.Fatal(err)
	}
	for _, l := range w.labels() {
		w.reconcileFor(l)
	}

	w.restartConsole() // waiting, no hold sent yet
	w.pass(w.at.Add(time.Minute))
	sent := w.holds()
	if len(sent) != 1 || w.rootHold("box-2") != sent[0].HoldID || w.stored("box-2").Removal.HoldID != sent[0].HoldID {
		t.Fatalf("holds %+v, box-2 root %q", sent, w.rootHold("box-2"))
	}
	holdID := sent[0].HoldID

	w.restartConsole() // waiting, the hold committed
	w.heartbeatFor("box-2", w.at.Add(time.Minute))
	w.heldReport("box-2", holdID, 1)
	w.pass(w.at.Add(time.Minute))
	if state, _, removal := w.boxNote("box-2"); state != "removing" || removal != "active" || len(w.holds()) != 1 {
		t.Fatalf("box-2 after a restart while held: %s %s, %d holds", state, removal, len(w.holds()))
	}
	delete(w.stuckHosts, "box-2/"+shop.Host)
	w.reconcileFor("box-2")
	w.heartbeatFor("box-2", w.at.Add(time.Minute))
	w.heldReport("box-2", holdID, 0)
	w.pass(w.at.Add(time.Minute))
	if row := w.stored("box-2"); row.State != "terminating" || w.cloud.Calls()["Terminate"] != 0 {
		t.Fatalf("after the drain: %s, %v", row.State, w.cloud.Calls())
	}

	// The machine keeps reporting running after the Terminate lands.
	w.cloud.keepRunning("box-2", true)
	w.restartConsole() // after the terminating CAS
	sentAt := w.at.Add(10 * time.Second)
	w.pass(sentAt)
	w.terminated("box-2")
	id := w.cloud.cloudID("box-2")
	for _, check := range []time.Duration{time.Minute, 3 * time.Minute, 8 * time.Minute} {
		w.restartConsole()
		w.pass(sentAt.Add(check))
		w.pass(sentAt.Add(check + 10*time.Second))
		if got := w.cloud.terminations(); len(got) != 1 {
			t.Fatalf("Terminate calls %v at the +%v check, want one", got, check)
		}
		if state, _, _ := w.boxNote("box-2"); state != "removing" {
			t.Fatalf("box-2 at the +%v check: %s", check, state)
		}
	}
	w.restartConsole()
	w.pass(sentAt.Add(18*time.Minute - time.Second))
	if got := w.cloud.terminations(); len(got) != 1 {
		t.Fatalf("Terminate calls %v before the hourly phase", got)
	}
	// The first hourly-phase check: one more Terminate is allowed, to the
	// same machine with the same identity; this one lands.
	w.cloud.keepRunning("box-2", false)
	w.restartConsole()
	w.pass(sentAt.Add(18 * time.Minute))
	if got := w.cloud.terminations(); len(got) != 2 || got[0] != id || got[1] != id {
		t.Fatalf("Terminate calls %v at the hourly-phase check, want two on %s", got, id)
	}
	w.restartConsole()
	w.pass(sentAt.Add(18*time.Minute + 59*time.Minute))
	if got := w.cloud.terminations(); len(got) != 2 || w.stored("box-2").State == "terminated" {
		t.Fatalf("before the next hourly check: %v, %s", got, w.stored("box-2").State)
	}
	w.pass(sentAt.Add(18*time.Minute + time.Hour))
	w.gone("box-2")
	if got := w.cloud.terminations(); len(got) != 2 {
		t.Fatalf("Terminate calls %v after the confirmation", got)
	}
	if got := w.holds(); len(got) != 1 || got[0].HoldID != holdID {
		t.Fatalf("holds sent: %+v", got)
	}
	if code, box := w.request(shop.Host); code != 200 || box != "box-1" || w.labelOf(shop.Host) != "box-1" {
		t.Fatalf("shop after the removal: %d via %q", code, box)
	}
}

// TestManaged2CLateRequestRefused (rule 21; Astra r3 P1s 1-3, ruling F10(c)):
// box-2 is ready while box-1 still joins; the hub's last good reload holds
// box-1, and every reload after it fails, so the hub keeps that held set
// and its routes to the end. shop's instance is labelled box-2; a second
// instance, unlabelled, is deleted after the hub's last reload (so the
// drain has nothing unlabelled to strand on) while the stale hub still
// routes it. A request for shop is bound to box-2's channel and held there.
// boxes remove shop box-2 moves shop to box-1 and box-2's root commits the
// hold. Then an unlabelled request through the stale hub (its fallback
// skips the held box-1) and the held request, released, both land on box-2,
// get the start-failure answer and start nothing. box-2's next heartbeat
// carries the hold id with held_active 0 and zero routes, and the console
// terminates box-2 once, with its identity.
func TestManaged2CLateRequestRefused(t *testing.T) {
	w := newManagedFleetWorld(t, 2)
	w.createAndLaunch()
	for _, l := range []string{"box-1", "box-2"} {
		w.bootLabel(l, w.userData[l])
	}
	w.placeShop()
	shop := w.shopInstance("shop.example.com", "box-2")
	unlabelled := w.shopInstance("shop-u.example.com", "")
	w.settle(w.now.Add(time.Minute), "box-2")
	w.assertReady("box-2")
	w.admit("box-2")
	w.reconcileFor("box-2")
	if err := w.hubReload(); err != nil {
		t.Fatal(err)
	}
	w.hubReloadErr = errors.New("injected reload failure")
	w.settle(w.at.Add(time.Minute), "box-1", "box-2")
	w.assertReady("box-1", "box-2")
	w.admit("box-1")
	w.reconcileFor("box-1")
	if err := provision.DeleteRecord(w.ctx, w.store, obAccount, "shop", unlabelled.Host); err != nil {
		t.Fatal(err)
	}

	// A request for shop, bound to box-2's channel, held on the box.
	g := w.gate("box-2", shop.Host)
	type answer struct {
		code int
		box  string
	}
	late, joined := make(chan answer, 1), make(chan struct{})
	go func() {
		defer close(joined)
		code, box := w.request(shop.Host)
		late <- answer{code, box}
	}()
	// On every path, failures included: open the gate, then join the request.
	t.Cleanup(func() {
		g.open()
		select {
		case <-joined:
		case <-time.After(10 * time.Second):
			t.Error("the held request never returned")
		}
	})
	select {
	case <-g.arrived:
	case <-time.After(10 * time.Second):
		t.Fatal("the request for shop never reached box-2")
	}

	w.heartbeats(w.at, "box-1", "box-2")
	if code, body := w.removeBox("box-2"); code != 200 || !strings.Contains(body, `"started"`) {
		t.Fatalf("boxes remove: %d %s", code, body)
	}
	if w.labelOf(shop.Host) != "box-1" {
		t.Fatalf("shop on %s after the drain", w.labelOf(shop.Host))
	}
	if held := w.heldChannels(); len(held) != 1 || held["shop/box-2"] == 0 {
		t.Fatalf("registry held set: %v", held)
	}
	if err := w.hubReload(); err == nil {
		t.Fatal("the hub's reload succeeded")
	}
	w.pass(w.at.Add(time.Minute))
	sent := w.holds()
	if len(sent) != 1 || w.rootHold("box-2") != sent[0].HoldID {
		t.Fatalf("holds %+v, box-2 root %q", sent, w.rootHold("box-2"))
	}
	starts, refused := w.box("box-2").door.units.counts()

	// The stale hub's unlabelled fallback: box-1 is held in its last state.
	if code, box := w.request(unlabelled.Host); code != http.StatusServiceUnavailable || box != "box-2" {
		t.Fatalf("unlabelled request through the stale hub: %d via %q", code, box)
	}
	g.open()
	select {
	case a := <-late:
		if a.code != http.StatusServiceUnavailable || a.box != "box-2" {
			t.Fatalf("held request released after the commit: %d via %q", a.code, a.box)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the held request never answered")
	}
	if s, r := w.box("box-2").door.units.counts(); s != starts || r != refused+2 || w.box("box-2").door.units.active() != 0 {
		t.Fatalf("box-2 root: %d starts (was %d), %d refused (was %d)", s, starts, r, refused)
	}

	w.reconcileFor("box-2")
	w.heartbeatFor("box-2", w.at.Add(time.Minute))
	w.heldReport("box-2", sent[0].HoldID, 0)
	w.pass(w.at.Add(time.Minute))
	w.pass(w.at.Add(10 * time.Second))
	w.pass(w.at.Add(time.Minute))
	w.terminated("box-2")
	w.gone("box-2")
	w.box("box-2").stop()
}

// TestManaged2CHoldUnconfirmed (rule 21): two ready boxes; box-2 answers the
// hold path 404, as a box on an older release does. The console sends the
// hold once a minute while it waits; at the 15-minute cap the removal
// stops hold_unconfirmed (C63) with no Find or Terminate call, box-2 still
// active and draining and its root not held, and nothing more is sent.
// With the hold branch back, a re-run keeps the hold id and gets a fresh
// wait (persisted, 15 minutes from the re-run); past the first run's
// deadline the same hold id commits, and the next heartbeat carrying it
// with nothing running drains box-2: one Terminate.
//
// The door and the worker read one clock the test moves forward only
// (useClock): the door stamps the wait from the console's managed clock,
// which the world's wall clock would otherwise not keep in step with its
// passes.
func TestManaged2CHoldUnconfirmed(t *testing.T) {
	w := readyFleet(t, 2)
	w.placeShop()
	shop := w.shopInstance("shop.example.com", "box-2")
	for _, l := range w.labels() {
		w.reconcileFor(l)
	}
	if err := w.hubReload(); err != nil {
		t.Fatal(err)
	}
	var clock obClock
	w.useClock(w.srv, &clock)
	t0 := w.at.Add(time.Minute)
	clock.set(t0)
	w.setNoHoldBranch("box-2", true)
	base := w.cloud.Calls()
	w.heartbeats(t0, w.labels()...)
	if code, body := w.removeBox("box-2"); code != 200 || !strings.Contains(body, `"started"`) {
		t.Fatalf("boxes remove: %d %s", code, body)
	}
	first := w.stored("box-2").Removal
	if first == nil || !first.WaitUntil.Equal(t0.Add(15*time.Minute)) {
		t.Fatalf("the removal's wait: %+v, want until %v", first, t0.Add(15*time.Minute))
	}
	w.reconcileFor("box-2")
	w.reconcileFor("box-1")
	at := func(d time.Duration) time.Time {
		clock.set(t0.Add(d))
		return t0.Add(d)
	}
	for k := 1; k <= 14; k++ {
		now := at(time.Duration(k) * time.Minute)
		w.heartbeats(now, "box-1", "box-2")
		w.pass(now)
		if n := len(w.holds()); n != k {
			t.Fatalf("after %d minutes, %d holds sent", k, n)
		}
		if _, _, removal := w.boxNote("box-2"); removal != "active" {
			t.Fatalf("removal %q after %d minutes", removal, k)
		}
	}
	w.pass(at(15 * time.Minute))
	if state, note, removal := w.boxNote("box-2"); state != "removing" || note != obC63 || removal != "stopped" {
		t.Fatalf("box-2 at the cap: %s %q %s", state, note, removal)
	}
	calls := w.cloud.Calls()
	if calls["Find"] != base["Find"] || calls["Terminate"] != base["Terminate"] {
		t.Fatalf("provider calls %v, before %v", calls, base)
	}
	if row := w.registryBox("box-2"); row.Status != "active" || row.DrainingSince == 0 || w.rootHold("box-2") != "" {
		t.Fatalf("box-2 at the cap: %+v, root hold %q", row, w.rootHold("box-2"))
	}
	w.pass(at(16 * time.Minute))
	if n := len(w.holds()); n != 14 {
		t.Fatalf("%d holds after the cap, want 14", n)
	}

	// The re-run, past the first run's deadline: same hold id, fresh wait.
	w.setNoHoldBranch("box-2", false)
	rerun := at(17 * time.Minute)
	if code, body := w.removeBox("box-2"); code != 200 || !strings.Contains(body, `"started"`) {
		t.Fatalf("boxes remove again: %d %s", code, body)
	}
	again := w.stored("box-2").Removal
	if again == nil || again.HoldID != first.HoldID || again.Stopped != "" || again.DrainStart != first.DrainStart || !again.WaitUntil.Equal(rerun.Add(15*time.Minute)) {
		t.Fatalf("the re-run's removal %+v, the first %+v", again, first)
	}
	w.pass(at(18 * time.Minute))
	sent := w.holds()
	if len(sent) != 15 {
		t.Fatalf("%d holds after the re-run's first pass, want 15", len(sent))
	}
	for _, h := range sent {
		if h.HoldID != first.HoldID || h.Label != "box-2" {
			t.Fatalf("holds sent: %+v", sent)
		}
	}
	if w.rootHold("box-2") != first.HoldID {
		t.Fatalf("box-2 root committed %q, the console sent %q", w.rootHold("box-2"), first.HoldID)
	}
	w.heartbeatFor("box-2", at(19*time.Minute))
	w.heldReport("box-2", first.HoldID, 0)
	w.pass(at(19 * time.Minute))
	w.pass(at(19*time.Minute + 10*time.Second))
	w.pass(at(20*time.Minute + 10*time.Second))
	w.terminated("box-2")
	w.gone("box-2")
	if len(w.holds()) != 15 || w.labelOf(shop.Host) != "box-1" {
		t.Fatalf("%d holds, shop on %s", len(w.holds()), w.labelOf(shop.Host))
	}
	w.box("box-2").stop()
}

// obC53 is C53 with shop's arguments: a placement or box add refused while
// the fleet is being removed.
const obC53 = "fleet shop is being removed. wait until carlos fleets show shop lists only terminated boxes, then try again. nothing changed"

// TestManaged2CFleetRemovePlacementRefused (Review Focus 5): fleets remove
// shop sets the fleet's removal gate and removes both boxes; meanwhile a
// second app, blog, tries to land on the fleet. carlos apps place and
// boxes add are refused C53, with blog's placement column empty and no
// record written, while the removal waits, after both boxes' terminating
// CAS and again after a console restart. A placement only an older
// build's routes carry (a registry route of blog on fleet/shop, outside
// the gate) makes cleanup hold before Find: no Find and no Terminate while
// it is there. Once it is gone the next cleanup terminates both boxes, once
// each, the gate clears, and blog can be placed.
func TestManaged2CFleetRemovePlacementRefused(t *testing.T) {
	w := readyFleet(t, 2)
	if _, err := w.db.CreateAppIn(42, "blog", "member@example.com", time.Now()); err != nil {
		t.Fatal(err)
	}
	// carlos apps place is the account owner's.
	user, device, err := w.db.NewCLIAuth("test-owner", "192.0.2.1", w.now)
	if err == nil {
		err = w.db.ApproveCLIAuth(user, "owner@example.com", w.now)
	}
	var owner string
	if err == nil {
		_, owner, _, err = w.db.PollCLIAuth(device, w.now)
	}
	if err != nil || owner == "" {
		t.Fatalf("owner token: %v", err)
	}
	place := func() (int, string) {
		member := w.token
		w.token = owner
		defer func() { w.token = member }()
		code, body := w.api("POST", "/api/cli/apps/"+obAccount+"/blog/place", `{"target":"fleet/shop"}`)
		return code, string(body)
	}
	refused := func(stage string) {
		t.Helper()
		if code, body := place(); code != http.StatusConflict || !strings.Contains(body, obC53) {
			t.Fatalf("%s: apps place blog: %d %s", stage, code, body)
		}
		if code, body := w.api("POST", "/api/cli/fleets/"+obAccount+"/shop/managed-boxes", fmt.Sprintf(`{"boxes":1,"request_id":%q}`, strings.Repeat("e", 22))); code != http.StatusConflict || !strings.Contains(string(body), obC53) {
			t.Fatalf("%s: boxes add: %d %s", stage, code, body)
		}
		recs, err := w.store.List(w.ctx, provision.RecordsPrefix(obAccount, "blog"))
		if p := w.placementOf("blog"); p != "" || err != nil || len(recs) != 0 {
			t.Fatalf("%s: blog placed %q, records %v %v", stage, p, recs, err)
		}
		if got := w.labels(); len(got) != 2 {
			t.Fatalf("%s: launched %v", stage, got)
		}
	}
	w.heartbeats(w.at, w.labels()...)
	if code, body := w.removeFleet(); code != 200 || !strings.Contains(body, `"started":2`) {
		t.Fatalf("fleets remove: %d %s", code, body)
	}
	refused("waiting for the boxes")
	w.pass(w.at.Add(time.Minute))
	for _, l := range w.labels() {
		w.heartbeatFor(l, w.at.Add(time.Minute))
	}
	w.pass(w.at.Add(time.Minute))
	for _, l := range w.labels() {
		if row := w.stored(l); row.State != "terminating" {
			t.Fatalf("%s after its zero report: %s", l, row.State)
		}
	}
	refused("after the terminating CAS")
	w.restartConsole()
	refused("after a restart")

	var reg *registry.Registry
	// A placement the gate cannot see: an older build's route of blog.
	reg, err = registry.Open(w.regPath)
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	legacy := registry.Route{Host: "blog.example.com", Kind: "instance", App: "blog", Account: obAccount, Region: "fleet/shop"}
	if err = reg.Upsert(legacy); err != nil {
		t.Fatal(err)
	}
	base := w.cloud.Calls()
	w.pass(w.at.Add(10 * time.Second))
	w.pass(w.at.Add(time.Minute))
	if calls := w.cloud.Calls(); calls["Find"] != base["Find"] || calls["Terminate"] != base["Terminate"] {
		t.Fatalf("cleanup with blog's route on the fleet: %v, before %v", calls, base)
	}
	for _, l := range w.labels() {
		if row := w.stored(l); row.State != "terminating" {
			t.Fatalf("%s while blog's route holds cleanup: %s", l, row.State)
		}
	}
	if err = reg.Delete(legacy.Host); err != nil {
		t.Fatal(err)
	}
	w.pass(w.at.Add(time.Hour))
	w.pass(w.at.Add(time.Minute))
	w.terminated("box-1", "box-2")
	for _, l := range w.labels() {
		w.gone(l)
		w.box(l).stop()
	}
	if code, body := place(); code != 200 || w.placementOf("blog") != "fleet/shop" {
		t.Fatalf("apps place blog once the fleet is removed: %d %s", code, body)
	}
}
