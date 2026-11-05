package regionha

import (
	"testing"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/provision"
)

func dutySidecarWorld(w *world, seed int64) *dutyWorld {
	d := newDutyWorld(w, seed)
	h := d.hosts[0]
	rec := provision.SidecarRecord{Schema: 1, Name: "bot", Account: "bab", App: "shop", Host: provision.SidecarHost("bot", "shop", "bab"), Channel: "stable", HA: true, CreatedAt: epoch}
	lifetime, err := provision.SidecarLifetimeEntryOf(rec)
	if err != nil {
		d.fail("invalid sidecar record: %v", err)
		return d
	}
	h.record = provision.DepartureHost{Account: rec.Account, App: rec.App, Host: rec.Host, Kind: provision.SidecarKind, HA: lifetime.HA, Lifetime: lifetime.ID, Placement: rec.Region, Pool: rec.Pool, SidecarPlacement: provision.PlacementAny}
	return d
}

func dutySidecarRecoveryWitness(w *world, seed int64) {
	d := dutySidecarWorld(w, seed)
	d.marker(0, 0, true)
	d.terminate(0)
	d.advance(250)
	if !d.hosts[0].wake["once"].Delivered {
		d.fail("stamped sidecar lost its synced timer after termination")
	}
	for _, b := range d.boxes[1:] {
		if s := b.scans[0]; s == nil || !s.complete {
			d.fail("stamped sidecar kept departure open after recovery")
		}
	}
}

func dutySidecarPoolWitness(w *world, seed int64) {
	d := dutySidecarWorld(w, seed)
	d.chaos = false
	d.hosts = d.hosts[:1]
	h := d.hosts[0]
	h.record.Pool = "hapair"
	h.lock = hafresh.View{Absent: true}
	// Find the actual raw HRW winner, then make only it shared-only.
	refs := []string{}
	for _, b := range d.boxes {
		refs = append(refs, b.self.Ref)
	}
	var rawWinner *dutyBox
	for _, b := range d.boxes {
		in := activator.DutyInput{HA: true, Host: h.record.Host, Lifetime: h.record.Lifetime, Self: b.self, ViewKnown: true, Eligible: refs, Observed: &h.lock}
		if activator.DecideDuty(in) == activator.DutyAttempt {
			rawWinner = b
		}
		b.local[0] = map[string]dutyTimer{"once": h.wake["once"]}
	}
	if rawWinner == nil {
		d.fail("no raw HRW winner")
		return
	}
	rawWinner.pools = []string{""}
	rawWinner.servedPools = []byte(`[""]`)
	d.now = 90
	d.deliver(rawWinner)
	if h.wake["once"].Delivered {
		d.fail("never-woken hapair sidecar delivered on shared-only raw winner")
	}
	for _, b := range d.boxes {
		if b != rawWinner {
			d.deliver(b)
		}
	}
	if !h.wake["once"].Delivered {
		d.fail("never-woken hapair sidecar not delivered by eligible survivor")
	}
}

func dutyLegacySidecarWitness(w *world, seed int64) {
	d := dutySidecarWorld(w, seed)
	if len(d.boxes) < 3 {
		d.addBox(2)
	}
	// A legacy home sidecar blocks the home departure, not a different scope.
	d.hosts = append(d.hosts, &dutyHost{record: provision.DepartureHost{Host: provision.SidecarHost("old", "shop", "bab"), Kind: provision.SidecarKind}, lock: hafresh.View{Absent: true}})
	d.boxes[1].placement = "other"
	d.marker(0, 0, true)
	d.terminate(0)
	d.terminate(1)
	d.advance(300)
	for _, b := range d.boxes[2:] {
		if !b.running {
			d.fail("legacy sidecar stopped consumer")
		}
		if s := b.scans[0]; s == nil || s.complete || s.ack {
			d.fail("legacy sidecar counted covered")
		}
		if s := b.scans[1]; s == nil || !s.complete {
			d.fail("legacy sidecar blocked unrelated departure")
		}
	}
	if !d.hosts[0].wake["once"].Delivered {
		d.fail("legacy sidecar blocked stamped sidecar delivery")
	}
}

func TestI6SidecarDuties(t *testing.T) {
	for _, tc := range []struct {
		name string
		run  func(*world, int64)
	}{
		{"stamped-synced-timer-after-termination", dutySidecarRecoveryWitness},
		{"never-woken-hapair-excludes-shared-raw-winner", dutySidecarPoolWitness},
		{"legacy-blocks-only-its-departure", dutyLegacySidecarWitness},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWitness()
			tc.run(w, 7)
			if len(w.violations) > 0 {
				t.Fatal(w.violations)
			}
		})
	}
}

func TestI6SidecarPoolEvidence(t *testing.T) {
	for _, tc := range []struct {
		name, raw, pool string
		want            bool
	}{
		{"absent", "", "hapair", false}, {"null", "null", "hapair", false},
		{"empty", "[]", "", false}, {"explicit-shared", `[""]`, "", true},
		{"named", `["hapair"]`, "hapair", true}, {"shared-only", `[""]`, "hapair", false},
		{"malformed", `[null,"hapair"]`, "hapair", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := dutySidecarWorld(newWitness(), 7)
			h, b := d.hosts[0], d.boxes[0]
			h.record.Pool = tc.pool
			b.servedPools = []byte(tc.raw)
			if got := dutyEligible(h.record, b); got != tc.want {
				t.Fatalf("eligible=%v want %v", got, tc.want)
			}
		})
	}
}
