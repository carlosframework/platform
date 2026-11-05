package edgesfile

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestSidecarDutyPoolProjection(t *testing.T) {
	for _, tc := range []struct {
		raw   string
		want  []string
		known bool
	}{
		{`{}`, nil, false}, {`{"served_pools":null}`, nil, false},
		{`{"served_pools":[]}`, []string{}, true}, {`{"served_pools":[""]}`, []string{""}, true},
		{`{"served_pools":["","hapair"]}`, []string{"", "hapair"}, true},
		{`{"served_pools":[null]}`, nil, false}, {`{"served_pools":["HAPAIR"]}`, nil, false},
		{`{"served_pools":["hapair "]}`, nil, false}, {`{"served_pools":["",""]}`, nil, false},
		{`{"served_pools":42}`, nil, false}, {`{"served_pools":["abcdefghijklmnopq"]}`, nil, false},
	} {
		t.Run(tc.raw, func(t *testing.T) {
			var f PlacementView
			if err := json.Unmarshal([]byte(tc.raw), &f); err != nil {
				t.Fatal(err)
			}
			got, known := f.ServedPools.Pools()
			if known != tc.known || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("%v %v want %v %v", got, known, tc.want, tc.known)
			}
		})
	}
}
