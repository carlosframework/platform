package edgesfile

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/release"
)

// TestReaderDialIsTheReadersOwn: where a reader dials a box depends on the
// reader. An edge on the box's own region network with region HA on dials
// a valid private address; the same edge with region HA off, an edge in
// another region, and an edge without its own file dial the public
// address, which may be nothing.
func TestReaderDialIsTheReadersOwn(t *testing.T) {
	ie := DialPoint{Region: "eu-west-1", Placement: "ie", PrivateCIDR: "10.0.0.0/16"}
	inRegion := Reader{Self: ie, SelfKnown: true, PrivateDial: true}
	cases := []struct {
		name               string
		f                  DialPoint
		inRegion, elsewise string
	}{
		{"a public address", DialPoint{EIP: "192.0.2.1"}, "192.0.2.1", "192.0.2.1"},
		{"both, in the region", DialPoint{EIP: "192.0.2.1", PrivateIP: "10.0.1.2", Region: "eu-west-1", Placement: "ie"}, "10.0.1.2", "192.0.2.1"},
		{"a private address alone", DialPoint{PrivateIP: "10.0.1.2", Region: "eu-west-1", Placement: "ie"}, "10.0.1.2", ""},
		{"another placement", DialPoint{PrivateIP: "10.0.1.2", Region: "eu-west-1", Placement: "fleet/shop"}, "", ""},
		{"the metadata range", DialPoint{PrivateIP: "169.254.169.254", Region: "eu-west-1", Placement: "ie"}, "", ""},
		{"outside the reader's network", DialPoint{PrivateIP: "10.9.1.2", Region: "eu-west-1", Placement: "ie"}, "", ""},
		{"neither", DialPoint{Region: "eu-west-1", Placement: "ie"}, "", ""},
	}
	others := map[string]Reader{
		"region HA off":  {Self: ie, SelfKnown: true},
		"another region": {Self: DialPoint{Region: "us-east-1", Placement: "us", PrivateCIDR: "10.0.0.0/16"}, SelfKnown: true, PrivateDial: true},
		"no own file":    {Self: ie, PrivateDial: true},
		"the zero value": {},
	}
	for _, c := range cases {
		if got := inRegion.Dial(c.f); got != c.inRegion {
			t.Errorf("%s: in-region reader dials %q, want %q", c.name, got, c.inRegion)
		}
		for name, r := range others {
			if got := r.Dial(c.f); got != c.elsewise {
				t.Errorf("%s: %s reader dials %q, want %q", c.name, name, got, c.elsewise)
			}
		}
	}
}

// TestReadersAreThePublicOneAndOnePerNetwork: the public-only reader, then
// one region HA reader per region network the files publish.
func TestReadersAreThePublicOneAndOnePerNetwork(t *testing.T) {
	files := []PlacementView{
		{Box: "a", EIP: "192.0.2.1"},
		{Box: "b", Region: "eu-west-1", Placement: "ie", PrivateCIDR: "10.0.0.0/16"},
		{Box: "c", Region: "eu-west-1", Placement: "ie", PrivateCIDR: "10.0.0.0/16"},
		{Box: "d", Region: "eu-west-2", Placement: "uk", PrivateCIDR: "10.1.0.0/16"},
	}
	got := Readers(files)
	want := []Reader{
		{},
		{Self: DialPoint{Region: "eu-west-1", Placement: "ie", PrivateCIDR: "10.0.0.0/16"}, SelfKnown: true, PrivateDial: true},
		{Self: DialPoint{Region: "eu-west-2", Placement: "uk", PrivateCIDR: "10.1.0.0/16"}, SelfKnown: true, PrivateDial: true},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("Readers = %+v, want %+v", got, want)
	}
}

func viewOf(t *testing.T, key, body string) PlacementView {
	t.Helper()
	var f PlacementView
	if err := json.Unmarshal([]byte(body), &f); err != nil {
		t.Fatal(err)
	}
	f.Key = key
	return f
}

