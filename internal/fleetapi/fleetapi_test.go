package fleetapi_test

// Round-trip tests against the REAL store door (internal/edge/storedoor.go,
// Task 2) over a real net.Listener + release.DirStore — no hand-rolled fake
// speaks for the wire here. The door is reached by wiring a full edge.Edge
// the same way production does (registry fleet/box rows, EnableStatic,
// EnableTunnels, Reload) and pointing the hub's reserved hostname at the
// listener's own address, so an ordinary HTTP client naturally sends the
// Host header the door's routing (edge.go: r.Host == hub.Host(), port
// stripped) requires — no Host-header override needed, the same shape a real
// box dialing CARLOS_TUNNEL_URL would produce.

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/apppolicy"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/edgerules"
	"github.com/carlosframework/platform/internal/fleetapi"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

const (
	// A valid account (release.ValidAccount): the policy tests sign for it.
	testSqid  = "abc"
	testFleet = "pi"
	testLabel = "box-a"
	testToken = "box-a-bearer-token-abc123"
)

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// testDoor wires a real edge.Edge with the store door armed, over a plain
// net.Listener whose bound IP becomes the hub's reserved hostname — the
// production shape (EnableStatic + EnableTunnels + Reload), minus TLS, which
// the door itself has no opinion about (edge.go terminates that separately).
type testDoor struct {
	base  string
	store *release.DirStore
}

func newTestDoor(t *testing.T) testDoor {
	t.Helper()
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatalf("registry.Open: %v", err)
	}
	if err := reg.UpsertFleet(registry.Fleet{Name: testFleet, Account: testSqid, Bucket: "pi-data"}); err != nil {
		t.Fatalf("UpsertFleet: %v", err)
	}
	if err := reg.AddFleetBox(registry.FleetBox{
		Fleet: testFleet, Label: testLabel, TokenHash: sha256Hex(testToken), Status: "active",
	}); err != nil {
		t.Fatalf("AddFleetBox: %v", err)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { ln.Close() })
	host := ln.Addr().(*net.TCPAddr).IP.String() // "127.0.0.1" — edge.go strips the port before comparing

	e, err := edge.New(reg, nil)
	if err != nil {
		t.Fatalf("edge.New: %v", err)
	}
	dirStore := release.NewDirStore(t.TempDir())
	e.EnableStatic(dirStore, nil, filepath.Join(t.TempDir(), "cache"))
	e.EnableTunnels(edge.NewTunnelHub(host, nil))
	if err := e.Reload(); err != nil {
		t.Fatalf("Reload: %v", err)
	}

	srv := &http.Server{Handler: e}
	go srv.Serve(ln) //nolint:errcheck
	t.Cleanup(func() { srv.Close() })

	return testDoor{base: "http://" + ln.Addr().String(), store: dirStore}
}

func (d testDoor) client(t *testing.T, name, token string) release.Store {
	t.Helper()
	s, err := fleetapi.New(d.base, name, token)
	if err != nil {
		t.Fatalf("fleetapi.New: %v", err)
	}
	return s
}

func (d testDoor) box(t *testing.T) release.Store {
	return d.client(t, testFleet+"/"+testLabel, testToken)
}

func seed(t *testing.T, s *release.DirStore, key, body string) string {
	t.Helper()
	etag, err := s.Put(context.Background(), key, []byte(body), "")
	if err != nil {
		t.Fatalf("seed %s: %v", key, err)
	}
	return etag
}

// ---- New() argument validation --------------------------------------------

func TestNewRefusesEmptyArgs(t *testing.T) {
	cases := []struct{ base, name, token string }{
		{"", "pi/box-a", "tok"},
		{"https://tunnel.example.com", "", "tok"},
		{"https://tunnel.example.com", "pi/box-a", ""},
		{"not-a-url", "pi/box-a", "tok"},
	}
	for _, c := range cases {
		if s, err := fleetapi.New(c.base, c.name, c.token); err == nil {
			t.Errorf("New(%q, %q, %q) = %v, nil; want an error", c.base, c.name, c.token, s)
		}
	}
}

// ---- Get / Put CAS round trip ----------------------------------------------

