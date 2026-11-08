package edge

import (
	"testing"
	"time"
)

type shutdownAdmission struct{ close func() }

func (a shutdownAdmission) TenantAdmitted() bool  { return true }
func (a shutdownAdmission) CloseTenantAdmission() { a.close() }

func TestShutdownClockStartsBeforeAdmissionCloses(t *testing.T) {
	var started time.Time
	e := &Edge{}
	WithShutdownStarted(func(at time.Time) { started = at })(e)
	before := time.Now()
	closed := false
	WithHAAdmission(shutdownAdmission{close: func() {
		closed = true
		if started.Before(before) || started.After(time.Now()) {
			t.Fatalf("shutdown timestamp not set before admission close: %s", started)
		}
	}})(e)
	e.beginShutdown()
	if !closed {
		t.Fatal("admission did not close")
	}
	WithShutdownStarted(nil)(e)
	WithHAAdmission(nil)(e)
	e.beginShutdown()
}
