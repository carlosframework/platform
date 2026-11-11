package backupswords

import (
	"strings"
	"testing"
	"time"
)

// Every class and reason the door answers, and the unknowns: the chips,
// the one reason line, whether the tiles and the db pull commands show.
func TestShowEveryClassAndReason(t *testing.T) {
	now := time.Date(2026, 11, 11, 15, 0, 0, 0, time.UTC)
	saved := time.Date(2026, 11, 11, 14, 2, 31, 0, time.UTC)
	from := time.Date(2026, 11, 4, 9, 12, 0, 0, time.UTC)
	cases := []struct {
		name          string
		in            Input
		db, files     string
		dbGap, filGap bool
		why           string
		tiles, pull   bool
	}{
		{name: "replicated", in: Input{Class: ClassReplicated, SavedAt: &saved, HistoryFrom: &from, Files: FilesNotCopied},
			db: ChipCopied, files: ChipNotCopied, filGap: true, tiles: true, pull: true},
		{name: "replicated born HA", in: Input{Class: ClassReplicated, SavedAt: &saved, Files: FilesNotShown, HABorn: true},
			db: ChipCopied, files: ChipNotShown, tiles: true, pull: true},
		{name: "replicated, HA, files unset", in: Input{Class: ClassReplicated, SavedAt: &saved, HABorn: true},
			db: ChipCopied, files: ChipNotShown, tiles: true, pull: true},
		{name: "replicated, position unknown", in: Input{Class: ClassReplicated, Files: FilesNotCopied},
			db: ChipCopied, files: ChipNotCopied, filGap: true, pull: true},
		{name: "never sleeps", in: Input{Class: ClassNoCopy, Reason: ReasonNoSleep, Files: FilesNotCopied},
			db: ChipNotCopied, dbGap: true, files: ChipNotCopied, filGap: true, why: WhyNoSleep},
		{name: "own address", in: Input{Class: ClassNoCopy, Reason: ReasonOwnAddress, Files: FilesNotCopied},
			db: ChipNotCopied, dbGap: true, files: ChipNotCopied, filGap: true, why: WhyOwnAddress},
		{name: "not an instance", in: Input{Class: ClassNoCopy, Reason: ReasonNotInstance, Files: FilesNotCopied},
			db: ChipNotCopied, dbGap: true, files: ChipNotCopied, filGap: true, why: "shop-1.shop.example.com is a redirect or site, with no database."},
		{name: "demo", in: Input{Class: ClassNoCopy, Reason: ReasonDemo, Files: FilesNotCopied},
			db: ChipNotCopied, dbGap: true, files: ChipNotCopied, filGap: true, why: WhyDemo},
		{name: "pooled", in: Input{Class: ClassNotShown, Reason: ReasonPooled, Files: FilesNotCopied},
			db: ChipNotShown, files: ChipNotCopied, filGap: true, why: WhyPooled},
		{name: "fleet", in: Input{Class: ClassNotShown, Reason: ReasonFleet, Files: FilesNotShown},
			db: ChipNotShown, files: ChipNotShown, why: WhyFleet},
		{name: "other region", in: Input{Class: ClassNotShown, Reason: ReasonOtherRegion, RegionLabel: "London", Files: FilesNotCopied},
			db: ChipNotShown, files: ChipNotCopied, filGap: true, pull: true,
			why: "Copies in London aren't shown here yet. Use the command line below to get one."},
		{name: "nothing yet", in: Input{Class: ClassNotShown, Reason: ReasonNothing, Files: FilesNotCopied},
			db: ChipNothingYet, files: ChipNotCopied, filGap: true, why: WhyNothingYet},
		{name: "too large", in: Input{Class: ClassNotShown, Reason: ReasonTooLarge, Files: FilesNotCopied},
			db: ChipUnavailable, files: ChipNotCopied, filGap: true, pull: true},
		{name: "unavailable", in: Input{Class: ClassNotShown, Reason: ReasonUnavailable, Files: FilesNotCopied},
			db: ChipUnavailable, files: ChipNotCopied, filGap: true},
		{name: "unknown class, reason and files", in: Input{Class: "later", Reason: "later", Files: "later"},
			db: ChipNotShown, files: ChipNotShown},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			c.in.Host, c.in.App, c.in.Now = "shop-1.shop.example.com", "shop", now
			d := Show(c.in)
			if d.DBChip != c.db || d.DBGap != c.dbGap || d.FilesChip != c.files || d.FilesGap != c.filGap {
				t.Errorf("chips %q/%v %q/%v, want %q/%v %q/%v", d.DBChip, d.DBGap, d.FilesChip, d.FilesGap, c.db, c.dbGap, c.files, c.filGap)
			}
			if d.Why != c.why {
				t.Errorf("why %q, want %q", d.Why, c.why)
			}
			if d.Tiles != c.tiles {
				t.Errorf("tiles %v, want %v", d.Tiles, c.tiles)
			}
			if (d.PullLatest != "") != c.pull || (d.PullAt != "") != c.pull {
				t.Errorf("pull %q %q, want shown %v", d.PullLatest, d.PullAt, c.pull)
			}
			for _, s := range []string{d.DBChip, d.FilesChip, d.Why, d.SavedDay, d.HistoryDay} {
				for _, banned := range []string{"backed up", "up to date", "current", "✓", "✔", "—"} {
					if strings.Contains(strings.ToLower(s), banned) {
						t.Errorf("%q says %q", s, banned)
					}
				}
			}
		})
	}
}

