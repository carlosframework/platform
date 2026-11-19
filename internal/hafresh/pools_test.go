package hafresh

import (
	"testing"
	"time"
)

func TestAcquireHAPoolEligibility(t *testing.T) {
	now := time.Now()
	me := Self{Ref: "a", IID: "i-a"}
	for name, v := range map[string]View{
		"absent":             {Absent: true},
		"clean marker":       {Lock: Lock{Release: &Marker{V: 1, Box: "b", Clean: true}}},
		"unclean marker":     {Lock: Lock{Release: &Marker{V: 1, Box: "b"}}},
		"lifted tombstone":   {Lock: Lock{Owner: "moved:lifted", ExpiresAt: time.Unix(0, 0)}},
		"own expired":        {Lock: Lock{Owner: OwnerFor(me, 1, true), ExpiresAt: now.Add(-time.Hour)}},
		"foreign terminated": {Lock: Lock{Owner: OwnerFor(Self{Ref: "b", IID: "i-b"}, 1, true), ExpiresAt: now.Add(-time.Hour)}},
		"unexpired":          {Lock: Lock{Owner: OwnerFor(me, 1, true), ExpiresAt: now.Add(time.Hour)}},
	} {
		t.Run(name, func(t *testing.T) {
			p := Proofs{GenerationsEligible: true, SameBoxEmpty: func() (bool, error) { t.Error("emptiness proof called"); return true, nil }, OwnerTerminated: func(string) (bool, error) { t.Error("termination proof called"); return true, nil }}
			for _, eligible := range []func() bool{nil, func() bool { return false }} {
				p.LocalEligible = eligible
				d := DecideAcquire(v, me, now, 15*time.Minute, p)
				if d.Action != ActRefuse || d.Reason != "ha_pool_ineligible" {
					t.Fatalf("decision %+v", d)
				}
			}
		})
	}
}
