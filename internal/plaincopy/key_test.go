package plaincopy

import (
	"sort"
	"strings"
	"testing"
	"time"
)

func TestKeyShape(t *testing.T) {
	captured := time.Date(2026, 12, 12, 3, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name     string
		since    time.Time
		captured time.Time
		want     string
	}{
		{"a copy that began at a known time", time.Unix(0, 5), captured,
			"plain/r7/hosts/a.example.com/inc1/5/79738787.sqlite3"},
		{"a zero since", time.Time{}, captured,
			"plain/r7/hosts/a.example.com/inc1/0/79738787.sqlite3"},
		{"a capture in another zone files under its UTC day", time.Unix(0, 5),
			time.Date(2026, 12, 13, 1, 0, 0, 0, time.FixedZone("east", 2*3600)),
			"plain/r7/hosts/a.example.com/inc1/5/79738787.sqlite3"},
	} {
		if got := Key("a.example.com", "inc1", tc.since, tc.captured); got != tc.want {
			t.Errorf("%s: Key = %q, want %q", tc.name, got, tc.want)
		}
	}
	if got, want := LifetimePrefix("a.example.com", "inc1", time.Unix(0, 5)), "plain/r7/hosts/a.example.com/inc1/5/"; got != want {
		t.Errorf("LifetimePrefix = %q, want %q", got, want)
	}
}

func TestKeysSortNewestFirst(t *testing.T) {
	// Across a month end, a leap day and a year end, one key a day.
	day := time.Date(2027, 12, 28, 12, 0, 0, 0, time.UTC)
	var newestFirst []string
	for i := 0; i < 100; i++ {
		newestFirst = append([]string{Key("a.example.com", "inc1", time.Time{}, day.AddDate(0, 0, i))}, newestFirst...)
	}
	listed := append([]string(nil), newestFirst...)
	sort.Strings(listed)
	for i := range listed {
		if listed[i] != newestFirst[i] {
			t.Fatalf("key %d in list order is %q, want %q", i, listed[i], newestFirst[i])
		}
	}
}

func TestDayOfKeyRoundTrip(t *testing.T) {
	for _, captured := range []time.Time{
		time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 12, 31, 23, 59, 59, 999999999, time.UTC),
		time.Date(2028, 2, 29, 3, 0, 0, 0, time.UTC),
	} {
		day, ok := DayOfKey(Key("a.example.com", "inc1", time.Unix(0, 5), captured))
		want := time.Date(captured.Year(), captured.Month(), captured.Day(), 0, 0, 0, 0, time.UTC)
		if !ok || !day.Equal(want) || day.Location() != time.UTC {
			t.Errorf("DayOfKey(captured %s) = %s, %v, want %s", captured, day, ok, want)
		}
	}
	const prefix = "plain/r7/hosts/a.example.com/inc1/5/"
	for _, key := range []string{
		"",
		prefix,
		prefix + "79738787",              // no extension
		prefix + "79738787.sqlite3.part", // not the copy
		prefix + "7973878.sqlite3",       // seven digits
		prefix + "+9738787.sqlite3",      // a sign is not a digit
		prefix + "79738700.sqlite3",      // 20261299
		prefix + "79769770.sqlite3",      // 20230229: no such day
		prefix + "x/79738787.sqlite3",    // an extra segment
		prefix[:len(prefix)-2] + "79738787.sqlite3", // no since segment
		"plain/r7/hosts/a.example.com/inc1/x/79738787.sqlite3",
		"plain/r7/hosts//inc1/5/79738787.sqlite3",
		"replicas/a.example.com/inc1/5/x/79738787.sqlite3",
	} {
		if day, ok := DayOfKey(key); ok {
			t.Errorf("DayOfKey(%q) = %s, want no day", key, day)
		}
	}
}

// StartAfterFor is S3's exclusive StartAfter: the first key after it is the
// newest copy of day or before.
func TestStartAfterMidnightEdges(t *testing.T) {
	prefix := LifetimePrefix("a.example.com", "inc1", time.Unix(0, 5))
	firstAfter := func(day time.Time, captured ...time.Time) string {
		var keys []string
		for _, c := range captured {
			keys = append(keys, Key("a.example.com", "inc1", time.Unix(0, 5), c))
		}
		sort.Strings(keys)
		after := StartAfterFor(prefix, day)
		for _, k := range keys {
			if k > after {
				return k
			}
		}
		return ""
	}
	day := time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC)
	lastInstant := day.Add(24*time.Hour - time.Nanosecond)
	nextMidnight := day.AddDate(0, 0, 1)
	before := day.AddDate(0, 0, -3)

	if got, want := StartAfterFor(prefix, day), prefix+"79729898.sqlite3"; got != want {
		t.Errorf("StartAfterFor = %q, want the next day's key %q", got, want)
	}
	if got, want := firstAfter(day, before, lastInstant, nextMidnight), Key("a.example.com", "inc1", time.Unix(0, 5), lastInstant); got != want {
		t.Errorf("the day's last instant: got %q, want %q", got, want)
	}
	if got, want := firstAfter(day, before, day, nextMidnight), Key("a.example.com", "inc1", time.Unix(0, 5), day); got != want {
		t.Errorf("the day's first instant: got %q, want %q", got, want)
	}
	if got, want := firstAfter(day, before, nextMidnight), Key("a.example.com", "inc1", time.Unix(0, 5), before); got != want {
		t.Errorf("no copy that day: got %q, want the one before, %q", got, want)
	}
	if got := firstAfter(day, nextMidnight); got != "" {
		t.Errorf("only a later copy: got %q, want none", got)
	}
	if got := StartAfterFor(prefix, lastInstant); got != StartAfterFor(prefix, day) {
		t.Errorf("a time within the day gives %q, want the day's own cursor", got)
	}
	if !strings.HasPrefix(StartAfterFor(prefix, day), prefix) {
		t.Error("the cursor left its prefix")
	}
}

func TestParseDay(t *testing.T) {
	now := time.Date(2026, 12, 12, 23, 30, 0, 0, time.UTC)
	for _, raw := range []string{"2026-12-12", "2026-12-11", "2024-02-29"} {
		got, err := ParseDay(raw, now)
		if err != nil || got.Format(time.DateOnly) != raw || got.Location() != time.UTC || !got.Equal(got.Truncate(24*time.Hour)) {
			t.Errorf("ParseDay(%q) = %s, %v", raw, got, err)
		}
	}
	for _, raw := range []string{
		"", " 2026-12-12", "2026-12-12 ", "2026-12-12T03:00:00Z", "20261212",
		"2026-2-01", "2026-02-30", "12-12-2026", "yesterday",
		"2026-12-13", // tomorrow in UTC
	} {
		if got, err := ParseDay(raw, now); err == nil || !got.IsZero() {
			t.Errorf("ParseDay(%q) = %s, %v, want a refusal", raw, got, err)
		}
	}
	// Today is UTC's today, whatever zone the clock is in.
	east := time.Date(2026, 12, 13, 1, 0, 0, 0, time.FixedZone("east", 2*3600))
	if _, err := ParseDay("2026-12-13", east); err == nil {
		t.Error("ParseDay took a day UTC has not reached")
	}
}