func TestGetPutCASRoundTrip(t *testing.T) {
	d := newTestDoor(t)
	s := d.box(t)
	ctx := context.Background()
	key := "fleets/" + testFleet + "/status/boxes/" + testLabel + ".json"

	// Create-only (ifMatch == "" -> If-None-Match: *).
	etag1, err := s.Put(ctx, key, []byte(`{"n":1}`), "")
	if err != nil {
		t.Fatalf("create-only Put: %v", err)
	}
	if etag1 == "" {
		t.Fatal("create-only Put returned no etag")
	}

	// Round-trip Get.
	body, gotEtag, err := s.Get(ctx, key)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if string(body) != `{"n":1}` {
		t.Errorf("body = %q, want the stored object", body)
	}
	if gotEtag != etag1 {
		t.Errorf("etag = %q, want %q (etags are opaque, passed through unmodified)", gotEtag, etag1)
	}

	// Create-only again over an existing object: CAS conflict.
	if _, err := s.Put(ctx, key, []byte("again"), ""); !errors.Is(err, release.ErrCASConflict) {
		t.Errorf("create-only Put over existing object: err = %v, want release.ErrCASConflict", err)
	}

	// Replace with a stale etag: CAS conflict.
	if _, err := s.Put(ctx, key, []byte("stale"), "0000000000000000000000000000000000000000000000000000000000000000"); !errors.Is(err, release.ErrCASConflict) {
		t.Errorf("replace with stale etag: err = %v, want release.ErrCASConflict", err)
	}

	// Replace with the fresh etag: succeeds, new etag differs.
	etag2, err := s.Put(ctx, key, []byte(`{"n":2}`), gotEtag)
	if err != nil {
		t.Fatalf("replace Put: %v", err)
	}
	if etag2 == "" || etag2 == etag1 {
		t.Errorf("replace etag = %q, want a new etag (was %q)", etag2, etag1)
	}
	body, _, err = s.Get(ctx, key)
	if err != nil || string(body) != `{"n":2}` {
		t.Fatalf("stored body = %q, %v; want {\"n\":2}", body, err)
	}
}

// ---- Get missing --------------------------------------------------------

func TestGetMissingIsNotExist(t *testing.T) {
	d := newTestDoor(t)
	s := d.box(t)
	_, _, err := s.Get(context.Background(), "fleets/"+testFleet+"/status/boxes/nosuchbox.json")
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Get missing in-scope key: err = %v, want errors.Is(err, os.ErrNotExist)", err)
	}
}

// ---- List / ListDirs ------------------------------------------------------

func TestListAndListDirsRoundTrip(t *testing.T) {
	d := newTestDoor(t)
	seed(t, d.store, "apps/"+testSqid+"/web/channels/stable.json", "{}")
	seed(t, d.store, "apps/"+testSqid+"/web/releases/v1/manifest.json", "{}")
	seed(t, d.store, "apps/zz99/web/channels/stable.json", "someone else's")
	s := d.box(t)
	ctx := context.Background()

	keys, err := s.List(ctx, "apps/")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	want := []string{"apps/" + testSqid + "/web/channels/stable.json", "apps/" + testSqid + "/web/releases/v1/manifest.json"}
	if !equalUnordered(keys, want) {
		t.Errorf("List(apps/) = %v, want %v (own account only)", keys, want)
	}

	dirs, err := s.ListDirs(ctx, "apps/")
	if err != nil {
		t.Fatalf("ListDirs: %v", err)
	}
	if !equalUnordered(dirs, []string{"apps/" + testSqid + "/web/"}) {
		t.Errorf("ListDirs(apps/) = %v, want [apps/%s/web/]", dirs, testSqid)
	}

	// An empty listing is [] on the wire, never null, and this client must
	// decode that into a zero-length (possibly nil) slice a caller can range
	// over without a nil check.
	empty, err := s.List(ctx, "apps/"+testSqid+"/web/nosuchapp/")
	if err != nil {
		t.Fatalf("List (empty): %v", err)
	}
	if len(empty) != 0 {
		t.Errorf("List of an empty prefix = %v, want empty", empty)
	}

	// The door 404s a root listing (aclListScope refuses prefix == "") —
	// this client does not special-case it, so List("") surfaces as a plain
	// error, not success and not the not-found mapping Get uses.
	if _, err := s.List(ctx, ""); err == nil {
		t.Error("List(\"\") = nil error, want the door's refusal to surface")
	} else if errors.Is(err, os.ErrNotExist) {
		t.Errorf("List(\"\") = %v; List has no not-found mapping (only Get does)", err)
	}
}

