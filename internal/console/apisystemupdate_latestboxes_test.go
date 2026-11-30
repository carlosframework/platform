package console

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// The resolved-latest floor reads the boxes too (hunt H3-M9): a channel never
// promoted has no pointer, but its boxes still run a release, and an unsigned
// latest.txt below it must not move them back. Only boxes on the channel
// count. The highest release the boxes run goes through (it moves no box
// back; lower boxes still roll up to it); a newer one rolls; a typed
// --version below them is still the operator's deliberate step back.
func TestResolvedLatestFloorReadsTheChannelsBoxes(t *testing.T) {
	fx := newConsoleFixture(t)
	feed := newHuntFeed(t, fx)
	for _, v := range []string{"v0.30.0", "v0.30.1", "v0.30.2"} {
		feed.publish(v, map[string][]byte{"carlos-linux-arm64": []byte("ELF " + v + " arm64")})
	}
	seedFlatBox(t, fx, "ie", "linux-arm64", "canary", "v0.30.1")
	seedFlatBox(t, fx, "us", "linux-arm64", "canary", "v0.30.0")
	seedFlatBox(t, fx, "de", "linux-arm64", "stable", "v0.31.0") // another channel: no floor for canary
	owner := cliToken(t, fx, "paul@keymail.dev", "code-hunt-m9b")
	ctx := context.Background()
	pointer := func() string {
		p, _, err := release.GetSystemPointer(ctx, fx.rel, fx.pub, "router", "canary")
		if err != nil {
			return ""
		}
		return p.Current.Version
	}

	// Below the highest canary box, resolved by the console or confirmed by
	// the CLI: refused, and nothing is written.
	feed.setLatest("v0.30.0")
	for _, body := range []map[string]any{
		{"channel": "canary", "spread": "0s"},
		{"channel": "canary", "version": "v0.30.0", "latest": true, "spread": "0s"},
	} {
		job := huntUpdate(t, fx, owner, body)
		e, _ := job["error"].(string)
		if !strings.Contains(e, "v0.30.0, below the v0.30.1 that box ie on canary already runs") || !strings.Contains(e, "--version") {
			t.Fatalf("latest below the boxes (%v) = %q", body, e)
		}
		if v := pointer(); v != "" {
			t.Fatalf("a refused latest wrote router/canary = %s", v)
		}
	}

	// The release the highest box already runs: no box moves back, allowed.
	feed.setLatest("v0.30.1")
	if job := huntUpdate(t, fx, owner, map[string]any{"channel": "canary", "spread": "0s"}); job["error"] != "" {
		t.Fatalf("latest equal to the boxes: %v", job)
	}
	if v := pointer(); v != "v0.30.1" {
		t.Fatalf("pointer = %q, want v0.30.1", v)
	}

	// Typed, an older release is the operator's choice, boxes or not.
	if job := huntUpdate(t, fx, owner, map[string]any{"channel": "canary", "version": "v0.30.0", "spread": "0s"}); job["error"] != "" {
		t.Fatalf("a typed --version step back was refused: %v", job)
	}
	if v := pointer(); v != "v0.30.0" {
		t.Fatalf("pointer after the typed step back = %q", v)
	}

	// The pointer's own release again, while box ie still runs v0.30.1 (its
	// step back has not happened, or failed its gate and restored v0.30.1):
	// a re-promote stamps a new PromotedAt, which a box reads as a fresh
	// attempt, so an unsigned latest must not authorize it (H3-M9 round 1).
	feed.setLatest("v0.30.0")
	for _, body := range []map[string]any{
		{"channel": "canary", "spread": "0s"},
		{"channel": "canary", "version": "v0.30.0", "latest": true, "spread": "0s"},
	} {
		p0, _, _ := release.GetSystemPointer(ctx, fx.rel, fx.pub, "router", "canary")
		job := huntUpdate(t, fx, owner, body)
		if e, _ := job["error"].(string); !strings.Contains(e, "v0.30.0, below the v0.30.1 that box ie on canary already runs") {
			t.Fatalf("latest equal to the pointer, a box still above it (%v) = %q", body, e)
		}
		if p1, _, _ := release.GetSystemPointer(ctx, fx.rel, fx.pub, "router", "canary"); !p1.PromotedAt.Equal(p0.PromotedAt) {
			t.Fatalf("a refused re-promote restamped the pointer: %s -> %s", p0.PromotedAt, p1.PromotedAt)
		}
	}

	// A newer latest rolls.
	feed.setLatest("v0.30.2")
	if job := huntUpdate(t, fx, owner, map[string]any{"channel": "canary", "spread": "0s"}); job["error"] != "" {
		t.Fatalf("a newer latest: %v", job)
	}
	if v := pointer(); v != "v0.30.2" {
		t.Fatalf("pointer = %q, want v0.30.2", v)
	}
}

// incompleteWant is the refusal of a resolved latest when a box report on
// the channel's inventory could not be read (H3-M9 round 1).
const incompleteWant = "could not read every box report (%s), so there is no telling whether %s would move a box on %s back; a resolved latest needs all of them. To promote it anyway name the release with --version"

