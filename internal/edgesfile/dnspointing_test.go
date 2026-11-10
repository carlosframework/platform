package edgesfile

import "testing"

// The compatibility rule (#724): a host entry with no dns_pointing mark reads
// as pointing, whichever kind it is. A box that predates the mark publishes
// an alias only once it is pointing and a route whatever its DNS, and both
// must stay in the issuer's warm set through a mixed-version roll. Only an
// explicit false withholds a name.
func TestDNSPointingAbsentReadsAsPointing(t *testing.T) {
	f, err := Parse([]byte(`{"v":1,"box":"annie","eip":"1.1.1.1","hosts":{
		"old-alias.example.com":{"role":"home","platform":false,"alias":true},
		"old-route.example.com":{"role":"home","platform":false},
		"waiting.example.com":{"role":"home","platform":false,"dns_pointing":false},
		"pointing.example.com":{"role":"home","platform":false,"dns_pointing":true}}}`))
	if err != nil {
		t.Fatal(err)
	}
	for host, want := range map[string]bool{
		"old-alias.example.com": true,
		"old-route.example.com": true,
		"waiting.example.com":   false,
		"pointing.example.com":  true,
	} {
		if got := f.Hosts[host].Pointing(); got != want {
			t.Errorf("%s: Pointing() = %v, want %v", host, got, want)
		}
	}
	yes, no := true, false
	if !DNSPointing(nil) || !DNSPointing(&yes) || DNSPointing(&no) {
		t.Error("DNSPointing: want nil and true to read as pointing, false as not")
	}
}
