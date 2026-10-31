package applog

import (
	"regexp"
	"testing"
	"time"
)

func at(sec int) time.Time { return time.Date(2026, 8, 10, 12, 0, sec, 0, time.UTC) }

func TestFilterMatch(t *testing.T) {
	rec := Record{
		TS: at(30), Box: "b1", Host: "ledgerpay.bde.oncarlos.com",
		Stream: StreamApp, Level: LevelWarn, Msg: "slow query on /checkout",
		Fields: map[string]string{"request_id": "r1"},
	}
	cases := []struct {
		name string
		f    Filter
		want bool
	}{
		{"zero filter matches", Filter{}, true},
		{"since inclusive window", Filter{Since: at(30)}, true},
		{"since excludes older", Filter{Since: at(31)}, false},
		{"until excludes newer", Filter{Until: at(29)}, false},
		{"stream match", Filter{Stream: StreamApp}, true},
		{"stream mismatch", Filter{Stream: StreamPlatform}, false},
		{"host match", Filter{Host: "ledgerpay.bde.oncarlos.com"}, true},
		{"host mismatch", Filter{Host: "other"}, false},
		{"level threshold met", Filter{Level: LevelWarn}, true},
		{"level below threshold", Filter{Level: LevelError}, false},
		{"grep on msg", Filter{Grep: regexp.MustCompile(`checkout`)}, true},
		{"grep miss", Filter{Grep: regexp.MustCompile(`nope`)}, false},
		{"field match", Filter{Fields: map[string]string{"request_id": "r1"}}, true},
		{"field mismatch", Filter{Fields: map[string]string{"request_id": "r2"}}, false},
		{"field absent", Filter{Fields: map[string]string{"user": "u"}}, false},
		{"keep admits", Filter{Keep: func(r Record) bool { return r.Fields["request_id"] == "r1" }}, true},
		{"keep refuses", Filter{Keep: func(Record) bool { return false }}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.f.Match(rec); got != tc.want {
				t.Fatalf("Match = %v, want %v", got, tc.want)
			}
		})
	}
	// A record with NO level never satisfies a level threshold — levels are
	// never guessed, so it cannot claim to clear a bar it never set.
	unleveled := rec
	unleveled.Level = ""
	if (Filter{Level: LevelDebug}).Match(unleveled) {
		t.Fatal("unleveled record passed a level threshold")
	}
}

// TestMergeRecords: cross-box merge orders by (ts, box, seq) — per-box
// order preserved, best-effort across boxes, deterministic tiebreak.
func TestMergeRecords(t *testing.T) {
	b1 := []Record{
		{TS: at(1), Box: "b1", Seq: 10, Msg: "b1-first"},
		{TS: at(3), Box: "b1", Seq: 11, Msg: "b1-second"},
	}
	b2 := []Record{
		{TS: at(2), Box: "b2", Seq: 5, Msg: "b2-first"},
		{TS: at(3), Box: "a0", Seq: 1, Msg: "a0-tiebreak"}, // same ts as b1-second
	}
	got := MergeRecords(b1, b2)
	want := []string{"b1-first", "b2-first", "a0-tiebreak", "b1-second"}
	if len(got) != len(want) {
		t.Fatalf("merged %d records", len(got))
	}
	for i, m := range want {
		if got[i].Msg != m {
			t.Fatalf("order[%d] = %q, want %q (full: %+v)", i, got[i].Msg, m, got)
		}
	}
}

func TestParseSinceUntil(t *testing.T) {
	now := time.Date(2026, 8, 10, 12, 0, 0, 0, time.UTC)
	if got, err := ParseTimeArg("15m", now); err != nil || !got.Equal(now.Add(-15*time.Minute)) {
		t.Fatalf("duration shorthand: %v %v", got, err)
	}
	if got, err := ParseTimeArg("2026-08-10T11:00:00Z", now); err != nil || got.Hour() != 11 {
		t.Fatalf("RFC3339: %v %v", got, err)
	}
	if _, err := ParseTimeArg("yesterday-ish", now); err == nil {
		t.Fatal("garbage parsed")
	}
	if got, err := ParseTimeArg("", now); err != nil || !got.IsZero() {
		t.Fatalf("empty should be zero time, no error: %v %v", got, err)
	}
}