func equalUnordered(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	seen := map[string]int{}
	for _, g := range got {
		seen[g]++
	}
	for _, w := range want {
		if seen[w] == 0 {
			return false
		}
		seen[w]--
	}
	return true
}

// ---- Delete -----------------------------------------------------------

func TestDeleteIsIdempotent(t *testing.T) {
	d := newTestDoor(t)
	key := "fleets/" + testFleet + "/metrics/boxes/" + testLabel + "/raw/1699.json"
	seed(t, d.store, key, "{}")
	s := d.box(t)
	ctx := context.Background()

	for i := 0; i < 2; i++ {
		if err := s.Delete(ctx, key); err != nil {
			t.Fatalf("Delete (attempt %d): %v", i+1, err)
		}
	}
	if _, _, err := s.Get(ctx, key); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Get after Delete: err = %v, want os.ErrNotExist", err)
	}
}

// TestDeleteWithWrongCredentialErrors pins C1: a 404 on DELETE is only ever
// a refusal (the door answers 204 for every in-scope key, present or
// absent — that's where Delete's idempotency lives). A mis-credentialled
// client must see an error, not silent "success" for a delete that never
// happened.
func TestDeleteWithWrongCredentialErrors(t *testing.T) {
	d := newTestDoor(t)
	key := "fleets/" + testFleet + "/status/boxes/" + testLabel + ".json"
	seed(t, d.store, key, "{}")

	wrongToken := d.client(t, testFleet+"/"+testLabel, "not-the-real-token")
	if err := wrongToken.Delete(context.Background(), key); err == nil {
		t.Fatal("Delete with wrong token = nil error, want an error (the key must still exist)")
	}
	if _, _, err := d.box(t).Get(context.Background(), key); err != nil {
		t.Fatalf("the refused Delete removed the object anyway: %v", err)
	}

	otherAccountKey := "apps/zz99/web/channels/stable.json"
	seed(t, d.store, otherAccountKey, "someone else's")
	if err := d.box(t).Delete(context.Background(), otherAccountKey); err == nil {
		t.Fatal("Delete of another tenant's key = nil error, want an error")
	}
	if _, _, err := d.store.Get(context.Background(), otherAccountKey); err != nil {
		t.Fatalf("the refused Delete removed another tenant's object anyway: %v", err)
	}
}

// ---- Auth failure is opaque, matching the door -----------------------

// TestAuthFailureSurfacesAsNotFound pins the door's central opacity
// invariant on the client side: a bad token answers 404, indistinguishable
// from a missing key, so this client's Get must map it the same way — never
// a distinct "auth failed" error a caller could branch on to learn it has a
// bad credential versus a bad key.
func TestAuthFailureSurfacesAsNotFound(t *testing.T) {
	d := newTestDoor(t)
	key := "fleets/" + testFleet + "/status/boxes/" + testLabel + ".json"
	seed(t, d.store, key, "{}")

	wrongToken := d.client(t, testFleet+"/"+testLabel, "not-the-real-token")
	if _, _, err := wrongToken.Get(context.Background(), key); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Get with wrong token: err = %v, want os.ErrNotExist (opaque, like a missing key)", err)
	}

	unknownFleet := d.client(t, "nosuch/box", testToken)
	if _, _, err := unknownFleet.Get(context.Background(), key); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Get from an unregistered fleet: err = %v, want os.ErrNotExist", err)
	}
}

// ---- token never leaks into an error string ----------------------------

