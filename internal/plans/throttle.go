package plans

import (
	"time"

	"github.com/carlosframework/platform/internal/ratelimit"
)

// Throttle is an account slowed down for the rest of the month (plans 4c,
// spec §5.2 and §5.7): past its monthly bandwidth (Bandwidth) or awake
// hours (Awake). The console sets it; boxes read it from the limits record
// and drop it after Until, the first instant of the next UTC month, even
// if the console has stopped writing.
type Throttle struct {
	Bandwidth bool      `json:"bandwidth,omitempty"`
	Awake     bool      `json:"awake,omitempty"`
	Until     time.Time `json:"until"`
}

// Active is whether t slows anything at now.
func (t *Throttle) Active(now time.Time) bool {
	return t != nil && (t.Bandwidth || t.Awake) && now.Before(t.Until)
}

// ThrottleRule is a throttled account's one shared request bucket across
// all its instances: enough to load a page and read why, too little to run
// a service (Paul, 2026-10-25).
var ThrottleRule = ratelimit.Rule{Rate: 5, Burst: 30}