// A box report the console cannot read is missing evidence, and missing
// evidence never lowers the floor (H3-M9 round 1): the unreadable report
// may be the box running the highest release. A platform report and a
// fleet report, each under both request forms, are refused; nothing is
// written. A typed --version still goes through.
func TestResolvedLatestFloorRefusesAnIncompleteInventory(t *testing.T) {
	fx := newConsoleFixture(t)
	feed := newHuntFeed(t, fx)
	feed.publish("v0.32.0", map[string][]byte{"carlos-linux-arm64": []byte("ELF v0.32.0 arm64")})
	feed.setLatest("v0.32.0")
	seedFlatBox(t, fx, "us", "linux-arm64", "canary", "v0.32.0")
	seedFlatBox(t, fx, "ie", "linux-arm64", "canary", "v0.32.1")
	reg := openTestReg(t, fx)
	t.Cleanup(func() { reg.Close() })
	if err := reg.UpsertFleet(registry.Fleet{Name: "pi", Account: fx.sqid, Bucket: "pi-bucket"}); err != nil {
		t.Fatal(err)
	}
	if err := reg.AddFleetBox(registry.FleetBox{Fleet: "pi", Label: "a", TokenHash: strings.Repeat("a", 64)}); err != nil {
		t.Fatal(err)
	}
	b := status.CollectBox(nil, status.Probes{Release: "v0.32.1", Platform: "linux-arm64", SystemChannel: "canary", Layout: &status.LayoutReport{Mode: "flat"}}, time.Now())
	b.Label = "a"
	if err := status.WriteBox(context.Background(), release.NewPrefixStore(fx.rel, "fleets/pi/"), b); err != nil {
		t.Fatal(err)
	}
	ds := fx.rel.(*deletableStore)
	owner := cliToken(t, fx, "paul@keymail.dev", "code-hunt-m9c")
	for unreadable, where := range map[string]string{"status/boxes/ie.json": "platform reports: 2 listed", "fleets/pi/status/boxes/a.json": "fleet pi reports: 1 listed"} {
		// The other v0.32.1 box is moved off canary, so the unreadable one
		// is the only evidence above v0.32.0.
		for _, k := range []string{"status/boxes/ie.json", "fleets/pi/status/boxes/a.json"} {
			if k == unreadable {
				continue
			}
			ds.setGetHook(nil)
			raw, etag, err := fx.rel.Get(context.Background(), k)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := fx.rel.Put(context.Background(), k, []byte(strings.Replace(string(raw), `"canary"`, `"stable"`, 1)), etag); err != nil {
				t.Fatal(err)
			}
		}
		ds.setGetHook(func(_ context.Context, key string) error {
			if key == unreadable {
				return errors.New("injected read failure")
			}
			return nil
		})
		for _, body := range []map[string]any{
			{"channel": "canary", "spread": "0s"},
			{"channel": "canary", "version": "v0.32.0", "latest": true, "spread": "0s"},
		} {
			job := huntUpdate(t, fx, owner, body)
			if e, _ := job["error"].(string); e != fmt.Sprintf(incompleteWant, where, "v0.32.0", "canary") {
				t.Fatalf("%s unreadable, %v = %q", unreadable, body, e)
			}
			if _, _, err := release.GetSystemPointer(context.Background(), fx.rel, fx.pub, "router", "canary"); err == nil {
				t.Fatalf("%s unreadable: a refused latest wrote router/canary", unreadable)
			}
		}
		// Put the moved box back on canary for the next round.
		ds.setGetHook(nil)
		for _, k := range []string{"status/boxes/ie.json", "fleets/pi/status/boxes/a.json"} {
			raw, etag, err := fx.rel.Get(context.Background(), k)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := fx.rel.Put(context.Background(), k, []byte(strings.Replace(string(raw), `"stable"`, `"canary"`, 1)), etag); err != nil {
				t.Fatal(err)
			}
		}
	}
	// Typed, the operator's choice needs no inventory.
	ds.setGetHook(func(_ context.Context, key string) error {
		if key == "status/boxes/ie.json" {
			return errors.New("injected read failure")
		}
		return nil
	})
	if job := huntUpdate(t, fx, owner, map[string]any{"channel": "canary", "version": "v0.32.0", "spread": "0s"}); job["error"] != "" {
		t.Fatalf("a typed --version with a report unreadable: %v", job)
	}
}

