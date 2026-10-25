// The edge request records wiring: builds the reqrec.Recorder the edge
// files its sampled records and per-minute counts into, and the loop that
// closes finished minutes. Records go into the same applog.Sink the app
// logs use (edge stream), so logshipLoop ships them with no new pipe.
package host

import (
	"log"
	"time"

	"github.com/carlosframework/platform/internal/analytics"
	"github.com/carlosframework/platform/internal/applog"
	"github.com/carlosframework/platform/internal/reqrec"
)

// The log sink is the recorder's destination; this fails the build if the
// sink's Edge or EdgeSummary method ever drifts from what the recorder calls.
var _ reqrec.Sink = (*applog.Sink)(nil)

// newRequestRecorder returns the recorder for the edge, or nil when records
// are off: no log sink on this box (nothing would ship them), or the
// CARLOS_EDGE_RECORDS=off kill switch. The salt is the analytics day salt in
// saltDir, so a record's client hash and the analytics visitor hash rest on
// the same per-day secret, which never leaves the box. A salt that cannot be
// read gives nil, which leaves the client hash out of records. now is the
// recorder's clock, which stamps every record's minute (the edge leaves the
// time to it); production passes time.Now.
func newRequestRecorder(sink *applog.Sink, saltDir string, getenv func(string) string, now func() time.Time) *reqrec.Recorder {
	if sink == nil || getenv("CARLOS_EDGE_RECORDS") == "off" {
		return nil
	}
	salt := func(day string) []byte {
		b, err := analytics.DaySalt(saltDir, day)
		if err != nil {
			return nil
		}
		return b
	}
	return reqrec.NewRecorder(sink, salt, now)
}

// reqrecLoop closes finished minutes: each tick it asks the recorder to
// write the per-minute counts that are complete as of that tick. It returns
// when tick closes. Production passes time.NewTicker(time.Minute).C.
func reqrecLoop(rec *reqrec.Recorder, tick <-chan time.Time) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("agent: request records loop panic, minute counts stopped for this process: %v", r)
		}
	}()
	for t := range tick {
		rec.Flush(t)
	}
}