// TestTokenNeverInErrorStrings exercises every failure path this client can
// produce against a live door and checks none of them echo the bearer
// token — the credential itself, not just its hash — into the returned
// error's text.
func TestTokenNeverInErrorStrings(t *testing.T) {
	d := newTestDoor(t)
	key := "fleets/" + testFleet + "/status/boxes/" + testLabel + ".json"
	seed(t, d.store, key, "{}")
	ctx := context.Background()

	wrongToken := d.client(t, testFleet+"/"+testLabel, "not-the-real-token")
	_, _, getErr := wrongToken.Get(ctx, key)

	s := d.box(t)
	_, putErr := s.Put(ctx, key, []byte("x"), "") // CAS conflict: already exists
	_, _, missingErr := s.Get(ctx, "fleets/"+testFleet+"/status/boxes/nosuchbox.json")
	_, listErr := s.List(ctx, "")

	for name, err := range map[string]error{
		"wrong-token get":  getErr,
		"cas conflict put": putErr,
		"missing get":      missingErr,
		"refused list":     listErr,
	} {
		if err == nil {
			t.Errorf("%s: no error to check (expected one)", name)
			continue
		}
		if strings.Contains(err.Error(), testToken) {
			t.Errorf("%s: error %q contains the bearer token", name, err.Error())
		}
		if strings.Contains(err.Error(), "not-the-real-token") {
			t.Errorf("%s: error %q contains the wrong-token value", name, err.Error())
		}
	}
}

// ---- Open (streaming reads) ------------------------------------------------

func TestOpenStreamsThroughTheDoor(t *testing.T) {
	d := newTestDoor(t)
	body := bytes.Repeat([]byte("x"), 1<<20)
	seed(t, d.store, "bootstrap/carlos", string(body))
	c := d.box(t)
	op, ok := c.(release.Opener)
	if !ok {
		t.Fatal("fleetapi store is not an Opener")
	}
	rc, _, err := op.Open(context.Background(), "bootstrap/carlos")
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	got, _ := io.ReadAll(rc)
	if !bytes.Equal(got, body) {
		t.Fatalf("read %d bytes, want %d", len(got), len(body))
	}
	if _, _, err := op.Open(context.Background(), "bootstrap/nothing"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing: %v", err)
	}
}

// ---- the app policy: refusal is not absence (#328) -------------------------

// seedPolicy signs a policy for sqid/app and writes it straight into the
// backing store, as the console would. It returns the stored ETag.
func seedPolicy(t *testing.T, s *release.DirStore, priv ed25519.PrivateKey, sqid, app string, now time.Time) string {
	t.Helper()
	etag, err := apppolicy.PutIfMatchETag(context.Background(), s, priv, apppolicy.Policy{
		V: 1, Account: sqid, App: app, Revision: 1, SignedAt: now,
		EgressAllow: []string{"10.0.5.20"}, DefaultSize: "large",
	}, "")
	if err != nil {
		t.Fatalf("seed policy %s/%s: %v", sqid, app, err)
	}
	return etag
}

