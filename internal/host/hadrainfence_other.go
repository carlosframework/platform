//go:build !linux

package host

import "time"

// The fence is Linux-only, as the group-maintenance verbs are. Elsewhere
// no fence can be installed, and none is read.
func (l fenceLocation) read() fenceState                { return fenceState{} }
func (l fenceLocation) install(string, time.Time) error { return errSystemUnsupported }
func (l fenceLocation) remove(string) error             { return errSystemUnsupported }
