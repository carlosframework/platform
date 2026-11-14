package console

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/release"
)

// ackCountingStore wraps a DirStore and counts, per key, the Opens and Gets
// issued and the bytes read through each Open.
type ackCountingStore struct {
	*release.DirStore
	mu     sync.Mutex
	opened map[string]int
	read   map[string]int
	gets   int
}

func (c *ackCountingStore) Open(ctx context.Context, key string) (io.ReadCloser, string, error) {
	rc, etag, err := c.DirStore.Open(ctx, key)
	if err != nil {
		return nil, "", err
	}
	c.mu.Lock()
	c.opened[key]++
	c.mu.Unlock()
	return &countingRC{rc: rc, n: func(n int) { c.mu.Lock(); c.read[key] += n; c.mu.Unlock() }}, etag, nil
}

// boundedPages opts the counting store in to the fleet-corner read
// (fleetAckPager), as an S3 store is.
func (c *ackCountingStore) boundedPages() {}

func (c *ackCountingStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	c.mu.Lock()
	c.gets++
	c.mu.Unlock()
	return c.DirStore.Get(ctx, key)
}

type countingRC struct {
	rc io.ReadCloser
	n  func(int)
}

func (r *countingRC) Read(p []byte) (int, error) {
	n, err := r.rc.Read(p)
	r.n(n)
	return n, err
}

func (r *countingRC) Close() error { return r.rc.Close() }

func newAckCountingStore(t *testing.T) *ackCountingStore {
	return &ackCountingStore{DirStore: release.NewDirStore(t.TempDir()), opened: map[string]int{}, read: map[string]int{}}
}

func putAck(t *testing.T, st release.Store, key string, a appconfig.ConfigAck) {
	t.Helper()
	b, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Put(context.Background(), key, b, ""); err != nil {
		t.Fatal(err)
	}
}

const boundPrefix = "fleets/home/" + configAckPrefix

// TestFleetAcksOversizedObjectIgnoredUnread (Astra final review, #966): a
// fleet box can write a fleet-corner ack up to the door's upload limit. One
// over fleetAckMaxBytes is skipped, not an error, after reading at most the
// limit plus one byte; a normal ack beside it is still read, and a long
// restart_error is kept only up to fleetAckTextMax.
func TestFleetAcksOversizedObjectIgnoredUnread(t *testing.T) {
	st := newAckCountingStore(t)
	ctx := context.Background()
	big := boundPrefix + "box-1/a.example.com.json"
	body := []byte(`{"box":"box-1","host":"a.example.com","restart_error":"` + strings.Repeat("x", 4<<20) + `"}`)
	if _, err := st.Put(ctx, big, body, ""); err != nil {
		t.Fatal(err)
	}
	putAck(t, st, boundPrefix+"box-2/a.example.com.json", appconfig.ConfigAck{
		Box: "box-2", Host: "a.example.com", Shape: "unit", At: time.Now(),
		RestartError: strings.Repeat("é", 2*fleetAckTextMax),
	})
	s := &Server{cfg: Config{Releases: st}}
	acks, err := s.relayFleetAcksUnder(ctx, st, boundPrefix, func(h string) bool { return h == "a.example.com" }, 10)
	if err != nil {
		t.Fatalf("relayFleetAcksUnder: %v", err)
	}
	if len(acks) != 1 || acks[0].Box != "box-2" {
		boxes := make([]string, 0, len(acks))
		for _, a := range acks {
			boxes = append(boxes, a.Box)
		}
		t.Fatalf("acks from boxes %v, want only box-2's", boxes)
	}
	if n := len(acks[0].RestartError); n > fleetAckTextMax || !strings.HasPrefix(strings.Repeat("é", fleetAckTextMax), acks[0].RestartError) {
		t.Fatalf("restart_error kept %d bytes (cut on a rune boundary to <= %d wanted)", n, fleetAckTextMax)
	}
	if got := st.read[big]; got > fleetAckMaxBytes+1 {
		t.Fatalf("read %d bytes of the oversized ack, want <= %d", got, fleetAckMaxBytes+1)
	}
	if st.gets != 0 {
		t.Fatalf("%d whole-object Gets, want every ack streamed", st.gets)
	}
}