func TestPolicyThroughTheDoor(t *testing.T) {
	ctx := context.Background()
	d := newTestDoor(t)
	box := d.box(t)
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()

	if p, _, err := apppolicy.Get(ctx, box, pub, testSqid, "web", now); p != nil || !errors.Is(err, os.ErrNotExist) || errors.Is(err, release.ErrRefused) {
		t.Fatalf("own absent policy: %v, %v; want os.ErrNotExist", p, err)
	}

	etag := seedPolicy(t, d.store, priv, testSqid, "web", now)
	p, gotETag, err := apppolicy.Get(ctx, box, pub, testSqid, "web", now)
	if err != nil || p == nil || gotETag != etag {
		t.Fatalf("own policy: %v, %q, %v; want the policy at etag %q", p, gotETag, err, etag)
	}
	if p.Account != testSqid || p.App != "web" || p.DefaultSize != "large" || len(p.EgressAllow) != 1 || p.EgressAllow[0] != "10.0.5.20" {
		t.Errorf("own policy = %+v", *p)
	}

	seedPolicy(t, d.store, priv, "zzz", "web", now)
	for _, sqid := range []string{"zzz", "bab"} { // seeded, and absent
		if _, _, err := apppolicy.Get(ctx, box, pub, sqid, "web", now); !errors.Is(err, release.ErrRefused) || errors.Is(err, os.ErrNotExist) {
			t.Errorf("another account's policy (%s): %v; want ErrRefused, not os.ErrNotExist", sqid, err)
		}
	}

	key := release.AppPolicyKey(testSqid, "web")
	before, _, err := d.store.Get(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := box.Put(ctx, key, []byte("{}"), etag); err == nil {
		t.Error("Put of the own policy through the door succeeded")
	}
	if _, err := box.Put(ctx, release.AppPolicyKey(testSqid, "api"), []byte("{}"), ""); err == nil {
		t.Error("create of an own policy through the door succeeded")
	}
	if err := box.Delete(ctx, key); err == nil {
		t.Error("Delete of the own policy through the door succeeded")
	}
	after, afterETag, err := d.store.Get(ctx, key)
	if err != nil || !bytes.Equal(after, before) || afterETag != etag {
		t.Errorf("the seeded policy changed: %v, etag %q (want %q)", err, afterETag, etag)
	}
	if _, _, err := d.store.Get(ctx, release.AppPolicyKey(testSqid, "api")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a policy was created through the door: %v", err)
	}
}

// TestPolicyRefusalFromAnOldDoorIsNotAbsence: an edge that predates the
// grant answers a policy read with its bare 404. That is a refusal, and a
// box that read it as "no policy" would drop the operator's allow and sizes.
func TestPolicyRefusalFromAnOldDoorIsNotAbsence(t *testing.T) {
	ctx := context.Background()
	old := httptest.NewServer(http.HandlerFunc(http.NotFound))
	t.Cleanup(old.Close)
	s, err := fleetapi.New(old.URL, testFleet+"/"+testLabel, testToken)
	if err != nil {
		t.Fatal(err)
	}
	policyKey := release.AppPolicyKey(testSqid, "web")

	if _, _, err := s.Get(ctx, policyKey); !errors.Is(err, release.ErrRefused) || errors.Is(err, os.ErrNotExist) {
		t.Errorf("Get %s: %v; want ErrRefused, not os.ErrNotExist", policyKey, err)
	}
	if _, _, err := s.Get(ctx, "apps/"+testSqid+"/web/x.json"); !errors.Is(err, os.ErrNotExist) || errors.Is(err, release.ErrRefused) {
		t.Errorf("Get of an app key: %v; want os.ErrNotExist as before", err)
	}
	op := s.(release.Opener)
	if _, _, err := op.Open(ctx, policyKey); !errors.Is(err, release.ErrRefused) || errors.Is(err, os.ErrNotExist) {
		t.Errorf("Open %s: %v; want ErrRefused, not os.ErrNotExist", policyKey, err)
	}
	if _, _, err := op.Open(ctx, "apps/"+testSqid+"/web/x.json"); !errors.Is(err, os.ErrNotExist) || errors.Is(err, release.ErrRefused) {
		t.Errorf("Open of an app key: %v; want os.ErrNotExist as before", err)
	}
	l, ok := s.(release.ETagLister)
	if !ok {
		t.Fatal("fleetapi store is not an ETagLister")
	}
	if got, err := l.ListETags(ctx, apppolicy.Prefix); !errors.Is(err, release.ErrRefused) || got != nil {
		t.Errorf("ListETags from an old door: %v, %v; want ErrRefused", got, err)
	}
	if _, err := apppolicy.ListETags(ctx, s); !errors.Is(err, release.ErrRefused) || errors.Is(err, errors.ErrUnsupported) {
		t.Errorf("apppolicy.ListETags from an old door: %v; want ErrRefused", err)
	}
}

// TestEdgeRulesThroughTheDoor: the box's own edge-rules object reads through
// the door, and a missing one is a confirmed absence, which is what lets the
// host pass clear an app's rules (#1689 spec §3, B2). Another account's key
// is a refusal, never an absence.
func TestEdgeRulesThroughTheDoor(t *testing.T) {
	ctx := context.Background()
	d := newTestDoor(t)
	box := d.box(t)
	op := box.(release.Opener)
	own := edgerules.Key(testSqid, "web")

	if _, _, err := box.Get(ctx, own); !errors.Is(err, os.ErrNotExist) || errors.Is(err, release.ErrRefused) {
		t.Fatalf("Get own absent edge rules: %v; want os.ErrNotExist", err)
	}
	if _, _, err := op.Open(ctx, own); !errors.Is(err, os.ErrNotExist) || errors.Is(err, release.ErrRefused) {
		t.Fatalf("Open own absent edge rules: %v; want os.ErrNotExist", err)
	}

	const body = `{"schema":1,"headers":["X-Admin-Token"],"paths":["/admin"]}`
	seed(t, d.store, own, body)
	got, _, err := box.Get(ctx, own)
	if err != nil || string(got) != body {
		t.Fatalf("Get own edge rules: %q, %v; want %q", got, err, body)
	}
	rc, _, err := op.Open(ctx, own)
	if err != nil {
		t.Fatalf("Open own edge rules: %v", err)
	}
	streamed, err := io.ReadAll(rc)
	rc.Close()
	if err != nil || string(streamed) != body {
		t.Fatalf("Open own edge rules: %q, %v; want %q", streamed, err, body)
	}

	seed(t, d.store, edgerules.Key("zzz", "web"), body)
	for _, key := range []string{edgerules.Key("zzz", "web"), edgerules.Key("bab", "web")} { // seeded, and absent
		if _, _, err := box.Get(ctx, key); !errors.Is(err, release.ErrRefused) || errors.Is(err, os.ErrNotExist) {
			t.Errorf("Get another account's edge rules (%s): %v; want ErrRefused", key, err)
		}
	}
}

// TestEdgeRulesRefusalFromAnOldDoorIsNotAbsence: an edge that predates the
// mark answers a missing edge-rules key with its bare 404. That is a
// refusal, and a box that read it as "no rules" would clear the app's rules.
func TestEdgeRulesRefusalFromAnOldDoorIsNotAbsence(t *testing.T) {
	ctx := context.Background()
	old := httptest.NewServer(http.HandlerFunc(http.NotFound))
	t.Cleanup(old.Close)
	s, err := fleetapi.New(old.URL, testFleet+"/"+testLabel, testToken)
	if err != nil {
		t.Fatal(err)
	}
	key := edgerules.Key(testSqid, "web")
	op := s.(release.Opener)

	if _, _, err := s.Get(ctx, key); !errors.Is(err, release.ErrRefused) || errors.Is(err, os.ErrNotExist) {
		t.Errorf("Get %s: %v; want ErrRefused, not os.ErrNotExist", key, err)
	}
	if _, _, err := op.Open(ctx, key); !errors.Is(err, release.ErrRefused) || errors.Is(err, os.ErrNotExist) {
		t.Errorf("Open %s: %v; want ErrRefused, not os.ErrNotExist", key, err)
	}
	for _, other := range []string{"apps/" + testSqid + "/web/other.json", "apps/" + testSqid + "/web/sub/edge-rules.json"} {
		if _, _, err := s.Get(ctx, other); !errors.Is(err, os.ErrNotExist) || errors.Is(err, release.ErrRefused) {
			t.Errorf("Get %s: %v; want os.ErrNotExist as before", other, err)
		}
	}
}

// doorMarks is the capability the host asks a store about (internal/host
// edgerules_pass.go): whether its door has said it marks edge-rules
// absence.
type doorMarks interface{ StoreMarksEdgeRules() bool }

// TestStoreLearnsTheDoorMarksEdgeRules: the client records the door's
// Carlos-Store-Marks capability from any 2xx object answer (Get, Open, Put),
// never from a 404, and an old door that never sends it leaves the client
// not knowing (#1689, Astra R1 P1-7). The host reads an unmarked edge-rules
// 404 as an old hub's only while this is false.
func TestStoreLearnsTheDoorMarksEdgeRules(t *testing.T) {
	ctx := context.Background()
	d := newTestDoor(t)
	seed(t, d.store, edgerules.Key(testSqid, "web"), `{"schema":1}`)
	seed(t, d.store, edgerules.Key("zzz", "web"), `{"schema":1}`)

	marks := func(s release.Store) bool {
		m, ok := s.(doorMarks)
		if !ok {
			t.Fatal("the fleet store does not report the door's marks")
		}
		return m.StoreMarksEdgeRules()
	}
	box := d.box(t)
	if marks(box) {
		t.Fatal("a fresh client reports marks it has not seen")
	}
	_, _, _ = box.Get(ctx, edgerules.Key("zzz", "web"))       // refused
	_, _, _ = box.Get(ctx, edgerules.Key(testSqid, "absent")) // marked absent
	if marks(box) {
		t.Fatal("a 404 taught the client the door's marks")
	}
	if _, _, err := box.Get(ctx, edgerules.Key(testSqid, "web")); err != nil {
		t.Fatal(err)
	}
	if !marks(box) {
		t.Fatal("a 200 Get did not teach the client the door's marks")
	}

	opened := d.box(t)
	rc, _, err := opened.(release.Opener).Open(ctx, edgerules.Key(testSqid, "web"))
	if err != nil {
		t.Fatal(err)
	}
	rc.Close()
	if !marks(opened) {
		t.Fatal("a 200 Open did not teach the client the door's marks")
	}

	put := d.box(t)
	if _, err := put.Put(ctx, "fleets/"+testFleet+"/status/boxes/"+testLabel+".json", []byte("{}"), ""); err != nil {
		t.Fatal(err)
	}
	if !marks(put) {
		t.Fatal("a 200 Put did not teach the client the door's marks")
	}

	// An old door answers 200 without the header: still unknown.
	old := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("{}")) }))
	t.Cleanup(old.Close)
	s, err := fleetapi.New(old.URL, testFleet+"/"+testLabel, testToken)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Get(ctx, edgerules.Key(testSqid, "web")); err != nil {
		t.Fatal(err)
	}
	if marks(s) {
		t.Fatal("an old door's 200 taught the client marks it never sent")
	}
}

