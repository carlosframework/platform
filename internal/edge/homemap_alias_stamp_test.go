package edge

import "testing"

// Region HA plan 1b (Astra plan R1-2): after a failover the dead box's file
// is stale but still listed. Its alias carries the old installation's
// stamp and the successor's the new one, so the successor wins however the
// boxes sort.
func TestHomeMapAnAliasFollowsTheNewerInstallation(t *testing.T) {
	s := meshTestStore(t)
	putJSON(t, s, "control/edges/annie.json", `{"v":1,"box":"annie","eip":"1.1.1.1","hosts":{"shop.test":{"role":"home","stamp":41},"www.customer.com":{"role":"home","alias":true,"stamp":41}}}`)
	putJSON(t, s, "control/edges/betty.json", `{"v":1,"box":"betty","eip":"2.2.2.2","hosts":{"shop.test":{"role":"home","stamp":57},"www.customer.com":{"role":"home","alias":true,"stamp":57}}}`)
	m := newHomeMap(s, "carol")
	refreshHomeMap(t, m)
	if eip, box, ok := m.Home("www.customer.com"); !ok || box != "betty" || eip != "2.2.2.2" {
		t.Fatalf("Home(www.customer.com) = %q %q %v, want betty", eip, box, ok)
	}
}
