package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/release"
)

// failingStore is a store whose Get fails for the keys in fail.
type failingStore struct {
	release.Store
	fail map[string]error
}

func (s failingStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if err, ok := s.fail[key]; ok {
		return nil, "", err
	}
	return s.Store.Get(ctx, key)
}

// fixture is a bucket holding claims and edges files.
type fixture struct {
	t *testing.T
	s release.Store
}

func newFixture(t *testing.T) *fixture {
	return &fixture{t: t, s: release.NewDirStore(t.TempDir())}
}

func (f *fixture) put(key string, body []byte) {
	f.t.Helper()
	if _, err := f.s.Put(context.Background(), key, body, ""); err != nil {
		f.t.Fatal(err)
	}
}

// claim publishes host's claim with paths (nil for a host with no map).
func (f *fixture) claim(host string, paths map[string]string) {
	f.t.Helper()
	body, err := json.Marshal(domains.Claim{Schema: 1, Host: host, Account: "bab", App: "hub", Route: host, Paths: paths})
	if err != nil {
		f.t.Fatal(err)
	}
	f.put(domains.ClaimKey(host), body)
}

// box publishes box's edges file homing hosts.
func (f *fixture) box(box string, n int, hosts ...string) {
	f.t.Helper()
	entries := map[string]any{}
	for _, h := range hosts {
		entries[h] = map[string]any{"role": "home", "account": "bab", "app": "hub"}
	}
	body, err := json.Marshal(map[string]any{"v": 1, "box": box, "eip": fmt.Sprintf("192.0.2.%d", n), "hosts": entries})
	if err != nil {
		f.t.Fatal(err)
	}
	f.put(edgesfile.Key(box), body)
}

func (f *fixture) run(s release.Store) (int, string) {
	f.t.Helper()
	var out bytes.Buffer
	code := run(context.Background(), s, &out)
	return code, out.String()
}

