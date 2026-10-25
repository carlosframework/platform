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
		return sp.Cron.shortestGap(), nil
	}
	return 0, errors.New("schedule has no interval")
}

// gregorianCycleDays is the length of the Gregorian calendar's 400-year
// cycle. It is a whole number of weeks, so dates, weekdays and leap days all
// repeat after it.
const gregorianCycleDays = 146097

// shortestGap is the smallest gap between two firings: within a matching
// day, or from one matching day's last firing to the next matching day's
// first, with the days taken from a whole 400-year cycle.
func (c *CronExpr) shortestGap() time.Duration {
	var times []int // minutes of the day, ascending
	for h := 0; h < 24; h++ {
		if c.hour&(1<<uint(h)) == 0 {
			continue
		}
		for m := 0; m < 60; m++ {
			if c.min&(1<<uint(m)) != 0 {
				times = append(times, h*60+m)
			}
		}
	}
	days := c.closestMatchingDays()
	if len(times) == 0 || days == 0 {
		return 24 * time.Hour // never fires
	}
	shortest := days*24*60 - times[len(times)-1] + times[0] // last firing to the next matching day's first
	for i := 1; i < len(times); i++ {
		if gap := times[i] - times[i-1]; gap < shortest {
			shortest = gap
		}
	}
	return time.Duration(shortest) * time.Minute
}

// closestMatchingDays is the fewest days between two days the line fires on
// (1 for consecutive days), or 0 if it fires on no day at all. A line that
// matches one day per cycle is that cycle's length apart from itself.
func (c *CronExpr) closestMatchingDays() int {
	t := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	first, prev, closest := -1, -1, 0
	for i := 0; i < gregorianCycleDays; i, t = i+1, t.Add(24*time.Hour) {
		if c.month&(1<<uint(t.Month())) == 0 || !c.dayMatches(t) {
			continue
		}
		if prev >= 0 && (closest == 0 || i-prev < closest) {
			closest = i - prev
			if closest == 1 {
				return 1
			}
		}
		if first < 0 {
			first = i
		}
		prev = i
	}
	if first < 0 {
		return 0
	}
	if wrap := gregorianCycleDays - prev + first; closest == 0 || wrap < closest {
		closest = wrap
	}
	return closest
}