// The tiles' clock and the db pull commands: UTC, today or the weekday and
// date, the year only when it isn't now's, and --at a day ago on the hour
// unless the history starts later.
func TestShowTimesAndCommands(t *testing.T) {
	now := time.Date(2026, 11, 11, 15, 30, 0, 0, time.UTC)
	from := time.Date(2026, 11, 4, 9, 0, 1, 0, time.UTC)
	in := func(saved time.Time, from *time.Time) Input {
		return Input{Class: ClassReplicated, SavedAt: &saved, HistoryFrom: from, Files: FilesNotCopied, Host: "shop-1.shop.example.com", App: "shop", Now: now}
	}
	for _, c := range []struct {
		saved     time.Time
		time, day string
	}{
		{time.Date(2026, 11, 11, 14, 2, 0, 0, time.FixedZone("CET", 3600)), "13:02 UTC", "today"},
		{time.Date(2026, 11, 10, 23, 59, 0, 0, time.UTC), "23:59 UTC", "Tue 10 Nov"},
		{time.Date(2025, 12, 31, 8, 0, 0, 0, time.UTC), "08:00 UTC", "Wed 31 Dec 2025"},
	} {
		d := Show(in(c.saved, &from))
		if d.SavedTime != c.time || d.SavedDay != c.day || d.HistoryDay != "4 Nov" || d.HistoryAt == nil || !d.HistoryAt.Equal(from) {
			t.Errorf("saved %s: %q %q %q, want %q %q 4 Nov", c.saved, d.SavedTime, d.SavedDay, d.HistoryDay, c.time, c.day)
		}
	}
	d := Show(in(now.Add(-time.Minute), &from))
	if d.PullLatest != "carlos db pull --app shop --instance shop-1.shop.example.com --out shop-1.db" ||
		d.PullAt != "carlos db pull --app shop --instance shop-1.shop.example.com --at 2026-11-10T15:00:00Z --out shop-1-20261110T1500Z.db" {
		t.Errorf("commands %q %q", d.PullLatest, d.PullAt)
	}
	short := time.Date(2026, 11, 11, 10, 0, 1, 0, time.UTC)
	if d := Show(in(now.Add(-time.Minute), &short)); !strings.Contains(d.PullAt, "--at 2026-11-11T10:01:00Z --out shop-1-20261111T1001Z.db") {
		t.Errorf("short history: %q", d.PullAt)
	}
	if d := Show(in(now.Add(-time.Minute), nil)); !strings.Contains(d.PullAt, "--at 2026-11-10T15:00:00Z ") || d.HistoryDay != "" || d.HistoryAt != nil {
		t.Errorf("unknown history: %q %q", d.PullAt, d.HistoryDay)
	}
	// A history that starts after now (a clock skew) uses its own start.
	late := now.Add(30 * time.Second)
	if at := AtExample(&late, now); !at.Equal(late) {
		t.Errorf("late history: %s", at)
	}
}
