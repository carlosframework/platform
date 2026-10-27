//go:build linux

package layout

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/registry"
)

const rootfsHost = "shop.example.com"

// addRootfsRow adds a resident rootfs row at mode's endpoint, with a
// database file there that the pass must leave as it is.
func addRootfsRow(t *testing.T, p *Pass, h, runtime string, mode Mode) Endpoint {
	t.Helper()
	at := endpoints(t, p, h, mode)
	if err := os.MkdirAll(filepath.Dir(at.DB), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(at.DB, []byte("db "+h), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := p.Registry.Upsert(registry.Route{Host: h, Kind: "instance", Status: "ready", Runtime: runtime,
		Socket: at.Socket, DBPath: at.DB}); err != nil {
		t.Fatal(err)
	}
	return at
}

func assertRootfsKept(t *testing.T, p *Pass, f *fakeFence, h string, at Endpoint, r Result) {
	t.Helper()
	if r.Outcome != "kept" || r.Reason != "rootfs instances are always nested" {
		t.Errorf("%s: result %+v, want kept: rootfs instances are always nested", h, r)
	}
	if got := rowAt(t, p, h); got != at {
		t.Errorf("%s row moved: %+v, want %+v", h, got, at)
	}
	if b, err := os.ReadFile(at.DB); err != nil || string(b) != "db "+h {
		t.Errorf("%s db: %q %v", h, b, err)
	}
	if JournalPresent(p.DataDir, h) {
		t.Errorf("%s has a journal", h)
	}
	if f.fences[h] != 0 {
		t.Errorf("%s was fenced", h)
	}
}

// TestPassNeverMovesRootfsRows: a rootfs instance is always nested
// (anti-goal §2), and ActivatorManaged now names a resident, so the pass
// keeps every rootfs row where it is, in both modes: no fence, no journal,
// no file or row moved. An unknown runtime is fixed and inert and is kept
// the same way. The binary rows beside it still converge.
func TestPassNeverMovesRootfsRows(t *testing.T) {
	p, f := box(t)
	at := addRootfsRow(t, p, rootfsHost, registry.RuntimeRootfsV1, ModeNested)
	unknownAt := addRootfsRow(t, p, "later.example.com", "rootfs-v9", ModeNested)

	out := byHost(t, p.Converge(context.Background(), ModeFlat))
	assertRootfsKept(t, p, f, rootfsHost, at, out[rootfsHost])
	assertRootfsKept(t, p, f, "later.example.com", unknownAt, out["later.example.com"])
	if out[host].Outcome != "unchanged" {
		t.Errorf("binary row %s in flat mode: %+v, want unchanged", host, out[host])
	}

	out = byHost(t, p.Converge(context.Background(), ModeNested))
	assertRootfsKept(t, p, f, rootfsHost, at, out[rootfsHost])
	if out[host].Outcome != "migrated" {
		t.Errorf("binary row %s in nested mode: %+v, want migrated", host, out[host])
	}

	// A rootfs row found at the flat paths (never minted so, but a row
	// the pass is shown) is not moved to nested either.
	p2, f2 := box(t)
	flatAt := addRootfsRow(t, p2, rootfsHost, registry.RuntimeRootfsV1, ModeFlat)
	out = byHost(t, p2.Converge(context.Background(), ModeNested))
	assertRootfsKept(t, p2, f2, rootfsHost, flatAt, out[rootfsHost])
}

// TestRestoreHoldNeverHoldsARootfsRow: a hold marker naming a rootfs host
// (the pass never writes one, but the marker is a file anyone with the
// agent's uid can write) restores no hold: no fence, the marker dropped,
// the result kept. recheck refuses the host the same way.
func TestRestoreHoldNeverHoldsARootfsRow(t *testing.T) {
	p, f := box(t)
	addRootfsRow(t, p, rootfsHost, registry.RuntimeRootfsV1, ModeFlat)
	if err := writeHoldMarker(p.DataDir, rootfsHost, "planted", time.Now()); err != nil {
		t.Fatal(err)
	}
	r := byHost(t, p.RestoreHolds(context.Background(), ModeNested))[rootfsHost]
	if r.Outcome != "kept" || r.Reason != "rootfs instances are always nested" {
		t.Errorf("restore: %+v, want kept", r)
	}
	if f.fences[rootfsHost] != 0 {
		t.Error("a hold marker fenced a rootfs row")
	}
	if _, held := p.Held(rowOf(t, p, rootfsHost)); held {
		t.Error("a rootfs row is held")
	}
	if _, err := os.Lstat(filepath.Join(p.DataDir, "layout", rootfsHost+".hold")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the marker survived: %v", err)
	}

	routes, err := p.Registry.List()
	if err != nil {
		t.Fatal(err)
	}
	if reason, plantable := p.recheck(rootfsHost, routes); reason != "rootfs instances are always nested" || plantable {
		t.Errorf("recheck = %q, %v; want the rootfs refusal, not plantable", reason, plantable)
	}
	if _, err := os.Lstat(filepath.Dir(endpoints(t, p, rootfsHost, ModeNested).DB)); err == nil {
		t.Error("recheck made the rootfs host's instance directory")
	}
}

// rowOf is host's row as the registry has it now.
func rowOf(t *testing.T, p *Pass, h string) registry.Route {
	t.Helper()
	rt, err := p.Registry.Get(h)
	if err != nil || rt == nil {
		t.Fatalf("row %s: %v %v", h, rt, err)
	}
	return *rt
}

// remint replaces host's row with a new life carrying runtime, at the same
// paths, as a delete and a fresh mint would.
func remint(t *testing.T, p *Pass, h, runtime string) {
	t.Helper()
	at := rowAt(t, p, h)
	if err := p.Registry.Delete(h); err != nil {
		t.Fatal(err)
	}
	if err := p.Registry.Upsert(registry.Route{Host: h, Kind: "instance", Status: "ready", Runtime: runtime,
		Socket: at.Socket, DBPath: at.DB}); err != nil {
		t.Fatal(err)
	}
}

// assertLetGo checks the layout machinery let a row with a runtime go: the
// result kept, no journal left, the row and its database where they were,
// no fence of the pass's left installed, nothing held, and the activator's
// classification not fenced, so the host wakes as it would with no
// journal at all.
func assertLetGo(t *testing.T, p *Pass, f *fakeFence, h string, at Endpoint, db string, r Result) {
	t.Helper()
	if r.Outcome != "kept" || r.Reason != "rootfs instances are always nested" {
		t.Errorf("%s: result %+v, want kept: rootfs instances are always nested", h, r)
	}
	if JournalPresent(p.DataDir, h) {
		t.Errorf("%s: a layout journal is still there", h)
	}
	if got := rowAt(t, p, h); got != at {
		t.Errorf("%s row moved: %+v, want %+v", h, got, at)
	}
	if b, err := os.ReadFile(db); err != nil || string(b) != "db "+h {
		t.Errorf("%s db: %q %v", h, b, err)
	}
	if f.fences[h] != 0 {
		t.Errorf("%s left fenced at %d", h, f.fences[h])
	}
	if _, kept := p.keptFence(h); kept {
		t.Errorf("%s: the pass still records a kept fence", h)
	}
	if _, held := p.Held(rowOf(t, p, h)); held {
		t.Errorf("%s is held", h)
	}
	routes, err := p.Registry.List()
	if err != nil {
		t.Fatal(err)
	}
	if l, why := p.Classify(rowOf(t, p, h), routes); l == activator.LayoutFenced {
		t.Errorf("%s classifies fenced: %s", h, why)
	}
}

// nestedHostWithRuntime moves box's binary host to nested for real, so a
// flat-mode journal forged for it is one recovery would honour, then gives
// its row runtime, at the same paths. It returns the row's endpoint and
// where the database file sits (the raw instance directory).
func nestedHostWithRuntime(t *testing.T, p *Pass, runtime string) (Endpoint, string) {
	t.Helper()
	if r := byHost(t, p.Converge(context.Background(), ModeNested))[host]; r.Outcome != "migrated" {
		t.Fatalf("setup: %+v", r)
	}
	if runtime != "" {
		remint(t, p, host, runtime)
	}
	at := rowAt(t, p, host)
	return at, filepath.Join(rawInstanceDir(p.DataDir, host), filepath.Base(at.DB))
}

// runVia runs recovery the way via names: Recover, or Converge's own
// recovery toward flat or nested.
func runVia(t *testing.T, p *Pass, via string) map[string]Result {
	t.Helper()
	switch via {
	case "Recover":
		return byHost(t, p.Recover(context.Background(), ModeNested))
	case "Converge flat":
		return byHost(t, p.Converge(context.Background(), ModeFlat))
	default:
		return byHost(t, p.Converge(context.Background(), ModeNested))
	}
}

var (
	runtimes = []string{registry.RuntimeRootfsV1, "rootfs-v9"}
	vias     = []string{"Recover", "Converge flat", "Converge nested"}
)

func assertNeverFenced(t *testing.T, f *fakeFence, h string) {
	t.Helper()
	for _, e := range f.events {
		if e == "fence "+h {
			t.Errorf("%s was fenced and stopped: %v", h, f.events)
		}
	}
}

// TestRecoveryLetsAJournalNamingARootfsRowGo (task 5 fix rounds 1 and 2,
// Astra 3): a valid flat-mode journal planted for a nested host with a
// runtime (anyone with the agent's uid can write one) must not stop it,
// move its database or rewrite its row flat, through Recover or Converge's
// own recovery, for rootfs-v1 and an unknown runtime alike. The journal is
// removed unread and the host is never fenced.
func TestRecoveryLetsAJournalNamingARootfsRowGo(t *testing.T) {
	for _, runtime := range runtimes {
		for _, via := range vias {
			t.Run(runtime+" "+via, func(t *testing.T) {
				p, f := box(t)
				at, db := nestedHostWithRuntime(t, p, runtime)
				forgeFlatJournal(t, p, host)
				f.events = nil
				assertLetGo(t, p, f, host, at, db, runVia(t, p, via)[host])
				assertNeverFenced(t, f, host)
			})
		}
	}
}

// TestUnreadableJournalsNeverFenceARootfsRow (task 5 round 2, Astra P1): a
// malformed journal or `{}` at a runtime row's journal path fences
// nothing, before any pass runs (the activator's Classify does not read it)
// and after one (the pass removes it unread). For a binary row the same
// files behave as on main: refused, kept, and the host classified fenced.
func TestUnreadableJournalsNeverFenceARootfsRow(t *testing.T) {
	for name, body := range map[string]string{"malformed": "{not json", "empty object": "{}"} {
		plant := func(t *testing.T, p *Pass) {
			t.Helper()
			if err := os.MkdirAll(journalDir(p.DataDir), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(journalDir(p.DataDir), host+".json"), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		for _, runtime := range runtimes {
			for _, via := range vias {
				t.Run(name+" "+runtime+" "+via, func(t *testing.T) {
					p, f := box(t)
					at, db := nestedHostWithRuntime(t, p, runtime)
					plant(t, p)
					routes, err := p.Registry.List()
					if err != nil {
						t.Fatal(err)
					}
					if l, why := p.Classify(rowOf(t, p, host), routes); l == activator.LayoutFenced {
						t.Errorf("before any pass the %s journal fences the row: %s", name, why)
					}
					f.events = nil
					assertLetGo(t, p, f, host, at, db, runVia(t, p, via)[host])
					assertNeverFenced(t, f, host)
				})
			}
		}
		t.Run(name+" binary, as on main", func(t *testing.T) {
			p, f := box(t)
			nestedHostWithRuntime(t, p, "")
			plant(t, p)
			f.events = nil
			r := byHost(t, p.Recover(context.Background(), ModeNested))[host]
			if r.Outcome != "refused" || !strings.Contains(r.Reason, "not acting") {
				t.Errorf("binary row: %+v, want refused, not acting", r)
			}
			if !JournalPresent(p.DataDir, host) {
				t.Error("binary row: the journal was removed")
			}
			routes, _ := p.Registry.List()
			if l, _ := p.Classify(rowOf(t, p, host), routes); l != activator.LayoutFenced {
				t.Errorf("binary row classifies %s, want fenced", l)
			}
			assertNeverFenced(t, f, host)
		})
	}
}

// TestAKeptFenceIsLetGoWhenTheRowIsRemintedWithARuntime (task 5 round 2,
// Astra P1): after a failed handover the pass keeps its fence and the
// journal at done. If the host name is then minted again with a runtime,
// the next pass lifts the fence it kept, removes the journal unread and
// moves nothing, for rootfs-v1 and an unknown runtime alike.
func TestAKeptFenceIsLetGoWhenTheRowIsRemintedWithARuntime(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores the directory mode this test relies on")
	}
	for _, runtime := range runtimes {
		for _, via := range vias {
			t.Run(runtime+" "+via, func(t *testing.T) {
				p, f := box(t)
				crashedRevert(t, p)
				dir := journalDir(p.DataDir)
				calls := 0
				p.Serialize = func(fn func()) {
					calls++
					if calls == 2 {
						if err := os.Chmod(dir, 0o500); err != nil {
							t.Fatal(err)
						}
						defer os.Chmod(dir, 0o700)
					}
					fn()
				}
				first := byHost(t, p.Recover(context.Background(), ModeNested))[host]
				if !strings.Contains(first.Reason, "held by this pass after a failed handover") || f.fences[host] == 0 {
					t.Fatalf("setup: %+v, fence %d", first, f.fences[host])
				}
				p.Serialize = nil
				remint(t, p, host, runtime)
				at := rowAt(t, p, host)
				f.events = nil
				assertLetGo(t, p, f, host, at, at.DB, runVia(t, p, via)[host])
				assertNeverFenced(t, f, host)
			})
		}
	}
}

// TestAnotherOperationsFenceIsLeftAlone: what the layout machinery lets go
// for a row with a runtime is its own. A fence of another operation (an
// instance move's cut) at the host is not the pass's, and stays.
func TestAnotherOperationsFenceIsLeftAlone(t *testing.T) {
	p, f := box(t)
	at, db := nestedHostWithRuntime(t, p, registry.RuntimeRootfsV1)
	forgeFlatJournal(t, p, host)
	f.fences = map[string]uint64{host: 42}
	r := byHost(t, p.Recover(context.Background(), ModeNested))[host]
	if r.Outcome != "kept" || JournalPresent(p.DataDir, host) {
		t.Errorf("result %+v, journal present %v; want kept and removed", r, JournalPresent(p.DataDir, host))
	}
	if f.fences[host] != 42 {
		t.Errorf("another operation's fence was touched: %d", f.fences[host])
	}
	if got := rowAt(t, p, host); got != at {
		t.Errorf("row moved: %+v", got)
	}
	if b, err := os.ReadFile(db); err != nil || string(b) != "db "+host {
		t.Errorf("db: %q %v", b, err)
	}
}

// TestRecoveryRechecksTheRuntimeUnderTheFence: a row that has a runtime by
// the time the pass holds its fence (a new life minted while the journal
// waited) is let go the same way on the refreshed row, and the fence is
// lifted.
func TestRecoveryRechecksTheRuntimeUnderTheFence(t *testing.T) {
	p, f := box(t)
	at, db := nestedHostWithRuntime(t, p, "")
	forgeFlatJournal(t, p, host)
	f.events = nil
	f.onFence = func(h string) {
		if h == host {
			remint(t, p, h, registry.RuntimeRootfsV1)
		}
	}
	r := byHost(t, p.Recover(context.Background(), ModeNested))[host]
	assertLetGo(t, p, f, host, at, db, r)
	if !strings.Contains(strings.Join(f.events, " "), "fence "+host) {
		t.Fatalf("the binary row was let go before the fence (%v): this test proves nothing about the recheck", f.events)
	}
}