// A report not rewritten for more than a day still counts (H3-M9 round 1):
// the status listing drops such objects as an optimisation, but a box still
// enrolled may come back and read the channel, so its last release stays a
// floor until it is detached or departs. The object's modification time is
// aged past the horizon, not only its GeneratedAt.
func TestResolvedLatestFloorCountsReportsOlderThanADay(t *testing.T) {
	fx := newConsoleFixture(t)
	feed := newHuntFeed(t, fx)
	feed.publish("v0.30.0", map[string][]byte{"carlos-linux-arm64": []byte("ELF v0.30.0 arm64")})
	feed.setLatest("v0.30.0")
	seedFlatBox(t, fx, "us", "linux-arm64", "canary", "v0.30.0")
	old := time.Now().Add(-3 * 24 * time.Hour)
	b := status.CollectBox(nil, status.Probes{Release: "v0.30.1", Platform: "linux-arm64", SystemChannel: "canary", Layout: &status.LayoutReport{Mode: "flat"}}, old)
	b.Label = "ie"
	if err := status.WriteBox(context.Background(), fx.rel, b); err != nil {
		t.Fatal(err)
	}
	ds := fx.rel.(*deletableStore)
	if err := os.Chtimes(filepath.Join(ds.root, "status", "boxes", "ie.json"), old, old); err != nil {
		t.Fatal(err)
	}
	owner := cliToken(t, fx, "paul@keymail.dev", "code-hunt-m9d")
	for _, body := range []map[string]any{
		{"channel": "canary", "spread": "0s"},
		{"channel": "canary", "version": "v0.30.0", "latest": true, "spread": "0s"},
	} {
		job := huntUpdate(t, fx, owner, body)
		if e, _ := job["error"].(string); !strings.Contains(e, "v0.30.0, below the v0.30.1 that box ie on canary already runs") {
			t.Fatalf("a day-old v0.30.1 report, %v = %q", body, e)
		}
		if _, _, err := release.GetSystemPointer(context.Background(), fx.rel, fx.pub, "router", "canary"); err == nil {
			t.Fatal("a refused latest wrote router/canary")
		}
	}
}

// readCountingStore records, per key, the most bytes any one read of it
// consumed: a Get counts its whole body, an Open what was read through it.
type readCountingStore struct {
	release.Store
	mu   sync.Mutex
	most map[string]int64
}

func (c *readCountingStore) note(key string, n int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if n > c.most[key] {
		c.most[key] = n
	}
}

func (c *readCountingStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	b, etag, err := c.Store.Get(ctx, key)
	c.note(key, int64(len(b)))
	return b, etag, err
}

func (c *readCountingStore) Open(ctx context.Context, key string) (io.ReadCloser, string, error) {
	rc, etag, err := release.OpenObject(ctx, c.Store, key)
	if err != nil {
		return nil, "", err
	}
	return &countingReadCloser{ReadCloser: rc, done: func(n int64) { c.note(key, n) }}, etag, nil
}

type countingReadCloser struct {
	io.ReadCloser
	n    int64
	done func(int64)
}

func (r *countingReadCloser) Read(p []byte) (int, error) {
	n, err := r.ReadCloser.Read(p)
	r.n += int64(n)
	r.done(r.n)
	return n, err
}

// An oversized box report refuses the resolved latest (an incomplete
// inventory) without the floor ever reading it past the box-report cap and
// one byte (H3-M9 round 2): a fleet box writes its own reports, and a read
// that takes a whole object before judging its size is memory a box
// chooses. A platform report and a fleet report, both oversized, are each
// read no further than the cut; the refusal names each prefix and its count.
func TestResolvedLatestFloorReadsOversizedReportsOnlyToTheCap(t *testing.T) {
	fx := newConsoleFixture(t)
	ds := fx.rel.(*deletableStore)
	ds.streams.Store(true)
	reg := openTestReg(t, fx)
	t.Cleanup(func() { reg.Close() })
	if err := reg.UpsertFleet(registry.Fleet{Name: "pi", Account: fx.sqid, Bucket: "pi-bucket"}); err != nil {
		t.Fatal(err)
	}
	const huge = 8 * boxReportCap
	keys := []string{"status/boxes/huge.json", "fleets/pi/status/boxes/huge.json"}
	for _, k := range keys {
		if _, err := fx.rel.Put(context.Background(), k, boxReportOfSize(t, "huge", huge), ""); err != nil {
			t.Fatal(err)
		}
	}
	seedFlatBox(t, fx, "us", "linux-arm64", "canary", "v0.30.0")
	counted := &readCountingStore{Store: fx.srv.cfg.Releases, most: map[string]int64{}}
	fx.srv.cfg.Releases = counted
	_, _, incomplete, err := fx.srv.highestChannelRelease(context.Background(), "canary")
	if err != nil || len(incomplete) != 2 {
		t.Fatalf("an oversized report: incomplete %q, err %v; want both prefixes incomplete", incomplete, err)
	}
	for _, k := range keys {
		if got := counted.most[k]; got == 0 || got > boxReportCap+1 {
			t.Errorf("%s: one read consumed %d bytes of a %d-byte report; want it cut at %d", k, got, huge, boxReportCap+1)
		}
	}
	err = fx.srv.resolvedSystemLatestAllowed(context.Background(), "router", "canary", "v0.30.0")
	if err == nil || !strings.Contains(err.Error(), "platform reports: 2 listed") || !strings.Contains(err.Error(), "fleet pi reports: 1 listed") {
		t.Fatalf("refusal = %v, want each incomplete prefix named with its count", err)
	}
}
