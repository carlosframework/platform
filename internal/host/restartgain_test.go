package host

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// TestFastTickActsOnTheFirstRestartAfterAFreshBoxGainsItsRoute is the G2
// replacement box on dev (2026-11-05), through the production wiring:
// restartSeed and armRestartLegs exactly as fastConvergeLoop calls them,
// fastTick, a real registry and a real store.
//
// The agent arms with an empty registry, reconcile mints the instance a
// moment later, and the fleet stays quiet: no serial bump until somebody
// types `carlos restart --host`. That bump is the first serial move this box
// has seen, so before the gain seed the restart leg met the app for the first
// time on the very move that carried the request, took the request as its
// baseline, and bounced nothing, while every other box cycled.
func TestFastTickActsOnTheFirstRestartAfterAFreshBoxGainsItsRoute(t *testing.T) {
	ctx := context.Background()
	f := newFastFixture(t)
	dd := f.dataDir

	mem := newRestartMemory()
	restartSeed(ctx, f.reg, f.store, dd, mem) // arming: the registry is still empty
	var bounced []string
	bounce := func(h string) bool { bounced = append(bounced, h); return true }
	gain, leg := armRestartLegs(f.reg, f.store, dd, mem, bounce, nil)
	d := f.deps(func() {})
	d.restartLeg, d.restartGain = leg, gain

	now := time.Unix(1762382167, 0)
	fastTick(ctx, d, now) // seeds the serial

	// Reconcile mints the instance off the serial path, two seconds after arming.
	host := "one.example.com"
	if err := f.reg.Upsert(execRoute(host, "bab", "shop")); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	for i := 1; i <= 3; i++ { // quiet fleet: ticks, no serial move
		fastTick(ctx, d, now.Add(time.Duration(i)*2*time.Second))
	}

	askScoped(t, ctx, f.store, "bab", "shop", release.RestartScopeHost, host)
	if err := release.BumpSerial(ctx, f.store, now.Add(time.Hour)); err != nil {
		t.Fatalf("bump serial: %v", err)
	}
	fastTick(ctx, d, now.Add(time.Hour))

	if !slices.Equal(bounced, []string{host}) {
		t.Fatalf("bounced %v after the first narrowed restart, want [%s]: the request was taken as the baseline", bounced, host)
	}
	if _, err := os.Stat(filepath.Join(dd, restartRequestMarker)); err != nil {
		t.Fatalf("no root-pass marker after the request: %v", err)
	}
}

// TestFastTickActsOnTheFirstAppWideRestartAfterAFreshBoxGainsItsRoute is the
// same gap through the app-wide signal: `carlos restart --app` on a quiet
// fleet, with a box that gained the app after arming.
func TestFastTickActsOnTheFirstAppWideRestartAfterAFreshBoxGainsItsRoute(t *testing.T) {
	ctx := context.Background()
	f := newFastFixture(t)
	mem := newRestartMemory()
	restartSeed(ctx, f.reg, f.store, f.dataDir, mem)
	var bounced []string
	gain, leg := armRestartLegs(f.reg, f.store, f.dataDir, mem, func(h string) bool { bounced = append(bounced, h); return true }, nil)
	d := f.deps(func() {})
	d.restartLeg, d.restartGain = leg, gain

	now := time.Unix(1762382167, 0)
	fastTick(ctx, d, now)
	if err := f.reg.Upsert(execRoute("one.example.com", "bab", "shop")); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	fastTick(ctx, d, now.Add(2*time.Second))

	if err := release.TouchRestartGen(ctx, f.store, "bab", "shop"); err != nil {
		t.Fatalf("touch restart gen: %v", err)
	}
	if err := release.BumpSerial(ctx, f.store, now.Add(time.Hour)); err != nil {
		t.Fatalf("bump serial: %v", err)
	}
	fastTick(ctx, d, now.Add(time.Hour))
	if !slices.Equal(bounced, []string{"one.example.com"}) {
		t.Fatalf("bounced %v, want the gained app's instance", bounced)
	}
}

