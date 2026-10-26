package console

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/regionlabel"
	"github.com/carlosframework/platform/internal/release"
)

// edgesCountStore counts the edges reads, and can refuse the listing or the
// GET of one file.
type edgesCountStore struct {
	release.Store
	mu          sync.Mutex
	lists, gets int
	refuse      bool   // the listing fails
	failGet     string // a key whose GET fails
}

func (c *edgesCountStore) List(ctx context.Context, prefix string) ([]string, error) {
	if strings.HasPrefix(prefix, edgesfile.Prefix) {
		c.mu.Lock()
		c.lists++
		refuse := c.refuse
		c.mu.Unlock()
		if refuse {
			return nil, errors.New("listing refused")
		}
	}
	return c.Store.List(ctx, prefix)
}

func (c *edgesCountStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if strings.HasPrefix(key, edgesfile.Prefix) {
		c.mu.Lock()
		c.gets++
		fail := c.failGet == key
		c.mu.Unlock()
		if fail {
			return nil, "", errors.New("GET refused")
		}
	}
	return c.Store.Get(ctx, key)
}

func (c *edgesCountStore) counts() (lists, gets int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lists, c.gets
}

// fakeGens is a change index whose generation the test moves. It records
// the scopes it was asked for.
type fakeGens struct {
	mu     sync.Mutex
	gen    uint64
	ok     bool
	scopes map[string]int
}

func (f *fakeGens) Gen(scope string) (uint64, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.scopes == nil {
		f.scopes = map[string]int{}
	}
	f.scopes[scope]++
	return f.gen, f.ok
}

// putRegionEdges writes control/edges/<box>.json as a box publishes it: a
// dial address, its AWS region and its placement code, no hosts.
func putRegionEdges(t *testing.T, s release.Store, box, placement, aws string) {
	t.Helper()
	body := fmt.Sprintf(`{"v":1,"box":%q,"eip":"192.0.2.10","region":%q,"placement":%q,"hosts":{}}`, box, aws, placement)
	if _, err := s.Put(context.Background(), edgesfile.Key(box), []byte(body), ""); err != nil {
		t.Fatal(err)
	}
}

func TestRegionNamesSchedule(t *testing.T) {
	t0 := time.Date(2026, 10, 25, 9, 0, 0, 0, time.UTC)
	var st regionNamesState
	if !st.due(t0, 0, false) {
		t.Fatal("the first read is due at once")
	}
	st.tryAt, st.readAt, st.read, st.lastOK, st.backstop = t0, t0, true, true, 30*time.Minute
	st.gen, st.genKnown = 4, true
	for _, c := range []struct {
		name string
		at   time.Duration
		gen  uint64
		ok   bool
		want bool
	}{
		{"quiet, before the backstop", 29 * time.Minute, 4, true, false},
		{"quiet, at the backstop", 30 * time.Minute, 4, true, true},
		{"edges moved, inside the floor", 9 * time.Minute, 5, true, false},
		{"edges moved, at the floor", 10 * time.Minute, 5, true, true},
		{"watch unusable: the backstop alone", 20 * time.Minute, 0, false, false},
	} {
		if got := st.due(t0.Add(c.at), c.gen, c.ok); got != c.want {
			t.Errorf("%s: due = %v, want %v", c.name, got, c.want)
		}
	}
	st.lastOK = false
	if st.due(t0.Add(9*time.Minute), 4, true) || !st.due(t0.Add(10*time.Minute), 4, true) {
		t.Fatal("a failed read is retried at the 10-minute floor, not sooner and not later")
	}
	for i := 0; i < 1000; i++ {
		if b := regionNamesBackstop(); b < 27*time.Minute || b > 33*time.Minute {
			t.Fatalf("backstop %s is outside 30 minutes ±10%%", b)
		}
	}
}

