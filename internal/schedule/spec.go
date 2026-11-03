package schedule

import (
	"github.com/carlosframework/platform/internal/timerspec"
	"time"
)

const (
	KindSchedule   = timerspec.KindSchedule
	KindOnce       = timerspec.KindOnce
	MinEvery       = timerspec.MinEvery
	MaxEvery       = timerspec.MaxEvery
	MaxOnceAhead   = timerspec.MaxOnceAhead
	MaxOncePerHost = timerspec.MaxOncePerHost
)

type Spec = timerspec.Spec

func ParseSpec(s string) (Spec, error) { return timerspec.ParseSpec(s) }
func ValidEvery(d time.Duration) error { return timerspec.ValidEvery(d) }