// TestRestartGainSeedNeverOverwritesAnEntry: an app the memory already holds
// keeps its entry even when its object has moved since, because that later
// value is the movement the leg exists to see. Only the app with no entry is
// read and recorded.
func TestRestartGainSeedNeverOverwritesAnEntry(t *testing.T) {
	ctx, s := genKit(t)
	dd := t.TempDir()
	known := []registry.Route{execRoute("a.example.com", "bab", "shop")}
	mem := newRestartMemory()
	restartBaseline(ctx, known, s, dd, mem)
	before := mem.gen[[2]string{"bab", "shop"}]

	if err := release.TouchRestartGen(ctx, s, "bab", "shop"); err != nil {
		t.Fatalf("touch: %v", err)
	}
	both := append(known, execRoute("b.example.com", "bab", "cafe"))
	if n := restartGainSeed(ctx, both, s, dd, mem, time.Now()); n != 1 {
		t.Fatalf("seeded %d apps, want 1 (only the gained one)", n)
	}
	if got := mem.gen[[2]string{"bab", "shop"}]; got != before {
		t.Fatalf("the gain seed overwrote a known app's mark: %q -> %q", before, got)
	}
	if _, ok := mem.scope[[2]string{"bab", "cafe"}]; !ok {
		t.Fatal("the gained app has no narrowed mark")
	}
	var bounced []string
	if !restartRequestLeg(ctx, both, s, dd, func(h string) bool { bounced = append(bounced, h); return true }, nil, mem) {
		t.Fatal("the known app's restart was lost")
	}
	if !slices.Equal(bounced, []string{"a.example.com"}) {
		t.Fatalf("bounced %v, want only the app that was asked", bounced)
	}
}

// TestRestartGainSeedReadsNothingAtRest: with every app in memory a tick
// costs no store read, which is what keeps an idle box at one serial GET per
// tick.
func TestRestartGainSeedReadsNothingAtRest(t *testing.T) {
	ctx, base := genKit(t)
	dd := t.TempDir()
	routes := []registry.Route{execRoute("a.example.com", "bab", "shop")}
	mem := newRestartMemory()
	restartBaseline(ctx, routes, base, dd, mem)
	cs := &countingStore{Store: base}
	if n := restartGainSeed(ctx, routes, cs, dd, mem, time.Now()); n != 0 {
		t.Fatalf("seeded %d apps at rest", n)
	}
	if len(cs.gets) != 0 {
		t.Fatalf("store reads at rest: %v", cs.gets)
	}
}

// TestRestartGainSeedBacksOffAnUnreadableApp: an object that will not read is
// tried again after restartGainRetry, not on every tick, and the half that
// did read is kept.
func TestRestartGainSeedBacksOffAnUnreadableApp(t *testing.T) {
	ctx, base := genKit(t)
	dd := t.TempDir()
	routes := []registry.Route{execRoute("a.example.com", "bab", "shop")}
	fs := &failingKeyStore{Store: base, failKey: release.RestartScopeKey("bab", "shop"), err: errors.New("503 slow down")}
	cs := &countingStore{Store: fs}
	mem := newRestartMemory()
	now := time.Now()
	k := [2]string{"bab", "shop"}

	if n := restartGainSeed(ctx, routes, cs, dd, mem, now); n != 0 {
		t.Fatalf("seeded %d apps with the log unreadable", n)
	}
	if _, ok := mem.gen[k]; !ok {
		t.Fatal("the generation that did read was dropped")
	}
	if _, ok := mem.scope[k]; ok {
		t.Fatal("an unreadable log was recorded")
	}
	reads := cs.gets[release.RestartScopeKey("bab", "shop")]
	restartGainSeed(ctx, routes, cs, dd, mem, now.Add(2*time.Second))
	if got := cs.gets[release.RestartScopeKey("bab", "shop")]; got != reads {
		t.Fatalf("retried inside the back-off: %d reads, want %d", got, reads)
	}

	fs.failKey = ""
	if n := restartGainSeed(ctx, routes, cs, dd, mem, now.Add(restartGainRetry)); n != 1 {
		t.Fatalf("seeded %d apps after the back-off, want 1", n)
	}
	if mem.scope[k] != release.RestartScopeNone {
		t.Fatalf("narrowed mark %q, want none", mem.scope[k])
	}
}

