package plans

import "testing"

func TestLimitsFell(t *testing.T) {
	cases := []struct {
		name      string
		old, next Limits
		want      bool
	}{
		{"running 25->3", Limits{RunningThings: 25}, Limits{RunningThings: 3}, true},
		{"running 3->25", Limits{RunningThings: 3}, Limits{RunningThings: 25}, false},
		{"running unlimited->3", Limits{}, Limits{RunningThings: 3}, true},
		{"running 3->unlimited", Limits{RunningThings: 3}, Limits{}, false},
		{"sidecars 5->1", Limits{SidecarsPerApp: 5}, Limits{SidecarsPerApp: 1}, true},
		{"domains lost", Limits{CustomDomains: true}, Limits{}, true},
		{"fleets lost", Limits{Fleets: true}, Limits{}, true},
		{"min schedule 60->900", Limits{MinScheduleSeconds: 60}, Limits{MinScheduleSeconds: 900}, true},
		{"min schedule 900->60", Limits{MinScheduleSeconds: 900}, Limits{MinScheduleSeconds: 60}, false},
		{"storage alone", Limits{StorageBytes: 25 << 30}, Limits{StorageBytes: 1 << 30}, false},
		{"identical", Limits{RunningThings: 3, CustomDomains: true}, Limits{RunningThings: 3, CustomDomains: true}, false},
	}
	for _, c := range cases {
		if got := LimitsFell(c.old, c.next); got != c.want {
			t.Errorf("%s: LimitsFell = %v, want %v", c.name, got, c.want)
		}
	}
}