// TestPathMapCheckFindsAllRemoteMap: a map whose every target is homed on
// another box is the case the roll must not meet unannounced. No box derives
// a row for it today (the 09-02 rule), so only the published claim shows it.
func TestPathMapCheckFindsAllRemoteMap(t *testing.T) {
	f := newFixture(t)
	f.claim("hub.example.com", map[string]string{"paulca": "t1.example.com", "bob": "t2.example.com"})
	f.claim("plain.example.com", nil)
	f.box("box-a", 1, "hub.example.com", "plain.example.com")
	f.box("box-b", 2, "t1.example.com", "t2.example.com")
	code, out := f.run(f.s)
	if code != 1 {
		t.Fatalf("exit %d, want 1:\n%s", code, out)
	}
	for _, want := range []string{"hub.example.com (box-a): 2 prefixes, 2 cross-box", "/bob -> t2.example.com (box-b)", "/paulca -> t1.example.com (box-b)", "FAIL"} {
		if !strings.Contains(out, want) {
			t.Fatalf("output lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "plain.example.com") {
		t.Fatalf("a claim with no map is listed:\n%s", out)
	}
}

// TestPathMapCheckSameBoxMapClean: every target on the front's box passes,
// and the map is still listed.
func TestPathMapCheckSameBoxMapClean(t *testing.T) {
	f := newFixture(t)
	f.claim("hub.example.com", map[string]string{"paulca": "t1.example.com", "bob": "t2.example.com"})
	f.box("box-a", 1, "hub.example.com", "t1.example.com", "t2.example.com")
	f.box("box-b", 2, "other.example.com")
	code, out := f.run(f.s)
	if code != 0 {
		t.Fatalf("exit %d, want 0:\n%s", code, out)
	}
	if !strings.Contains(out, "hub.example.com (box-a): 2 prefixes, 0 cross-box") || !strings.Contains(out, "OK") {
		t.Fatalf("output:\n%s", out)
	}
}

// TestPathMapCheckUnknownTargetReported: a target no box homes is not
// known to be on the front's box, so it fails like a cross-box one.
func TestPathMapCheckUnknownTargetReported(t *testing.T) {
	f := newFixture(t)
	f.claim("hub.example.com", map[string]string{"paulca": "t1.example.com", "ghost": "nowhere.example.com"})
	// A front no box homes, pointing at a target no box homes: two
	// unknowns are not one box.
	f.claim("lost.example.com", map[string]string{"x": "gone.example.com"})
	f.box("box-a", 1, "hub.example.com", "t1.example.com")
	code, out := f.run(f.s)
	if code != 1 {
		t.Fatalf("exit %d, want 1:\n%s", code, out)
	}
	for _, want := range []string{
		"hub.example.com (box-a): 2 prefixes, 1 cross-box, e.g. /ghost -> nowhere.example.com (no home)",
		"lost.example.com (no home): 1 prefixes, 1 cross-box, e.g. /x -> gone.example.com (no home)",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("output lacks %q:\n%s", want, out)
		}
	}
}

// TestPathMapCheckFailedClaimReadFails: a claim the bucket would not hand
// over may be a cross-box map, so the verdict fails and names its key.
func TestPathMapCheckFailedClaimReadFails(t *testing.T) {
	f := newFixture(t)
	f.claim("hub.example.com", map[string]string{"paulca": "t1.example.com"})
	f.claim("broken.example.com", map[string]string{"x": "t9.example.com"})
	f.box("box-a", 1, "hub.example.com", "t1.example.com")
	s := failingStore{Store: f.s, fail: map[string]error{domains.ClaimKey("broken.example.com"): errors.New("access denied")}}
	code, out := f.run(s)
	if code != 1 {
		t.Fatalf("exit %d, want 1:\n%s", code, out)
	}
	if !strings.Contains(out, "domains/broken.example.com.json") || !strings.Contains(out, "access denied") {
		t.Fatalf("output does not name the unreadable claim:\n%s", out)
	}
	if !strings.Contains(out, "hub.example.com (box-a): 1 prefixes, 0 cross-box") {
		t.Fatalf("the readable claims are not reported:\n%s", out)
	}
}

// TestPathMapCheckMalformedClaimFails: unparseable bytes and a schema this
// binary does not understand both fail closed, each named.
func TestPathMapCheckMalformedClaimFails(t *testing.T) {
	f := newFixture(t)
	f.claim("hub.example.com", map[string]string{"paulca": "t1.example.com"})
	f.put(domains.ClaimKey("garbled.example.com"), []byte("{not json"))
	f.put(domains.ClaimKey("future.example.com"), []byte(`{"schema":9,"host":"future.example.com"}`))
	f.box("box-a", 1, "hub.example.com", "t1.example.com")
	code, out := f.run(f.s)
	if code != 1 {
		t.Fatalf("exit %d, want 1:\n%s", code, out)
	}
	for _, key := range []string{"domains/garbled.example.com.json", "domains/future.example.com.json"} {
		if !strings.Contains(out, key) {
			t.Fatalf("output does not name %s:\n%s", key, out)
		}
	}
}

// TestPathMapCheckBadEdgesFileFails: homes come from every edges file, so
// one that cannot be read or parsed fails the verdict too, named.
func TestPathMapCheckBadEdgesFileFails(t *testing.T) {
	f := newFixture(t)
	f.claim("hub.example.com", map[string]string{"paulca": "t1.example.com"})
	f.box("box-a", 1, "hub.example.com", "t1.example.com")
	f.put(edgesfile.Key("box-b"), []byte(`{"box":"box-b"}`))
	f.box("box-c", 3, "t2.example.com")
	s := failingStore{Store: f.s, fail: map[string]error{edgesfile.Key("box-c"): errors.New("slow down")}}
	code, out := f.run(s)
	if code != 1 {
		t.Fatalf("exit %d, want 1:\n%s", code, out)
	}
	for _, key := range []string{edgesfile.Key("box-b"), edgesfile.Key("box-c")} {
		if !strings.Contains(out, key) {
			t.Fatalf("output does not name %s:\n%s", key, out)
		}
	}
}

// listFailStore fails every listing.
type listFailStore struct{ release.Store }

func (listFailStore) List(context.Context, string) ([]string, error) {
	return nil, errors.New("list refused")
}

// TestPathMapCheckListingErrorFails: no inventory, no verdict.
func TestPathMapCheckListingErrorFails(t *testing.T) {
	f := newFixture(t)
	code, out := f.run(listFailStore{f.s})
	if code != 1 || !strings.Contains(out, "list refused") {
		t.Fatalf("exit %d, want 1 naming the listing error:\n%s", code, out)
	}
}

// TestPathMapCheckFrontOnTwoBoxesTargetOnOne: a front two boxes serve (a
// region HA pair, a static, a public address route) with its target on only
// one of them. After the roll the other box hops, so it is cross-box,
// whichever box an election would pick.
func TestPathMapCheckFrontOnTwoBoxesTargetOnOne(t *testing.T) {
	f := newFixture(t)
	f.claim("hub.example.com", map[string]string{"paulca": "t1.example.com"})
	f.box("box-a", 1, "hub.example.com", "t1.example.com")
	f.box("box-b", 2, "hub.example.com")
	code, out := f.run(f.s)
	if code != 1 {
		t.Fatalf("exit %d, want 1:\n%s", code, out)
	}
	if !strings.Contains(out, "hub.example.com (box-a, box-b): 1 prefixes, 1 cross-box, e.g. /paulca -> t1.example.com (box-a)") {
		t.Fatalf("output:\n%s", out)
	}
}

// TestPathMapCheckEveryBoxServesBoth: a front and a target every box
// serves (two statics) are local wherever the front is served.
func TestPathMapCheckEveryBoxServesBoth(t *testing.T) {
	f := newFixture(t)
	f.claim("hub.example.com", map[string]string{"paulca": "t1.example.com"})
	f.box("box-a", 1, "hub.example.com", "t1.example.com")
	f.box("box-b", 2, "hub.example.com", "t1.example.com")
	f.box("box-c", 3, "hub.example.com", "t1.example.com")
	code, out := f.run(f.s)
	if code != 0 || !strings.Contains(out, "hub.example.com (box-a, box-b, box-c): 1 prefixes, 0 cross-box") {
		t.Fatalf("exit %d, want 0:\n%s", code, out)
	}
}

// TestPathMapCheckTargetOnSuperset: a box that serves the target but not
// the front never sees the front's traffic, so it changes nothing.
func TestPathMapCheckTargetOnSuperset(t *testing.T) {
	f := newFixture(t)
	f.claim("hub.example.com", map[string]string{"paulca": "t1.example.com"})
	f.box("box-a", 1, "hub.example.com", "t1.example.com")
	f.box("box-b", 2, "t1.example.com")
	code, out := f.run(f.s)
	if code != 0 || !strings.Contains(out, "hub.example.com (box-a): 1 prefixes, 0 cross-box") {
		t.Fatalf("exit %d, want 0:\n%s", code, out)
	}
}
