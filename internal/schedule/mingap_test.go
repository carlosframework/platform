package schedule

import (
	"testing"
	"time"
)

func TestCronMinGap(t *testing.T) {
	for _, c := range []struct {
		sc   Schedule
		want time.Duration
	}{
		{Schedule{Name: "a", Cron: "*/1 * * * *", Path: "/x"}, time.Minute},
		{Schedule{Name: "a", Cron: "*/15 * * * *", Path: "/x"}, 15 * time.Minute},
		{Schedule{Name: "a", Cron: "0,5 * * * *", Path: "/x"}, 5 * time.Minute},
		{Schedule{Name: "a", Cron: "0 3 * * *", Path: "/x"}, 24 * time.Hour},
		// Day fields count, over the whole 400-year calendar: seasonal,
		// leap-day and weekday lines are held to their real gaps, neither
		// shorter (round 2 finding 3) nor longer (round 1 finding 1).
		{Schedule{Name: "a", Cron: "0 9 * * 1", Path: "/x"}, 7 * 24 * time.Hour},
		{Schedule{Name: "a", Cron: "0,55 0,23 * * 1", Path: "/x"}, 55 * time.Minute},
		{Schedule{Name: "a", Cron: "0,55 0,23 * * 1,2", Path: "/x"}, 5 * time.Minute},
		{Schedule{Name: "a", Cron: "0,55 0,23 13 * 5", Path: "/x"}, 5 * time.Minute}, // the 13th or a Friday: Thursday 13th, Friday 14th
		{Schedule{Name: "a", Cron: "0,59 0,23 28,29 2 *", Path: "/x"}, time.Minute},  // consecutive only in leap years
		{Schedule{Name: "a", Cron: "0,59 0,23 29 2 *", Path: "/x"}, 59 * time.Minute},
		{Schedule{Name: "a", Cron: "0,55 0,23 31 * *", Path: "/x"}, 55 * time.Minute},
		{Schedule{Name: "a", Cron: "0 0 30 2 *", Path: "/x"}, 24 * time.Hour}, // never fires
		{Schedule{Name: "a", Cron: "*/1 * * 4 *", Path: "/x"}, time.Minute},
		{Schedule{Name: "a", Cron: "0,5 0 29 2 *", Path: "/x"}, 5 * time.Minute},
		{Schedule{Name: "a", Cron: "*/1 * 13 * 5", Path: "/x"}, time.Minute},
		{Schedule{Name: "a", Cron: "55 23,0 * * *", Path: "/x"}, 60 * time.Minute},
		{Schedule{Name: "a", Cron: "5,55 0,23 * * *", Path: "/x"}, 10 * time.Minute},
		{Schedule{Name: "a", Every: "10m", Path: "/x"}, 10 * time.Minute},
	} {
		got, err := c.sc.ShortestInterval()
		if err != nil || got != c.want {
			t.Errorf("%+v: ShortestInterval = %v, %v; want %v", c.sc, got, err, c.want)
		}
	}
	if _, err := (Schedule{Name: "a", Cron: "nope", Path: "/x"}).ShortestInterval(); err == nil {
		t.Error("an invalid cron line had a shortest interval")
	}
}
