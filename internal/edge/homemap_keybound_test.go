package edge

import "testing"

// A body is believed only when its box field names the box its KEY names
// (parseEdgesFile, hunt H3-M4). hunt_H3-M4_test.go pins the dial; these pin
// what else the binding protects: the ACME admission behind the same fold,
// and the vouch-never-revoke posture when a LIVE key's body is replaced.

// The ACME half. deploymentHost is the gate every certificate order passes
// (edge.go), and its second half is KnownHost over the same fold. A file
// under a key its body does not match admits none of its names: not the one
// it contests (shop.example.com stays admitted on carol's word alone) and
// not one nobody else publishes.
func TestHomeMapKeyBoundForgedFileAdmitsNoHostToACME(t *testing.T) {
	e, _, s := remoteHomedEdge(t, nil)
	m := e.homes.Load()
	putJSON(t, s, "control/edges/carol.json", `{"v":1,"box":"carol","eip":"198.51.100.10","hosts":{"shop.example.com":{"role":"home","platform":true,"account":"bab","app":"shop","stamp":7}}}`)
	putJSON(t, s, "control/edges/zz.json", `{"v":1,"box":"mallory","eip":"203.0.113.66","hosts":{"shop.example.com":{"role":"home","platform":true,"account":"bab","app":"shop","stamp":9223372036854775807},"evil.example.com":{"role":"home","platform":true}}}`)
	refreshHomeMap(t, m)
	if !m.KnownHost("shop.example.com") || !e.deploymentHost("shop.example.com") {
		t.Fatal("carol's own publication of shop.example.com must still be admitted")
	}
	if eip, box, ok := m.Home("shop.example.com"); !ok || box != "carol" || eip != "198.51.100.10" {
		t.Fatalf("Home(shop.example.com) = %q %q %v, want carol's", eip, box, ok)
	}
	if m.KnownHost("evil.example.com") {
		t.Fatal("KnownHost admitted a name published only by a body that does not match its key")
	}
	if e.deploymentHost("evil.example.com") {
		t.Fatal("deploymentHost (the ACME gate) admitted a name published only by a body that does not match its key")
	}
}

// Vouch, never revoke. annie's file is live and routes shop.example.com;
// then the body at annie's key is replaced by one naming box mallory and
// mallory's address. The refresh succeeds (one bad object is not a bad
// poll), annie's last good parse is carried forward, and the dial and the
// admission stay exactly as they were, while the forged body's new name is
// admitted nowhere. When the key's publisher writes a matching body again,
// it is believed again.
func TestHomeMapKeyBoundReplacedBodyLeavesTheLiveTargetAlone(t *testing.T) {
	s := meshTestStore(t)
	putJSON(t, s, "control/edges/annie.json", `{"v":1,"box":"annie","eip":"198.51.100.10","hosts":{"shop.example.com":{"role":"home","platform":true,"account":"bab","app":"shop","stamp":7}}}`)
	m := newHomeMap(s, "carol")
	refreshHomeMap(t, m)
	if eip, box, ok := m.Home("shop.example.com"); !ok || box != "annie" || eip != "198.51.100.10" {
		t.Fatalf("precondition: Home(shop.example.com) = %q %q %v", eip, box, ok)
	}
	putJSON(t, s, "control/edges/annie.json", `{"v":1,"box":"mallory","eip":"203.0.113.66","hosts":{"shop.example.com":{"role":"home","platform":true,"account":"bab","app":"shop","stamp":9223372036854775807},"evil.example.com":{"role":"home","platform":true}}}`)
	refreshHomeMap(t, m)
	if eip, box, ok := m.Home("shop.example.com"); !ok || box != "annie" || eip != "198.51.100.10" {
		t.Fatalf("after the forged body: Home(shop.example.com) = %q %q %v, want annie's last good parse carried forward", eip, box, ok)
	}
	if !m.KnownHost("shop.example.com") {
		t.Fatal("the forged body cleared annie's live admission")
	}
	if m.KnownHost("evil.example.com") {
		t.Fatal("the forged body's new name was admitted")
	}
	putJSON(t, s, "control/edges/annie.json", `{"v":1,"box":"annie","eip":"198.51.100.11","hosts":{"shop.example.com":{"role":"home","platform":true,"account":"bab","app":"shop","stamp":8}}}`)
	refreshHomeMap(t, m)
	if eip, box, ok := m.Home("shop.example.com"); !ok || box != "annie" || eip != "198.51.100.11" {
		t.Fatalf("after the publisher's next matching body: Home(shop.example.com) = %q %q %v, want it believed again", eip, box, ok)
	}
}
