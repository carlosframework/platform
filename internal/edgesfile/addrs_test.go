package edgesfile

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"testing"

	"github.com/carlosframework/platform/internal/release"
)

func putEdgesBody(t *testing.T, s release.Store, box, body string) {
	t.Helper()
	if _, err := s.Put(context.Background(), Key(box), []byte(body), ""); err != nil {
		t.Fatal(err)
	}
}

func replaceEdgesBody(t *testing.T, s release.Store, box, body string) {
	t.Helper()
	_, etag, err := s.Get(context.Background(), Key(box))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Put(context.Background(), Key(box), []byte(body), etag); err != nil {
		t.Fatal(err)
	}
}

// getFailing fails the Get of one key and serves the rest.
type getFailing struct {
	release.Store
	key string
}

func (g getFailing) Get(ctx context.Context, key string) ([]byte, string, error) {
	if key == g.key {
		return nil, "", errors.New("read refused")
	}
	return g.Store.Get(ctx, key)
}

// Each kind of file lands in exactly one place: published addresses (an
// empty list included) in Boxes, no addresses (absent: an older box; null:
// a failed read) in Missing, and anything that cannot be read or parsed in
// Unreadable, by key.
func TestReadAddrsInventory(t *testing.T) {
	t.Parallel()
	dir := release.NewDirStore(t.TempDir())
	putEdgesBody(t, dir, "annie", `{"v":1,"box":"annie","eip":"","addrs":["10.0.1.5","fd00:5::/64"],"hosts":{}}`)
	putEdgesBody(t, dir, "betty", `{"v":1,"box":"betty","eip":"","hosts":{}}`)
	putEdgesBody(t, dir, "carla", `{"v":1,"box":"carla","eip":"","addrs":null,"hosts":{}}`)
	putEdgesBody(t, dir, "dora", `{"v":1,"box":"dora","eip":"","addrs":[],"hosts":{}}`)
	putEdgesBody(t, dir, "edna", `{"v":1,"box":"edna",`)
	putEdgesBody(t, dir, "fran", `{"box":"fran","eip":"","addrs":["10.0.1.9"],"hosts":{}}`)
	putEdgesBody(t, dir, "gwen", `{"v":1,"box":"gwen","eip":"","addrs":["not-an-address"],"hosts":{}}`)
	putEdgesBody(t, dir, "hope", `{"v":1,"box":"hope","eip":"","addrs":["10.0.1.7"],"hosts":{}}`)
	// Not edges files: never read.
	if _, err := dir.Put(context.Background(), Prefix+"notes.txt", []byte("x"), ""); err != nil {
		t.Fatal(err)
	}
	if _, err := dir.Put(context.Background(), Prefix+"old/annie.json", []byte("x"), ""); err != nil {
		t.Fatal(err)
	}
	s := getFailing{Store: dir, key: Key("hope")}

	inv, err := ReadAddrs(context.Background(), s)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][]netip.Prefix{
		"annie": {netip.MustParsePrefix("10.0.1.5/32"), netip.MustParsePrefix("fd00:5::/64")},
		"dora":  {},
	}
	if fmt.Sprint(inv.Boxes) != fmt.Sprint(want) || len(inv.Boxes) != 2 {
		t.Errorf("Boxes = %v, want %v", inv.Boxes, want)
	}
	if got, ok := inv.Boxes["dora"]; !ok || got == nil {
		t.Errorf("an empty list is a box with nothing to publish, not a missing one: %v %v", got, ok)
	}
	if want := []string{"betty", "carla"}; !slices.Equal(inv.Missing, want) {
		t.Errorf("Missing = %v, want %v", inv.Missing, want)
	}
	if want := []string{Key("edna"), Key("fran"), Key("gwen"), Key("hope")}; !slices.Equal(inv.Unreadable, want) {
		t.Errorf("Unreadable = %v, want %v", inv.Unreadable, want)
	}

	if _, err := ReadAddrs(context.Background(), brokenStore{}); !errors.Is(err, errBrokenStore) {
		t.Errorf("a failed listing must be an error, got %v", err)
	}
}

func TestReadAddrsHolderMatchesPrefixes(t *testing.T) {
	t.Parallel()
	inv := AddrInventory{Boxes: map[string][]netip.Prefix{
		"annie": {netip.MustParsePrefix("10.0.1.5/32")},
		"betty": {netip.MustParsePrefix("fd00:5::/64"), netip.MustParsePrefix("fe80::1/128")},
		"carla": {},
	}}
	for addr, want := range map[string]string{
		"10.0.1.5":        "annie",
		"::ffff:10.0.1.5": "annie",
		"fd00:5::20":      "betty",
		"fe80::1%eth0":    "betty",
		"10.0.1.6":        "",
		"fd00:6::20":      "",
		"10.0.5.20":       "",
		"fe80::2":         "",
	} {
		box, ok := inv.Holder(netip.MustParseAddr(addr))
		if box != want || ok != (want != "") {
			t.Errorf("Holder(%s) = %q, %v; want %q", addr, box, ok, want)
		}
	}
}

