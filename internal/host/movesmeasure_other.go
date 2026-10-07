//go:build !linux

package host

import (
	"time"

	"github.com/carlosframework/platform/internal/moves"
)

// measureDiskSize is how much T11's disk measurement writes and reads back.
const measureDiskSize = 64 << 20

// measureDiskRate has no O_DIRECT off linux (F12): it writes, fsyncs and
// reads back.
func measureDiskRate(dir string, now func() time.Time) (moves.MeasuredRate, error) {
	return measureDiskSynced(dir, now)
}