// TestElectHomesForEveryReaderSplitsWhereReadersDisagree: a host whose
// winner is the same for every reader is reported; a host a private-only
// box wins for its own region's edges, while every other edge elects the
// public box, is split and not reported; so is a host only a private-only
// box publishes (one reader elects it, another elects none).
func TestElectHomesForEveryReaderSplitsWhereReadersDisagree(t *testing.T) {
	files := []PlacementView{
		viewOf(t, Prefix+"a.json", `{"v":1,"box":"a","eip":"192.0.2.1","region":"eu-west-1","placement":"ie","private_ip":"10.0.1.1","private_cidr":"10.0.0.0/16","hosts":{
			"same.example.com":{"role":"home","stamp":5},
			"split.example.com":{"role":"home","stamp":1}}}`),
		viewOf(t, Prefix+"b.json", `{"v":1,"box":"b","eip":"","region":"eu-west-1","placement":"ie","private_ip":"10.0.1.2","private_cidr":"10.0.0.0/16","hosts":{
			"same.example.com":{"role":"home","stamp":2},
			"split.example.com":{"role":"home","stamp":9},
			"private.example.com":{"role":"home"}}}`),
	}
	won, split, err := ElectHomesForEveryReader(files)
	if err != nil {
		t.Fatal(err)
	}
	if got := won["same.example.com"].Box; got != "a" || split["same.example.com"] {
		t.Errorf("same.example.com = %q split %v, want a, agreed", got, split["same.example.com"])
	}
	for _, host := range []string{"split.example.com", "private.example.com"} {
		if _, ok := won[host]; ok || !split[host] {
			t.Errorf("%s: won %v, split %v, want split and not reported", host, ok, split[host])
		}
	}
}

// TestElectionRefusesAHostEntryThatDoesNotDecode: the edge decodes each
// file whole, so an entry it cannot type (a string stamp, an object where a
// path list belongs, a bare string for an entry) costs it the whole file.
// The election refuses rather than skipping the entry, under any role.
func TestElectionRefusesAHostEntryThatDoesNotDecode(t *testing.T) {
	for _, entry := range []string{
		`{"role":"home","stamp":"bad"}`,
		`{"role":"read","stamp":"bad"}`,
		`{"role":"home","assets":{"paths":"/assets/"}}`,
		`{"role":"home","account":7}`,
		`"home"`,
	} {
		files := []PlacementView{
			viewOf(t, Prefix+"a.json", `{"v":1,"box":"a","eip":"192.0.2.1","hosts":{"shop.example.com":{"role":"home"}}}`),
			viewOf(t, Prefix+"b.json", `{"v":1,"box":"b","eip":"192.0.2.2","hosts":{"other.example.com":`+entry+`}}`),
		}
		if _, err := ElectHomes(files, Reader{}); err == nil || !strings.Contains(err.Error(), "other.example.com") {
			t.Errorf("entry %s: ElectHomes err = %v, want one naming the host", entry, err)
		}
		if _, _, err := ElectHomesForEveryReader(files); err == nil {
			t.Errorf("entry %s: ElectHomesForEveryReader answered", entry)
		}
	}
}

// TestReadSnapshotKeepsEachFilesKey: the election orders files by the key
// they were read from.
func TestReadSnapshotKeepsEachFilesKey(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	if _, err := s.Put(ctx, Prefix+"zzz.json", []byte(`{"v":1,"box":"zzz","eip":"192.0.2.1","hosts":{"shop.example.com":{"role":"home"}}}`), ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Put(ctx, Prefix+"aaa.json", []byte(`{"v":1,"box":"aaa","eip":"192.0.2.2","hosts":{"shop.example.com":{"role":"home"}}}`), ""); err != nil {
		t.Fatal(err)
	}
	snap, err := ReadSnapshot(ctx, s)
	if err != nil || !snap.Complete || len(snap.Files) != 2 {
		t.Fatalf("ReadSnapshot = %+v, %v", snap, err)
	}
	for _, f := range snap.Files {
		if want := Key(f.Box); f.Key != want {
			t.Errorf("%s: Key = %q, want %q", f.Box, f.Key, want)
		}
	}
	won, err := ElectHomes(snap.Files, Reader{})
	if err != nil {
		t.Fatal(err)
	}
	if got := won["shop.example.com"].Box; got != "aaa" {
		t.Errorf("unstamped duplicates elect %q, want aaa, the first file in key order", got)
	}
}

// TestReadSnapshotSkipsABodyNamingAnotherBox: a body is read only under its
// own box's key (hunt H3-M4), as the edge reads it. One whose box field
// names another box is skipped and leaves the snapshot incomplete, like a
// body that will not parse, so nothing is concluded from it.
func TestReadSnapshotSkipsABodyNamingAnotherBox(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	if _, err := s.Put(ctx, Prefix+"aaa.json", []byte(`{"v":1,"box":"aaa","eip":"192.0.2.1","hosts":{}}`), ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Put(ctx, Prefix+"zzz.json", []byte(`{"v":1,"box":"amy","eip":"192.0.2.2","hosts":{"shop.example.com":{"role":"home"}}}`), ""); err != nil {
		t.Fatal(err)
	}
	snap, err := ReadSnapshot(ctx, s)
	if err != nil || snap.Complete || len(snap.Files) != 1 || snap.Files[0].Box != "aaa" {
		t.Fatalf("ReadSnapshot = %+v, %v; want only aaa's file, incomplete", snap, err)
	}
}