// countingETagStore counts requests and forwards the listing with ETags.
type countingETagStore struct {
	release.Store
	lists, listETags, gets int
}

func (c *countingETagStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	c.gets++
	return c.Store.Get(ctx, key)
}

func (c *countingETagStore) List(ctx context.Context, prefix string) ([]string, error) {
	c.lists++
	return c.Store.List(ctx, prefix)
}

func (c *countingETagStore) ListETags(ctx context.Context, prefix string) ([]release.KeyETag, error) {
	c.listETags++
	return c.Store.(release.ETagLister).ListETags(ctx, prefix)
}

// countingPlainStore counts requests and has no listing with ETags.
type countingPlainStore struct {
	release.Store
	lists, gets int
}

func (c *countingPlainStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	c.gets++
	return c.Store.Get(ctx, key)
}

func (c *countingPlainStore) List(ctx context.Context, prefix string) ([]string, error) {
	c.lists++
	return c.Store.List(ctx, prefix)
}

// The report's read (spec §3a): one listing with ETags, and a Get only for
// a file that is new or changed. A deleted file's box leaves the inventory.
func TestReadAddrsCachedGetsOnlyChangedFiles(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := release.NewDirStore(t.TempDir())
	putEdgesBody(t, dir, "annie", `{"v":1,"box":"annie","eip":"","addrs":["10.0.1.5"],"hosts":{}}`)
	putEdgesBody(t, dir, "betty", `{"v":1,"box":"betty","eip":"","addrs":["10.0.1.6"],"hosts":{}}`)
	putEdgesBody(t, dir, "carla", `{"v":1,"box":"carla","eip":"","hosts":{}}`)

	s := &countingETagStore{Store: dir}
	var c AddrCache
	read := func(step string, wantGets int) AddrInventory {
		t.Helper()
		s.lists, s.listETags, s.gets = 0, 0, 0
		inv, err := ReadAddrsCached(ctx, s, &c)
		if err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		if s.listETags != 1 || s.lists != 0 || s.gets != wantGets {
			t.Fatalf("%s: %d ListETags, %d List, %d Get; want 1, 0, %d", step, s.listETags, s.lists, s.gets, wantGets)
		}
		return inv
	}

	inv := read("first read", 3)
	if len(inv.Boxes) != 2 || !slices.Equal(inv.Missing, []string{"carla"}) {
		t.Fatalf("first read: %+v", inv)
	}
	inv = read("unchanged", 0)
	if fmt.Sprint(inv.Boxes) != "map[annie:[10.0.1.5/32] betty:[10.0.1.6/32]]" || !slices.Equal(inv.Missing, []string{"carla"}) {
		t.Fatalf("unchanged read from the cache: %+v", inv)
	}

	replaceEdgesBody(t, dir, "betty", `{"v":1,"box":"betty","eip":"","addrs":["10.0.1.8"],"hosts":{}}`)
	inv = read("one file rewritten", 1)
	if h, ok := inv.Holder(netip.MustParseAddr("10.0.1.8")); !ok || h != "betty" {
		t.Fatalf("the rewritten file's address: %q %v", h, ok)
	}
	if _, ok := inv.Holder(netip.MustParseAddr("10.0.1.6")); ok {
		t.Fatal("the rewritten file's old address is still held")
	}

	if err := dir.Delete(ctx, Key("annie")); err != nil {
		t.Fatal(err)
	}
	inv = read("one file deleted", 0)
	if _, ok := inv.Boxes["annie"]; ok {
		t.Fatalf("a deleted file's box is still in the inventory: %+v", inv)
	}
	if len(c.entries) != 2 {
		t.Fatalf("the cache kept %d entries, want 2", len(c.entries))
	}

	// A store with no listing with ETags is read in full every time.
	plain := &countingPlainStore{Store: dir}
	var pc AddrCache
	for i := 0; i < 2; i++ {
		plain.lists, plain.gets = 0, 0
		inv, err := ReadAddrsCached(ctx, plain, &pc)
		if err != nil {
			t.Fatal(err)
		}
		if plain.lists != 1 || plain.gets != 2 || len(inv.Boxes) != 1 || !slices.Equal(inv.Missing, []string{"carla"}) {
			t.Fatalf("plain store read %d: %d List, %d Get, %+v", i, plain.lists, plain.gets, inv)
		}
	}
}