// TestPolicyOpenThroughTheDoor: Open maps the door's answers as Get does.
func TestPolicyOpenThroughTheDoor(t *testing.T) {
	ctx := context.Background()
	d := newTestDoor(t)
	op := d.box(t).(release.Opener)
	if _, _, err := op.Open(ctx, release.AppPolicyKey(testSqid, "web")); !errors.Is(err, os.ErrNotExist) || errors.Is(err, release.ErrRefused) {
		t.Errorf("Open own absent policy: %v; want os.ErrNotExist", err)
	}
	if _, _, err := op.Open(ctx, release.AppPolicyKey("zzz", "web")); !errors.Is(err, release.ErrRefused) || errors.Is(err, os.ErrNotExist) {
		t.Errorf("Open another account's policy: %v; want ErrRefused", err)
	}
}

func TestPolicyETagsThroughTheDoor(t *testing.T) {
	ctx := context.Background()
	d := newTestDoor(t)
	box := d.box(t)
	if _, ok := box.(release.ETagLister); !ok {
		t.Fatal("fleetapi store is not an ETagLister: apppolicy.ListETags would take no listing at all")
	}
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()

	empty, err := apppolicy.ListETags(ctx, box)
	if err != nil || len(empty) != 0 {
		t.Fatalf("ListETags with nothing written = %v, %v; want empty", empty, err)
	}

	seedPolicy(t, d.store, priv, testSqid, "web", now)
	seedPolicy(t, d.store, priv, testSqid, "api", now)
	seedPolicy(t, d.store, priv, "zzz", "web", now)

	got, err := apppolicy.ListETags(ctx, box)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{}
	for _, app := range []string{"web", "api"} {
		_, etag, err := apppolicy.Get(ctx, box, pub, testSqid, app, now)
		if err != nil || etag == "" {
			t.Fatalf("Get %s: %q, %v", app, etag, err)
		}
		want[testSqid+"/"+app] = etag
	}
	if !maps.Equal(got, want) {
		t.Errorf("ListETags through the door = %v, want %v", got, want)
	}

	// A prefix outside the own account's policies is refused, not empty.
	l := box.(release.ETagLister)
	for _, prefix := range []string{"control/app-policy/zzz/", "apps/" + testSqid + "/", "control/"} {
		if got, err := l.ListETags(ctx, prefix); !errors.Is(err, release.ErrRefused) {
			t.Errorf("ListETags(%q) = %v, %v; want ErrRefused", prefix, got, err)
		}
	}
}

// The door's ListDirs("apps/") is the box's own account's app directories
// (storedoor.go, aclListScope), and the client says so, so record readers
// walk the account per app instead of listing its logs (#1682). It is not
// the bucket's shape, and must never claim it.
func TestStoreDeclaresTheDoorsListDirsShape(t *testing.T) {
	s, err := fleetapi.New("https://tunnel.example.com", "pi/box-a", "tok")
	if err != nil {
		t.Fatal(err)
	}
	if !release.HasAccountListDirs(s) {
		t.Error("the door client does not declare the account-scoped ListDirs shape")
	}
	if release.HasBucketListDirs(s) {
		t.Error("the door client claims the bucket's ListDirs shape")
	}
}