// TestRegionNamesKeepTheOldMapOnFailure: Review Focus 2, and spec §3.2:
// a refused listing, a file that will not read and a file that will not
// parse are each a failed rebuild, the first read included.
func TestRegionNamesKeepTheOldMapOnFailure(t *testing.T) {
	fx := newConsoleFixture(t)
	fx.srv.cfg.HomeRegion = "ie"
	cs := &edgesCountStore{Store: fx.rel}
	fx.srv.cfg.Releases = cs
	ctx, t0 := context.Background(), time.Now()
	label := func(code string) string {
		return regionlabel.ForCode(code, fx.srv.regionHome(), fx.srv.regionNames()).Text
	}
	putRegionEdges(t, fx.rel, "box-uk", "uk", "eu-west-2")
	putRegionEdges(t, fx.rel, "box-au", "au", "ap-southeast-2")

	// The first read, with one file refusing its GET: incomplete, so codes.
	cs.failGet = edgesfile.Key("box-au")
	if !fx.srv.refreshRegionNames(ctx, nil, t0) {
		t.Fatal("the first read was not tried")
	}
	if label("uk") != "uk" || label("au") != "au" {
		t.Fatalf("after an incomplete first read: %q, %q; want the codes", label("uk"), label("au"))
	}
	// Retried at the floor, not before; a malformed file is incomplete too.
	cs.failGet = ""
	if _, err := fx.rel.Put(ctx, edgesfile.Key("box-bad"), []byte("{not json"), ""); err != nil {
		t.Fatal(err)
	}
	if fx.srv.refreshRegionNames(ctx, nil, t0.Add(9*time.Minute)) {
		t.Fatal("a failed read is retried at the floor, not after 9 minutes")
	}
	if !fx.srv.refreshRegionNames(ctx, nil, t0.Add(10*time.Minute)) || label("uk") != "uk" {
		t.Fatalf("a malformed file must keep the codes: %q", label("uk"))
	}
	// A complete read takes.
	if err := fx.rel.Delete(ctx, edgesfile.Key("box-bad")); err != nil {
		t.Fatal(err)
	}
	if !fx.srv.refreshRegionNames(ctx, nil, t0.Add(20*time.Minute)) || label("uk") != "London (uk)" || label("au") != "Sydney (au)" {
		t.Fatalf("after a complete read: %q, %q", label("uk"), label("au"))
	}
	// A later refused listing, then a later refused GET, keep that map.
	cs.refuse = true
	fx.srv.refreshRegionNames(ctx, nil, t0.Add(2*time.Hour))
	cs.refuse, cs.failGet = false, edgesfile.Key("box-uk")
	fx.srv.refreshRegionNames(ctx, nil, t0.Add(3*time.Hour))
	if label("uk") != "London (uk)" || label("au") != "Sydney (au)" {
		t.Fatalf("a failed rebuild changed the map: %q, %q", label("uk"), label("au"))
	}
}

// TestRegionNamesRequestBudget is §7's schedule: a quiet day, a busy day,
// the scope asked for, and a generation change reaching the labels at the
// floor and not before.
func TestRegionNamesRequestBudget(t *testing.T) {
	ctx := context.Background()
	day := func(gens *fakeGens, bump bool) (lists, gets int) {
		fx := newConsoleFixture(t)
		cs := &edgesCountStore{Store: fx.rel}
		fx.srv.cfg.Releases = cs
		putRegionEdges(t, fx.rel, "box-ie", "", "eu-west-1")
		putRegionEdges(t, fx.rel, "box-uk", "uk", "eu-west-2")
		t0 := time.Now()
		for m := 0; m < 24*60; m++ {
			if bump {
				gens.mu.Lock()
				gens.gen++
				gens.mu.Unlock()
			}
			fx.srv.refreshRegionNames(ctx, gens, t0.Add(time.Duration(m)*time.Minute))
		}
		return cs.counts()
	}
	quiet := &fakeGens{gen: 1, ok: true}
	if lists, gets := day(quiet, false); lists < 44 || lists > 54 || gets != 2*lists {
		t.Fatalf("a quiet day: %d listings and %d GETs, want 44 to 54 listings (48 with no jitter), two GETs each", lists, gets)
	}
	if len(quiet.scopes) != 1 || quiet.scopes[regionNamesScope] == 0 || regionNamesScope != "control/edges" {
		t.Fatalf("the map asked the index for %v, want control/edges alone", quiet.scopes)
	}
	// Busy: the generation moves every minute, so a read every 10 minutes:
	// 144, and never the backstop's 48.
	if lists, gets := day(&fakeGens{ok: true}, true); lists < 140 || lists > 145 || gets != 2*lists {
		t.Fatalf("a busy day: %d listings and %d GETs, want 140 to 145 listings, two GETs each", lists, gets)
	}

	// A generation change reaches the labels at the floor.
	fx := newConsoleFixture(t)
	fx.srv.cfg.HomeRegion = "ie"
	putRegionEdges(t, fx.rel, "box-uk", "uk", "eu-west-2")
	gens := &fakeGens{gen: 7, ok: true}
	t0 := time.Now()
	fx.srv.refreshRegionNames(ctx, gens, t0)
	putRegionEdges(t, fx.rel, "box-au", "au", "ap-southeast-2")
	gens.mu.Lock()
	gens.gen = 8
	gens.mu.Unlock()
	fx.srv.refreshRegionNames(ctx, gens, t0.Add(9*time.Minute))
	if got := regionlabel.ForCode("au", "ie", fx.srv.regionNames()).Text; got != "au" {
		t.Fatalf("inside the floor the new box is already read: %q", got)
	}
	fx.srv.refreshRegionNames(ctx, gens, t0.Add(10*time.Minute))
	if got := regionlabel.ForCode("au", "ie", fx.srv.regionNames()).Text; got != "Sydney (au)" {
		t.Fatalf("at the floor after a generation change: %q, want Sydney (au)", got)
	}
}
