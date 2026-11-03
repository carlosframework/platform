package schedule

import (
	"errors"
	"time"
)

// ShortestInterval is the least time between two runs of s: its every:
// duration, or for a cron line the shortest gap between two of its firings.
// Plans 3b uses it to hold schedules to a plan's minimum.
//
// The cron gap is exact over the whole Gregorian calendar, not sampled from
// a window: "*/1 * * 4 *" fires every minute in April only, and
// "0,5 0 29 2 *" bursts on a leap day (Astra plans-3b finding 1), while
// "0,55 0,23 * * 1" never fires on consecutive days, so its gap is 55
// minutes, not the 5 a day-blind bound would claim (Astra plans-3b round 2
// finding 3). Cron runs in UTC here, so there is no daylight-saving shift.
func (s Schedule) ShortestInterval() (time.Duration, error) {
	sp, err := s.Spec()
	if err != nil {
		return 0, err
	}
	switch {
	case sp.Every > 0:
		return sp.Every, nil
	case sp.Cron != nil:
		return sp.Cron.ShortestGap(), nil
	}
	return 0, errors.New("schedule has no interval")
}
