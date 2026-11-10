package edge

import (
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// #724: the home map's two name sets for the cert warm, this box's own
// publication (OwnServedHosts) and every other box's (ServedHosts), leave
// out a custom name whose home box has not seen it pointing, and gain it
// when that box flips the mark. Either flip wakes the warm.
func TestHomeMapServedSetsWaitForDNSPointing(t *testing.T) {
	s := meshTestStore(t)
	own := func(pointing string) {
		putJSON(t, s, "control/edges/annie.json", `{"v":1,"box":"annie","eip":"1.1.1.1","hosts":{
			"app.acct.apps.test":{"role":"home","platform":true},
			"*.catch.example.com":{"role":"home"},
			"cert.example.com":{"role":"wildcard"},
			"shop.example.com":{"role":"home","platform":false,"dns_pointing":`+pointing+`}}}`)
	}
	other := func(pointing string) {
		putJSON(t, s, "control/edges/betty.json", `{"v":1,"box":"betty","eip":"2.2.2.2","hosts":{
			"old.example.net":{"role":"home","alias":true},
			"store.example.net":{"role":"home","platform":false,"dns_pointing":`+pointing+`}}}`)
	}
	own("false")
	other("false")
	m := newHomeMap(s, "annie")
	var woke atomic.Int32
	m.setServedWake(func() { woke.Add(1) })
	refreshHomeMap(t, m)
	waitWoke(t, &woke, 1)

	sets := func() (string, string) {
		return strings.Join(m.OwnServedHosts(), ","), strings.Join(m.ServedHosts(), ",")
	}
	// The apps-domain row carries no mark and is listed (the warm drops it by
	// domain); the wildcard row and the cert-only row are not exact homes.
	// old.example.net carries no mark: a publisher from before it existed.
	if o, r := sets(); o != "app.acct.apps.test" || r != "old.example.net" {
		t.Fatalf("before any flip: own %q, others %q; want app.acct.apps.test and old.example.net", o, r)
	}

	// This box stamps its own route pointing.
	own("true")
	refreshHomeMap(t, m)
	waitWoke(t, &woke, 2)
	if o, r := sets(); o != "app.acct.apps.test,shop.example.com" || r != "old.example.net" {
		t.Fatalf("after the own flip: own %q, others %q", o, r)
	}

	// Betty stamps hers.
	other("true")
	refreshHomeMap(t, m)
	waitWoke(t, &woke, 3)
	if o, r := sets(); o != "app.acct.apps.test,shop.example.com" || r != "old.example.net,store.example.net" {
		t.Fatalf("after betty's flip: own %q, others %q", o, r)
	}

	// Nothing moved: no wake.
	refreshHomeMap(t, m)
	time.Sleep(20 * time.Millisecond)
	if woke.Load() != 3 {
		t.Fatalf("an unchanged refresh woke the warm (%d)", woke.Load())
	}

	// A record that goes away takes the name back out, on either side.
	own("false")
	other("false")
	refreshHomeMap(t, m)
	waitWoke(t, &woke, 4)
	if o, r := sets(); o != "app.acct.apps.test" || r != "old.example.net" {
		t.Fatalf("after both marks cleared: own %q, others %q", o, r)
	}

	// The caller may keep and change what it was handed.
	got := m.OwnServedHosts()
	got[0] = "scribbled"
	if o, _ := sets(); o != "app.acct.apps.test" {
		t.Fatalf("OwnServedHosts handed out the snapshot's own slice: %q", o)
	}
}

// An unlabelled box cannot tell its own file from another box's, so it
// reports no names of either kind, as ServedHosts always has. A nil map
// (no deployment store) likewise.
func TestHomeMapOwnServedHostsNeedsABoxLabel(t *testing.T) {
	s := meshTestStore(t)
	putJSON(t, s, "control/edges/annie.json", `{"v":1,"box":"annie","eip":"1.1.1.1","hosts":{"shop.example.com":{"role":"home","dns_pointing":true}}}`)
	m := newHomeMap(s, "")
	refreshHomeMap(t, m)
	if got := m.OwnServedHosts(); len(got) != 0 {
		t.Fatalf("an unlabelled box reported own hosts %v", got)
	}
	if got := m.ServedHosts(); len(got) != 0 {
		t.Fatalf("an unlabelled box reported served hosts %v", got)
	}
	var nilMap *homeMap
	if got := nilMap.OwnServedHosts(); got != nil {
		t.Fatalf("a nil map reported %v", got)
	}
}

// Two boxes homing one name (a static site runs on every box): it is listed
// as soon as either has seen it pointing.
func TestHomeMapServedHostsPointingOnAnyHomeBox(t *testing.T) {
	s := meshTestStore(t)
	putJSON(t, s, "control/edges/annie.json", `{"v":1,"box":"annie","eip":"1.1.1.1","hosts":{}}`)
	putJSON(t, s, "control/edges/betty.json", `{"v":1,"box":"betty","eip":"2.2.2.2","hosts":{"shop.example.com":{"role":"home","dns_pointing":false}}}`)
	putJSON(t, s, "control/edges/carol.json", `{"v":1,"box":"carol","eip":"3.3.3.3","hosts":{"shop.example.com":{"role":"home","dns_pointing":true}}}`)
	m := newHomeMap(s, "annie")
	refreshHomeMap(t, m)
	if got := m.ServedHosts(); len(got) != 1 || got[0] != "shop.example.com" {
		t.Fatalf("served hosts = %v, want shop.example.com", got)
	}
}

// UnpointedHosts is what the two served sets leave out: the exact home
// names published, here or elsewhere, that no box homing them has seen
// pointing. A name leaves it the moment any home box marks it pointing, and
// a change in it alone wakes the warm (a certificate it holds may need its
// renewal re-armed).
func TestHomeMapUnpointedHostsIsTheRestOfThePublication(t *testing.T) {
	s := meshTestStore(t)
	putJSON(t, s, "control/edges/annie.json", `{"v":1,"box":"annie","eip":"1.1.1.1","hosts":{
		"app.acct.apps.test":{"role":"home","platform":true},
		"*.catch.example.com":{"role":"home","dns_pointing":false},
		"shop.example.com":{"role":"home","dns_pointing":false},
		"both.example.com":{"role":"home","dns_pointing":false}}}`)
	putJSON(t, s, "control/edges/betty.json", `{"v":1,"box":"betty","eip":"2.2.2.2","hosts":{
		"old.example.net":{"role":"home","alias":true},
		"both.example.com":{"role":"home","dns_pointing":true}}}`)
	m := newHomeMap(s, "annie")
	var woke atomic.Int32
	m.setServedWake(func() { woke.Add(1) })
	refreshHomeMap(t, m)
	waitWoke(t, &woke, 1)
	if got := strings.Join(m.UnpointedHosts(), ","); got != "shop.example.com" {
		t.Fatalf("unpointed = %q, want shop.example.com alone: betty has seen both.example.com pointing", got)
	}

	// Another box publishes a not-pointing name: neither served set moves,
	// the unpointed set does, and that wakes the warm.
	served := strings.Join(m.OwnServedHosts(), ",") + "|" + strings.Join(m.ServedHosts(), ",")
	putJSON(t, s, "control/edges/carol.json", `{"v":1,"box":"carol","eip":"3.3.3.3","hosts":{"store.example.net":{"role":"home","dns_pointing":false}}}`)
	refreshHomeMap(t, m)
	waitWoke(t, &woke, 2)
	if got := strings.Join(m.OwnServedHosts(), ",") + "|" + strings.Join(m.ServedHosts(), ","); got != served {
		t.Fatalf("the served sets moved (%q to %q) for a not-pointing name", served, got)
	}
	if got := strings.Join(m.UnpointedHosts(), ","); got != "shop.example.com,store.example.net" {
		t.Fatalf("unpointed = %q, want shop.example.com,store.example.net", got)
	}

	if got := newHomeMap(s, "").UnpointedHosts(); got != nil {
		t.Fatalf("an unlabelled box reported unpointed hosts %v", got)
	}
	var nilMap *homeMap
	if got := nilMap.UnpointedHosts(); got != nil {
		t.Fatalf("a nil map reported %v", got)
	}
}
