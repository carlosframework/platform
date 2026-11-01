package host

import (
	"maps"
	"sync/atomic"
)

var haAwakeSource atomic.Pointer[func() map[string]int]

func setHAAwakeApps(fn func() map[string]int) {
	if fn == nil {
		haAwakeSource.Store(nil)
		return
	}
	haAwakeSource.Store(&fn)
}

func haAwakeApps() map[string]int {
	if fn := haAwakeSource.Load(); fn != nil {
		return maps.Clone((*fn)())
	}
	return nil
}
