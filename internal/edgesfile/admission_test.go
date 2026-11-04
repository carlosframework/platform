package edgesfile

import (
	"encoding/json"
	"testing"
)

func TestRoleFieldsAreNotHostRoles(t *testing.T) {
	for _, tc := range []struct {
		fields   string
		eligible bool
	}{
		{``, true},
		{`,"box_role":"serve","admitted":true,"drained":false`, true},
		{`,"box_role":"serve","admitted":false,"drained":false`, false},
		{`,"box_role":"serve","admitted":true,"drained":true`, false},
		{`,"box_role":"drain","admitted":true,"drained":false`, false},
		{`,"box_role":"platform","admitted":true,"drained":false`, false},
		{`,"box_role":"booting","admitted":false,"drained":false`, false},
		{`,"box_role":"serve"`, false},
		{`,"admitted":false`, false},
		{`,"box_role":false,"admitted":true,"drained":false`, false},
		{`,"box_role":"serve","admitted":null,"drained":false`, false},
	} {
		b := []byte(`{"v":1,"box":"box","hosts":{"shop.example.com":{"role":"home"}}` + tc.fields + `}`)
		f, err := Parse(b)
		if err != nil {
			t.Fatal(err)
		}
		if f.Hosts["shop.example.com"].Role != "home" || f.HomeEligible() != tc.eligible {
			t.Fatalf("parse %s: %+v", b, f)
		}
		var p PlacementView
		if err = json.Unmarshal(b, &p); err != nil {
			t.Fatal(err)
		}
		if p.HomeEligible() != tc.eligible {
			t.Fatal(string(b))
		}
		choice := (Snapshot{Files: []PlacementView{p}}).BoxChoice()
		if choice.Boxes[0].Draining == tc.eligible {
			t.Fatal("placement did not close", string(b))
		}
	}
}
