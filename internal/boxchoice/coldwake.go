package boxchoice

import "time"

type WakeSnapshot struct {
	Enabled     bool
	Usable      bool
	LocalDenied bool
	Self        string
	Region      string
	Serving     []Candidate
	Peers       map[string]bool // fresh compatible references, independent of host eligibility
	Running     map[string]Load
}

type ColdChoice struct {
	Ref          string
	OverCapacity bool
}

func ChooseColdWake(host, app, cleanReleaser string, s WakeSnapshot, now time.Time) (ColdChoice, bool) {
	if s.Self == "" || len(s.Serving) == 0 {
		return ColdChoice{}, false
	}
	eligible := Placeable(s.Serving, nil, now)
	if cleanReleaser != "" {
		for _, c := range eligible {
			if c.BoxID == cleanReleaser {
				return ColdChoice{Ref: c.BoxID}, true
			}
		}
	}
	if c, ok := ChooseRoomiest(host, eligible, s.Running, app); ok {
		return ColdChoice{Ref: c.BoxID}, true
	}
	c, ok := ChooseRoomiest(host, s.Serving, nil, app)
	return ColdChoice{Ref: c.BoxID, OverCapacity: true}, ok
}