// TestRestartGainSeedKeepsTheHalfItAlreadyHas: an app whose generation was
// recorded and whose request log was not is read again for the log alone. A
// generation that moved in between is a request, and must reach the leg as
// one rather than being re-read into the baseline.
func TestRestartGainSeedKeepsTheHalfItAlreadyHas(t *testing.T) {
	ctx, base := genKit(t)
	dd := t.TempDir()
	routes := []registry.Route{execRoute("a.example.com", "bab", "shop")}
	fs := &failingKeyStore{Store: base, failKey: release.RestartScopeKey("bab", "shop"), err: errors.New("503 slow down")}
	mem := newRestartMemory()
	now := time.Now()
	restartGainSeed(ctx, routes, fs, dd, mem, now) // generation recorded, log not
	k := [2]string{"bab", "shop"}
	before, ok := mem.gen[k]
	if !ok {
		t.Fatal("no generation mark after the first try")
	}

	if err := release.TouchRestartGen(ctx, base, "bab", "shop"); err != nil {
		t.Fatalf("touch: %v", err)
	}
	fs.failKey = ""
	if n := restartGainSeed(ctx, routes, fs, dd, mem, now.Add(restartGainRetry)); n != 1 {
		t.Fatalf("seeded %d apps, want 1", n)
	}
	if mem.gen[k] != before {
		t.Fatalf("the retry re-read the generation into the baseline: %q -> %q", before, mem.gen[k])
	}
	var bounced []string
	if !restartRequestLeg(ctx, routes, fs, dd, func(h string) bool { bounced = append(bounced, h); return true }, nil, mem) {
		t.Fatal("the app-wide request made between the two tries was lost")
	}
	if !slices.Equal(bounced, []string{"a.example.com"}) {
		t.Fatalf("bounced %v", bounced)
	}
}

