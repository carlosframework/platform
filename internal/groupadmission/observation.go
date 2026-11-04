package groupadmission

import "time"

type Observation struct {
	At                 time.Time
	Deployment, Region string
	Admitted           bool
	ClockOffset        *time.Duration
}
