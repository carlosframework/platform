package hadeparture

import "testing"

func TestServesEncodedPools(t *testing.T) {
	for _, tc := range []struct {
		pools []string
		known bool
		pool  string
		want  bool
	}{
		{[]string{""}, true, "", true},
		{[]string{""}, true, "ha", false},
		{[]string{}, true, "", false},
		{[]string{"ha"}, true, "", false},
		{[]string{"", "ha"}, true, "ha", true},
		{[]string{"hapair"}, true, "ha", false},
		{[]string{"ha"}, false, "ha", false},
	} {
		o := BoxObservation{ServedPools: EncodePools(tc.pools), PoolsKnown: tc.known}
		if got := o.Serves(tc.pool); got != tc.want {
			t.Errorf("%q known=%v serves %q = %v", tc.pools, tc.known, tc.pool, got)
		}
	}
}