// TestFleetAcksStopAtReadCap: matching keys past the per-request cap are
// left unread, and keys for other hosts are never read at all.
func TestFleetAcksStopAtReadCap(t *testing.T) {
	st := newAckCountingStore(t)
	ctx := context.Background()
	for i := range 50 {
		box := fmt.Sprintf("box-%02d", i)
		putAck(t, st, boundPrefix+box+"/a.example.com.json", appconfig.ConfigAck{Box: box, Host: "a.example.com", Shape: "unit"})
		putAck(t, st, boundPrefix+box+"/other.example.com.json", appconfig.ConfigAck{Box: box, Host: "other.example.com", Shape: "unit"})
	}
	s := &Server{cfg: Config{Releases: st}}
	acks, err := s.relayFleetAcksUnder(ctx, st, boundPrefix, func(h string) bool { return h == "a.example.com" }, 4)
	if err != nil {
		t.Fatalf("relayFleetAcksUnder: %v", err)
	}
	if len(acks) != 4 {
		t.Fatalf("got %d acks, want the cap of 4", len(acks))
	}
	opened := 0
	for key, n := range st.opened {
		if strings.HasSuffix(key, "/other.example.com.json") {
			t.Fatalf("read %s, a host outside the eligible set", key)
		}
		opened += n
	}
	if opened != 4 {
		t.Fatalf("opened %d acks, want 4", opened)
	}
}

// TestListBoundedStopsAtLimit: the corner listing pages and stops at its
// limit, so a flood of keys is never listed whole.
func TestListBoundedStopsAtLimit(t *testing.T) {
	st := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	for i := range 25 {
		if _, err := st.Put(ctx, fmt.Sprintf("%sbox/h%03d.json", boundPrefix, i), []byte("{}"), ""); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct{ limit, want int }{{10, 10}, {25, 25}, {100, 25}} {
		keys, err := listBounded(ctx, st, boundPrefix, c.limit)
		if err != nil {
			t.Fatal(err)
		}
		if len(keys) != c.want {
			t.Fatalf("limit %d: listed %d keys, want %d", c.limit, len(keys), c.want)
		}
	}
	if !bytes.Equal([]byte(cutText("abc", 5)), []byte("abc")) || cutText("aé", 2) != "a" {
		t.Fatal("cutText does not cut on a rune boundary")
	}
}

// pageOf answers ListPage over st: its own where it has one, else a
// whole List cut to the page.
func pageOf(ctx context.Context, st release.Store, prefix, after string, limit int) ([]string, error) {
	if pl, ok := st.(release.PageLister); ok {
		return pl.ListPage(ctx, prefix, after, limit)
	}
	keys, err := st.List(ctx, prefix)
	if err != nil {
		return nil, err
	}
	slices.Sort(keys)
	var out []string
	for _, k := range keys {
		if k > after && (limit <= 0 || len(out) < limit) {
			out = append(out, k)
		}
	}
	return out, nil
}

// optInPages is a store that opts in to the fleet-corner read, standing
// in for an S3 store in the relay-status tests.
type optInPages struct{ release.Store }

func (optInPages) boundedPages() {}

func (o optInPages) ListPage(ctx context.Context, prefix, after string, limit int) ([]string, error) {
	return pageOf(ctx, o.Store, prefix, after, limit)
}

// listRecorder is a store with a ListPage, as DirStore has, that records
// every listing prefix asked of it and does not opt in.
type listRecorder struct {
	release.Store
	mu       sync.Mutex
	prefixes []string
}

func (r *listRecorder) note(prefix string) {
	r.mu.Lock()
	r.prefixes = append(r.prefixes, prefix)
	r.mu.Unlock()
}

func (r *listRecorder) List(ctx context.Context, prefix string) ([]string, error) {
	r.note(prefix)
	return r.Store.List(ctx, prefix)
}

func (r *listRecorder) ListPage(ctx context.Context, prefix, after string, limit int) ([]string, error) {
	r.note(prefix)
	return pageOf(ctx, r.Store, prefix, after, limit)
}

// TestFleetAckPagerOnlyTrulyBounded (Astra final re-review): the fleet
// corner is read only through a store that lists one bounded page per
// request. The S3 store does; DirStore enumerates the prefix for each
// page, and a store with no ListPage lists whole, so neither may.
func TestFleetAckPagerOnlyTrulyBounded(t *testing.T) {
	dir := release.NewDirStore(t.TempDir())
	for _, c := range []struct {
		name  string
		store release.Store
		want  bool
	}{
		{"S3", &release.S3Store{}, true},
		{"opted-in fake", optInPages{dir}, true},
		{"DirStore", dir, false},
		{"prefix store", release.NewPrefixStore(dir, "x/"), false},
		{"no ListPage", struct{ release.Store }{dir}, false},
	} {
		if _, ok := fleetAckPager(c.store); ok != c.want {
			t.Errorf("%s: fleetAckPager = %t, want %t", c.name, ok, c.want)
		}
	}
}
