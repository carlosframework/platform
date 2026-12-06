package edge

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

func TestBackhaulSuspectBounds(t *testing.T) {
	m := &homeMap{}
	now := time.Now()
	m.markBackhaulSuspect("first", now)
	if !m.backhaulSuspect("first", now.Add(60*time.Second-time.Nanosecond)) {
		t.Fatal("suspect expired before 60 seconds")
	}
	if m.backhaulSuspect("first", now.Add(60*time.Second)) {
		t.Fatal("suspect survived exact 60-second boundary")
	}
	for i := 0; i < 50_000; i++ {
		m.markBackhaulSuspect(fmt.Sprint(i), now.Add(time.Duration(i)))
	}
	m.markBackhaulSuspect("0", now.Add(time.Second))
	m.markBackhaulSuspect("extra", now.Add(2*time.Second))
	if len(m.backhaulSuspects) != 50_000 || m.backhaulSuspect("1", now) || !m.backhaulSuspect("0", now) {
		t.Fatal("suspect cap or refresh eviction order changed")
	}
}

func TestBackhaulSuspectConcurrent(t *testing.T) {
	m := &homeMap{}
	now := time.Now()
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				ref := fmt.Sprint(j)
				m.markBackhaulSuspect(ref, now)
				m.backhaulSuspect(ref, now)
				m.backhaulSuspect(ref, now.Add(time.Minute))
			}
		}()
	}
	wg.Wait()
	if len(m.backhaulSuspects) > 200 {
		t.Fatal("suspect map grew beyond distinct references")
	}
}

func TestBackhaulFallbackWildcardAuthority(t *testing.T) {
	store := release.NewDirStore(t.TempDir())
	for _, ref := range []string{"annie", "betty", "closed"} {
		admitted, app, stamp := true, "shop", 0
		if ref == "closed" {
			admitted, app, stamp = false, "other", 100
		}
		putJSON(t, store, "control/edges/"+ref+".json", fmt.Sprintf(`{"v":1,"box":%q,"eip":"127.0.0.1","region":"eu","placement":"p","data_bucket":"data","secrets_key_fp":"fp","box_role":"serve","admitted":%t,"drained":false,"generation":%q,"hosts":{"*.test":{"role":"home","account":"acct","app":%q,"stamp":%d}}}`, ref, admitted, time.Now().Format(time.RFC3339Nano), app, stamp))
	}
	m := newHomeMap(store, "sender")
	refreshHomeMap(t, m)
	if _, ref, ok := m.Home("app.test"); !ok || ref != "annie" {
		t.Fatalf("normal home=%s %t", ref, ok)
	}
	if _, ref, ok := m.backhaulAlternative("app.test", "annie", backhaulOwnerOf(m.resolveName("app.test", nil, false).Authority), time.Now()); !ok || ref != "betty" {
		t.Fatalf("alternate=%s %t, want betty under original wildcard owner", ref, ok)
	}
}

// TestFleetAlternativeIgnoresHolderChecks (hub HA spec §3.3, alternatives):
// for a fleet claim, another claimant is a valid alternative when its file
// is in the failed box's region, says fleet_serving and has an address. The
// tenant-holder checks (admission, a fresh headroom generation, the data
// bucket) do not apply, so a booting hub with no headroom record is chosen.
// A claimant in another region never is. The same files without the fleet
// mark still give no alternative: holder checks apply to every other claim.
func TestFleetAlternativeIgnoresHolderChecks(t *testing.T) {
	const host = "shop.test"
	file := func(box, eip, region, admission, entry string) string {
		return fmt.Sprintf(`{"v":1,"box":%q,"eip":%q,"region":%q,"placement":"p",%s,"fleet_serving":true,"hosts":{%q:{"role":"home","account":"acct","app":"shop"%s}}}`,
			box, eip, region, admission, host, entry)
	}
	const serving = `"box_role":"serve","admitted":true,"drained":false`
	const booting = `"box_role":"booting","admitted":false,"drained":false`
	world := func(t *testing.T, mark string, boxes ...string) *homeMap {
		store := release.NewDirStore(t.TempDir())
		for _, b := range boxes {
			switch b {
			case "hub-a":
				putJSON(t, store, "control/edges/hub-a.json", file("hub-a", "192.0.2.1", "eu", serving, mark))
			case "hub-b":
				putJSON(t, store, "control/edges/hub-b.json", file("hub-b", "192.0.2.2", "eu", booting, mark))
			case "hub-z":
				// Another region.
				putJSON(t, store, "control/edges/hub-z.json", file("hub-z", "192.0.2.3", "us", serving, mark))
			}
		}
		m := newHomeMap(store, "sender")
		refreshHomeMap(t, m)
		return m
	}
	alternative := func(m *homeMap, failed string) (string, bool) {
		_, ref, ok := m.backhaulAlternative(host, failed, backhaulOwnerOf(m.resolveName(host, nil, false).Authority), time.Now())
		return ref, ok
	}
	t.Run("fleet claim", func(t *testing.T) {
		m := world(t, `,"fleet":true`, "hub-a", "hub-b")
		if _, ref, ok := m.Home(host); !ok || ref != "hub-a" {
			t.Fatalf("home = %s %v, want hub-a", ref, ok)
		}
		if ref, ok := alternative(m, "hub-a"); !ok || ref != "hub-b" {
			t.Fatalf("alternative = %s %v, want the booting hub-b", ref, ok)
		}
	})
	t.Run("fleet claim, another region", func(t *testing.T) {
		// hub-z, in another region, is never the alternative: not beside
		// the booting hub-b, and not alone.
		m := world(t, `,"fleet":true`, "hub-a", "hub-b", "hub-z")
		if ref, ok := alternative(m, "hub-a"); !ok || ref != "hub-b" {
			t.Fatalf("alternative = %s %v, want hub-b, in hub-a's region", ref, ok)
		}
		m = world(t, `,"fleet":true`, "hub-a", "hub-z")
		if _, ref, ok := m.Home(host); !ok || ref != "hub-a" {
			t.Fatalf("home = %s %v, want hub-a", ref, ok)
		}
		if ref, ok := alternative(m, "hub-a"); ok {
			t.Fatalf("alternative = %s, want none outside hub-a's region", ref)
		}
	})
	t.Run("ordinary claim", func(t *testing.T) {
		m := world(t, ``, "hub-a", "hub-b")
		if _, ref, ok := m.Home(host); !ok || ref != "hub-a" {
			t.Fatalf("home = %s %v, want hub-a", ref, ok)
		}
		if ref, ok := alternative(m, "hub-a"); ok {
			t.Fatalf("alternative = %s, want none (holder checks apply)", ref)
		}
	})
}