// A file whose Get failed is retried on the next read, not cached as
// unreadable.
func TestReadAddrsCachedRetriesAFailedRead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := release.NewDirStore(t.TempDir())
	putEdgesBody(t, dir, "annie", `{"v":1,"box":"annie","eip":"","addrs":["10.0.1.5"],"hosts":{}}`)
	failing := &countingETagStore{Store: getFailing{Store: dir, key: Key("annie")}}
	var c AddrCache
	// getFailing hides ListETags, so forward it from the directory store.
	s := &etagForwarding{countingETagStore: failing, lister: dir}
	inv, err := ReadAddrsCached(ctx, s, &c)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(inv.Unreadable, []string{Key("annie")}) {
		t.Fatalf("failed read: %+v", inv)
	}
	failing.Store = dir
	inv, err = ReadAddrsCached(ctx, s, &c)
	if err != nil {
		t.Fatal(err)
	}
	if len(inv.Unreadable) != 0 || len(inv.Boxes["annie"]) != 1 {
		t.Fatalf("after the store recovered: %+v", inv)
	}
}

type etagForwarding struct {
	*countingETagStore
	lister release.ETagLister
}

func (e *etagForwarding) ListETags(ctx context.Context, prefix string) ([]release.KeyETag, error) {
	e.listETags++
	return e.lister.ListETags(ctx, prefix)
}

// A published IPv4-mapped entry is held as IPv4, as a query is, so the
// published address and its range find their box either way.
func TestReadAddrsHolderMatchesMappedPublications(t *testing.T) {
	t.Parallel()
	dir := release.NewDirStore(t.TempDir())
	putEdgesBody(t, dir, "annie", `{"v":1,"box":"annie","eip":"","addrs":["::ffff:10.0.1.5","::ffff:10.0.2.0/120"],"hosts":{}}`)
	inv, err := ReadAddrs(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(inv.Boxes["annie"]); got != "[10.0.1.5/32 10.0.2.0/24]" {
		t.Errorf("annie = %s, want the entries held as IPv4", got)
	}
	for addr, want := range map[string]string{
		"10.0.1.5":        "annie",
		"::ffff:10.0.1.5": "annie",
		"10.0.2.7":        "annie",
		"::ffff:10.0.2.7": "annie",
		"10.0.1.6":        "",
	} {
		box, ok := inv.Holder(netip.MustParseAddr(addr))
		if box != want || ok != (want != "") {
			t.Errorf("Holder(%s) = %q, %v; want %q", addr, box, ok, want)
		}
	}
}

// rewriteBeforeGet lists with ETags and, once armed, replaces the object
// with next just before the Get answers: a box's write landing between the
// listing and the fetch.
type rewriteBeforeGet struct {
	*release.DirStore
	t         *testing.T
	box, next string
	gets      int
}

func (r *rewriteBeforeGet) Get(ctx context.Context, key string) ([]byte, string, error) {
	r.gets++
	if r.next != "" && key == Key(r.box) {
		replaceEdgesBody(r.t, r.DirStore, r.box, r.next)
		r.next = ""
	}
	return r.DirStore.Get(ctx, key)
}

// The cache keeps the body under the ETag the Get returned with it, not
// the listing's: a body that changed between the two is never filed under
// the older version, so the object returning to that version is read again.
func TestReadAddrsCachedKeepsTheETagItsBodyCameWith(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const (
		bodyA = `{"v":1,"box":"annie","eip":"","addrs":["10.0.1.5"],"hosts":{}}`
		bodyB = `{"v":1,"box":"annie","eip":"","addrs":["10.0.1.6"],"hosts":{}}`
	)
	dir := release.NewDirStore(t.TempDir())
	putEdgesBody(t, dir, "annie", bodyA)
	s := &rewriteBeforeGet{DirStore: dir, t: t, box: "annie", next: bodyB}
	var c AddrCache
	read := func(step string, wantGets int, want string) {
		t.Helper()
		s.gets = 0
		inv, err := ReadAddrsCached(ctx, s, &c)
		if err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		if s.gets != wantGets || fmt.Sprint(inv.Boxes["annie"]) != want {
			t.Fatalf("%s: %d Get, annie = %v; want %d, %s", step, s.gets, inv.Boxes["annie"], wantGets, want)
		}
	}
	// Listed as A, fetched as B.
	read("rewritten between list and get", 1, "[10.0.1.6/32]")
	// Listed as B: the cache already holds B.
	read("listed as the fetched version", 0, "[10.0.1.6/32]")
	// Again listed as A, fetched as B; then the object returns to A.
	replaceEdgesBody(t, dir, "annie", bodyA)
	s.next = bodyB
	read("rewritten again", 1, "[10.0.1.6/32]")
	replaceEdgesBody(t, dir, "annie", bodyA)
	read("returned to A", 1, "[10.0.1.5/32]")
	read("A unchanged", 0, "[10.0.1.5/32]")
}
