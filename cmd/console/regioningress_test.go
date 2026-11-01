package main

import (
	"reflect"
	"testing"
)

func TestRegionIngressStartupWiring(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want []string
		bad  bool
	}{
		{"", nil, false}, {" 192.0.2.90,2001:0db8::1,192.0.2.90 ", []string{"192.0.2.90", "2001:db8::1"}, false}, {"192.0.2.90,not-an-ip", nil, true},
	} {
		t.Run(tc.raw, func(t *testing.T) {
			calls := 0
			got, err := regionIngress(func(k string) string {
				calls++
				if k != "CONSOLE_REGION_INGRESS" {
					t.Fatalf("read %s", k)
				}
				return tc.raw
			})
			if calls != 1 || (err != nil) != tc.bad || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("startup = %v, %v (%d getenv calls)", got, err, calls)
			}
		})
	}
}