// TestRestartGainSeedHandlesEachRetryGrantOnce is Astra round 1's P2, both
// rows: an app whose baseline keeps failing on ONE object is retried every
// restartGainRetry, and each retry must not hand over again the grants an
// earlier attempt already handled, from either log. A grant and a restart
// that land between attempts are still new work: the grant is handled once,
// and the restart reaches the leg.
func TestRestartGainSeedHandlesEachRetryGrantOnce(t *testing.T) {
	for _, tc := range []struct {
		name    string
		failKey string
	}{
		{"host-retry log, narrowed log unreadable", release.RestartScopeKey("bab", "shop")},
		{"legacy narrowed log, generation unreadable", release.RestartGenKey("bab", "shop")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, base := genKit(t)
			dd := t.TempDir()
			routes := []registry.Route{execRoute("a.example.com", "bab", "shop")}
			mem, priv := retryMemory(t)
			var retried []string
			mem.retryHost = func(h, b, bk string, e uint64) bool {
				retried = append(retried, fmt.Sprintf("%s %s %d", h, b, e))
				return false
			}
			legacy := tc.failKey == release.RestartGenKey("bab", "shop")
			if legacy {
				legacySignedRetry(t, ctx, base, priv, "bab", "shop", "a.example.com", "v2", "bk", 5)
			} else {
				askRetry(t, ctx, base, priv, "bab", "shop", "a.example.com", "v2", "bk", 5)
			}
			fs := &failingKeyStore{Store: base, failKey: tc.failKey, err: errors.New("503 slow down")}
			now := time.Now()
			restartBaseline(ctx, routes, fs, dd, mem) // arming: one half unreadable
			restartGainSeed(ctx, routes, fs, dd, mem, now)
			restartGainSeed(ctx, routes, fs, dd, mem, now.Add(restartGainRetry))
			if want := []string{"a.example.com v2 5"}; !slices.Equal(retried, want) {
				t.Fatalf("handled %v across three attempts, want %v once", retried, want)
			}

			// New work between attempts: a second grant (host-retry log) and
			// an app-wide restart.
			if !legacy {
				askRetry(t, ctx, base, priv, "bab", "shop", "a.example.com", "v3", "bk", 6)
			}
			if err := release.TouchRestartGen(ctx, base, "bab", "shop"); err != nil {
				t.Fatalf("touch: %v", err)
			}
			fs.failKey = ""
			if n := restartGainSeed(ctx, routes, fs, dd, mem, now.Add(2*restartGainRetry)); n != 1 {
				t.Fatalf("seeded %d apps once the object read, want 1", n)
			}
			var bounced []string
			restartRequestLeg(ctx, routes, fs, dd, func(h string) bool { bounced = append(bounced, h); return true }, nil, mem)
			want := []string{"a.example.com v2 5"}
			if !legacy {
				want = append(want, "a.example.com v3 6")
			}
			if !slices.Equal(retried, want) {
				t.Fatalf("handled %v, want %v (each grant once, the new one included)", retried, want)
			}
			if legacy {
				// The generation was unreadable at the baseline, so its first
				// readable value is the baseline: the touch above is history.
				return
			}
			if !slices.Equal(bounced, []string{"a.example.com"}) {
				t.Fatalf("bounced %v: the app-wide restart made between attempts was lost", bounced)
			}
		})
	}
}

// TestRestartGainSeedLeavesALostPositionToTheLeg is the Astra fix check's
// residual case: the agent holds a narrowed position, the generation will
// not read, and the log grows past its bound so that position falls out of
// it, with a signed legacy retry among the new entries. The scope pass
// reports that log as history, but it is not a first sight for this memory:
// the gain retries must hand nothing over, and the restart leg handles the
// grant exactly once.
func TestRestartGainSeedLeavesALostPositionToTheLeg(t *testing.T) {
	ctx, base := genKit(t)
	dd := t.TempDir()
	host := "a.example.com"
	routes := []registry.Route{execRoute(host, "bab", "shop")}
	mem, priv := retryMemory(t)
	calls := 0
	mem.retryHost = func(string, string, string, uint64) bool { calls++; return false }

	askScoped(t, ctx, base, "bab", "shop", release.RestartScopeHost, host)
	fs := &failingKeyStore{Store: base, failKey: release.RestartGenKey("bab", "shop"), err: errors.New("503 slow down")}
	restartBaseline(ctx, routes, fs, dd, mem) // position recorded, generation not
	if _, ok := mem.scope[[2]string{"bab", "shop"}]; !ok {
		t.Fatal("no narrowed position after the baseline")
	}

	for i := 0; i < 31; i++ {
		askScoped(t, ctx, base, "bab", "shop", release.RestartScopeHost, "other.example.com")
	}
	legacySignedRetry(t, ctx, base, priv, "bab", "shop", host, "v2", "bk", 5)
	askScoped(t, ctx, base, "bab", "shop", release.RestartScopeHost, "other.example.com")

	now := time.Now()
	restartGainSeed(ctx, routes, fs, dd, mem, now)
	restartGainSeed(ctx, routes, fs, dd, mem, now.Add(restartGainRetry))
	if calls != 0 {
		t.Fatalf("the gain seed handled %d grants past a position it already held, want 0 (the leg's)", calls)
	}
	bounce := func(string) bool { return true }
	restartRequestLeg(ctx, routes, fs, dd, bounce, nil, mem)
	restartRequestLeg(ctx, routes, fs, dd, bounce, nil, mem)
	if calls != 1 {
		t.Fatalf("handled the grant %d times in all, want once", calls)
	}
}
