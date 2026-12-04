package release

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/carlosframework/platform/internal/s3meter"
)

// Counting is opt-in: a DirStore without a counter keeps every optional
// capability it had.
var (
	_ ETagLister        = &DirStore{Requests: nil}
	_ ConditionalGetter = &DirStore{Requests: nil}
	_ ModLister         = &DirStore{Requests: nil}
	_ PageLister        = &DirStore{Requests: nil}
)

// counted is every (op, class) the counter holds, for exact comparison.
func counted(c *RequestCounter) map[string]int {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := map[string]int{}
	for k, n := range c.n {
		out[k.op+" "+string(k.class)] = n
	}
	return out
}

func wantCounts(t *testing.T, c *RequestCounter, want map[string]int) {
	t.Helper()
	if got := counted(c); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("counts = %v\nwant     %v", got, want)
	}
}

func mustPut(t *testing.T, s Store, key string) string {
	t.Helper()
	etag, err := s.Put(context.Background(), key, []byte(key), "")
	if err != nil {
		t.Fatal(err)
	}
	return etag
}

func TestDirStoreCountsRequests(t *testing.T) {
	ctx := context.Background()
	d := NewDirStore(t.TempDir())
	// The 2,500 listed keys are plain files: Put's durable writes would
	// take most of a minute.
	dir := filepath.Join(d.root, "metrics", "x")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	var etagKeys []string
	for i := range 2500 {
		name := fmt.Sprintf("%04d", i)
		etagKeys = append(etagKeys, "metrics/x/"+name)
		if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	d.Requests = &RequestCounter{}
	for i := range 10 {
		mustPut(t, d, fmt.Sprintf("accounts/a/%02d", i))
	}
	mustPut(t, d, "control/serial")
	mustPut(t, d, "apps/bab/shop/config.json")
	if got := d.Requests.Get("PutObject", s3meter.ClassAccounts); got != 10 {
		t.Fatalf("setup puts = %d, want 10", got)
	}
	d.Requests.Reset()
	wantCounts(t, d.Requests, map[string]int{})

	if _, _, err := d.Get(ctx, "control/serial"); err != nil {
		t.Fatal(err)
	}
	_, etag, _, err := d.GetIfChanged(ctx, "apps/bab/shop/config.json", "")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := d.ListETags(ctx, "metrics/x/"); err != nil || len(got) != 2500 {
		t.Fatalf("ListETags = %d keys, %v", len(got), err)
	}
	if got, err := d.List(ctx, "accounts/a/"); err != nil || len(got) != 10 {
		t.Fatalf("List = %d keys, %v", len(got), err)
	}
	if _, _, err := d.PutAt(ctx, "accounts/a/new", []byte("x"), ""); err != nil {
		t.Fatal(err)
	}
	if err := d.DeleteIfMatch(ctx, "apps/bab/shop/config.json", etag); err != nil {
		t.Fatal(err)
	}
	if err := d.DeleteKeys(ctx, etagKeys[:1500]); err != nil {
		t.Fatal(err)
	}
	d.EnableChangeIndex()
	mustPut(t, d, bumpTestKey)

	wantCounts(t, d.Requests, map[string]int{
		"GetObject control":      2, // control/serial, and the index read
		"GetObject apps":         1,
		"ListObjectsV2 metrics":  3, // 2,500 keys
		"ListObjectsV2 accounts": 1,
		"PutObject accounts":     1,
		"PutObject apps":         1,
		"PutObject control":      1, // the index CAS
		"DeleteObject apps":      1,
		"DeleteObjects other":    2, // 1,500 keys
	})
}

// Every counted DirStore method counts its one request once, wrappers
// included (PutAt over Put, List and ListPage over ListMod, GetIfChanged over
// Get).
func TestDirStoreCountsEachMethodOnce(t *testing.T) {
	ctx := context.Background()
	d := NewDirStore(t.TempDir())
	etag := mustPut(t, d, "apps/bab/shop/a.json")
	mustPut(t, d, "apps/bab/shop/b.json")
	d.Requests = &RequestCounter{}
	for _, tc := range []struct {
		name string
		call func() error
		want string
	}{
		{"Get", func() error { _, _, err := d.Get(ctx, "apps/bab/shop/a.json"); return err }, "GetObject apps"},
		{"GetIfChanged unchanged", func() error {
			_, _, _, err := d.GetIfChanged(ctx, "apps/bab/shop/a.json", etag)
			return err
		}, "GetObject apps"},
		{"Get missing", func() error { _, _, _ = d.Get(ctx, "control/none"); return nil }, "GetObject control"},
		{"Open", func() error {
			r, _, err := d.Open(ctx, "apps/bab/shop/a.json")
			if err == nil {
				r.Close()
			}
			return err
		}, "GetObject apps"},
		{"Put", func() error { _, err := d.Put(ctx, "accounts/x", []byte("x"), ""); return err }, "PutObject accounts"},
		{"PutAt", func() error { _, _, err := d.PutAt(ctx, "accounts/y", []byte("x"), ""); return err }, "PutObject accounts"},
		{"PutFrom", func() error {
			_, err := d.PutFrom(ctx, "accounts/z", bytes.NewReader([]byte("x")), 1, "")
			return err
		}, "PutObject accounts"},
		{"List", func() error { _, err := d.List(ctx, "apps/"); return err }, "ListObjectsV2 apps-flat"},
		{"List below apps/", func() error { _, err := d.List(ctx, "apps/bab/"); return err }, "ListObjectsV2 apps"},
		{"List empty", func() error { _, err := d.List(ctx, "metrics/"); return err }, "ListObjectsV2 metrics"},
		{"ListPage", func() error { _, err := d.ListPage(ctx, "apps/", "", 1); return err }, "ListObjectsV2 apps-flat"},
		{"ListMod", func() error { _, err := d.ListMod(ctx, "apps/"); return err }, "ListObjectsV2 apps-flat"},
		{"ListETags", func() error { _, err := d.ListETags(ctx, "apps/"); return err }, "ListObjectsV2 apps-flat"},
		{"ListSizes", func() error { _, err := d.ListSizes(ctx, "apps/"); return err }, "ListObjectsV2 apps-flat"},
		{"ListDirs", func() error { _, err := d.ListDirs(ctx, "apps/bab"); return err }, "ListObjectsV2 apps"},
		{"ListDirs apps/", func() error { _, err := d.ListDirs(ctx, "apps/"); return err }, "ListObjectsV2 apps"},
		{"List instances/", func() error { _, err := d.List(ctx, "apps/bab/shop/instances/"); return err }, "ListObjectsV2 apps"},
		{"Delete", func() error { return d.Delete(ctx, "accounts/x") }, "DeleteObject accounts"},
		{"DeleteIfMatch", func() error { return d.DeleteIfMatch(ctx, "apps/bab/shop/a.json", etag) }, "DeleteObject apps"},
		{"DeleteRevision", func() error { return d.DeleteRevision(ctx, "apps/bab/shop/a.json", etag) }, "DeleteObject apps"},
		{"DeleteKeys", func() error { return d.DeleteKeys(ctx, []string{"accounts/y", "accounts/z"}) }, "DeleteObjects other"},
	} {
		d.Requests.Reset()
		if err := tc.call(); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got := counted(d.Requests); len(got) != 1 || got[tc.want] != 1 {
			t.Errorf("%s counted %v, want one %s", tc.name, got, tc.want)
		}
	}
}

// Requests the store does not send are not counted: a refused etag never
// leaves the process, and an empty batch or a cancelled one sends nothing.
func TestDirStoreCountsOnlySentRequests(t *testing.T) {
	d := NewDirStore(t.TempDir())
	d.Requests = &RequestCounter{}
	ctx, cancel := context.WithCancel(context.Background())
	if err := d.DeleteIfMatch(ctx, "apps/a", "W/\"weak\""); err == nil {
		t.Fatal("weak etag accepted")
	}
	if err := d.DeleteKeys(ctx, nil); err != nil {
		t.Fatal(err)
	}
	cancel()
	if err := d.DeleteKeys(ctx, []string{"apps/a"}); err == nil {
		t.Fatal("cancelled batch succeeded")
	}
	wantCounts(t, d.Requests, map[string]int{})
}

// The store's change-index bump is two requests of its own, a read and a
// CAS, counted once each; IndexDeletion is the same pair.
func TestDirStoreCountsChangeIndexRequests(t *testing.T) {
	ctx := context.Background()
	d := indexedDirStore(t)
	d.Requests = &RequestCounter{}
	mustPut(t, d, bumpTestKey)
	wantCounts(t, d.Requests, map[string]int{"PutObject apps": 1, "GetObject control": 1, "PutObject control": 1})
	d.Requests.Reset()
	if err := d.IndexDeletion(ctx, bumpTestKey); err != nil {
		t.Fatal(err)
	}
	wantCounts(t, d.Requests, map[string]int{"GetObject control": 1, "PutObject control": 1})
}

func TestRequestCounterNilIsInert(t *testing.T) {
	var c *RequestCounter
	c.Count("GetObject", "apps/a")
	c.Reset()
	if c.Get("GetObject", s3meter.ClassApps) != 0 {
		t.Fatal("nil counter counted")
	}
}
