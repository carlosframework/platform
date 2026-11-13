package backupswords

import (
	"fmt"
	"strings"
	"time"
)

// The backups door's API values (the console's backupsView): its classes,
// its reasons and its files values. The console's own constants are these,
// so the door and Show can't name a value two ways.
const (
	ClassReplicated = "replicated"
	ClassNoCopy     = "no_copy"
	ClassNotShown   = "not_shown"

	ReasonNotInstance = "not_instance"
	ReasonOwnAddress  = "own_address"
	ReasonNoSleep     = "no_sleep"
	ReasonDemo        = "demo"
	ReasonPooled      = "pooled"
	ReasonFleet       = "fleet"
	ReasonOtherRegion = "other_region"
	ReasonNothing     = "nothing_replicated"
	ReasonTooLarge    = "too_large_to_plan"
	ReasonUnavailable = "unavailable"

	FilesNotCopied = "not_copied"
	FilesNotShown  = "not_shown"
)

// Input is what Show needs about one instance's copy: the door's answer
// (Class, Reason, RegionLabel, SavedAt from copied_to.written_at,
// HistoryFrom, Files), whether the instance was born HA, the instance and
// its app for the db pull commands, and the clock.
type Input struct {
	Class, Reason string
	// RegionLabel fills {region} in the other-region line.
	RegionLabel string
	// SavedAt is when the copy's newest change was written, nil when the
	// copy wasn't read. HistoryFrom is the oldest point it reaches, nil
	// when not known.
	SavedAt, HistoryFrom *time.Time
	Files                string
	HABorn               bool
	Host, App            string
	// Test is the instance's last accepted restore test (the door's
	// last_test), nil when there is none.
	Test *TestInput
	Now  time.Time
}

// TestInput is the door's last_test: the result (passed or failed), when
// the test reached it, the newest change in the copy it restored (kept in
// the JSON, not shown: layout decision, Task 0), and whether a failure's
// alert reaches an operator (operators_alerted).
type TestInput struct {
	Result        string
	At            time.Time
	CopyWrittenAt *time.Time
	Alerted       bool
}

// The door's last_test results.
const (
	TestResultPassed = "passed"
	TestResultFailed = "failed"
)

// Display is what the page and the CLI show, before either lays it out.
// Every time is UTC.
type Display struct {
	// Tiles is whether the three tiles (or the CLI's three rows) show: the
	// copy was read and its newest point is known.
	Tiles bool
	// SavedAt, SavedTime ("14:02 UTC") and SavedDay (SavedToday, or the
	// weekday and date, with the year when it isn't now's) are the first
	// tile.
	SavedAt             time.Time
	SavedTime, SavedDay string
	// HistoryAt and HistoryDay ("4 Nov") are the second tile; HistoryAt is
	// nil and HistoryDay "" when the history's start isn't known.
	HistoryAt  *time.Time
	HistoryDay string
	// DBChip and FilesChip are the "What we keep" rows; a Gap chip is a
	// known gap (Not copied), the rest are neutral.
	DBChip, FilesChip string
	DBGap, FilesGap   bool
	// Why is the one reason line, "" for none.
	Why string
	// PullLatest and PullAt are the two db pull commands, "" when db pull
	// can't serve the instance.
	PullLatest, PullAt string
	// TestTile is whether the Restore test tile (the CLI's test row)
	// shows: beside the other two whenever they show, and alone when they
	// don't and there is a test, so a failure is never hidden because the
	// copy's position couldn't be read (layout decision, Task 0).
	TestTile bool
	// TestValue is TestPassed or TestFailed, "" with no test (the page
	// shows the unknown dash, the CLI nothing). TestDetail is TestWhen
	// filled in, or TestNone with no test; TestAt is the test's time (zero
	// with none). TestNote is TestAlerted or "". TestGap is a failure: the
	// warning tone.
	TestValue, TestDetail, TestNote string
	TestAt                          time.Time
	TestGap                         bool
}

// Show decides what the Backups section says about in. The reasons map to
// the approved lines; too_large_to_plan and unavailable read "Can't read
// now" with no line. db pull serves a replicated instance, one in another
// region (it forwards there) and one too large for the console to plan
// (it plans it locally). A class or files value this binary doesn't know
// reads "Not shown here"; a reason it doesn't know gives no line. The
// Restore test tile shows in.Test when it is passed or failed, and the
// slice 1 "not shown yet" otherwise.
func Show(in Input) Display {
	now := in.Now.UTC()
	d := Display{FilesChip: ChipNotCopied, FilesGap: true}
	if in.HABorn || (in.Files != "" && in.Files != FilesNotCopied) {
		d.FilesChip, d.FilesGap = ChipNotShown, false
	}
	pull := false
	switch in.Class {
	case ClassReplicated:
		d.DBChip, pull = ChipCopied, true
	case ClassNoCopy:
		d.DBChip, d.DBGap = ChipNotCopied, true
	default:
		d.DBChip = ChipNotShown
	}
	switch in.Reason {
	case ReasonNoSleep:
		d.Why = WhyNoSleep
	case ReasonOwnAddress:
		d.Why = WhyOwnAddress
	case ReasonNotInstance:
		d.Why = strings.ReplaceAll(WhyNotInstance, "{host}", in.Host)
	case ReasonDemo:
		d.Why = WhyDemo
	case ReasonPooled:
		d.Why = WhyPooled
	case ReasonFleet:
		d.Why = WhyFleet
	case ReasonOtherRegion:
		d.Why = strings.ReplaceAll(WhyOtherRegion, "{region}", in.RegionLabel)
		pull = true
	case ReasonNothing:
		d.DBChip, d.Why = ChipNothingYet, WhyNothingYet
	case ReasonTooLarge:
		d.DBChip = ChipUnavailable
		pull = true
	case ReasonUnavailable:
		d.DBChip = ChipUnavailable
	}
	var from *time.Time
	if in.Class == ClassReplicated && in.SavedAt != nil {
		saved := in.SavedAt.UTC()
		d.Tiles, d.SavedAt, d.SavedTime = true, saved, saved.Format("15:04")+" UTC"
		d.SavedDay = Date(saved, now, "Mon 2 Jan")
		if saved.Year() == now.Year() && saved.YearDay() == now.YearDay() {
			d.SavedDay = SavedToday
		}
		if in.HistoryFrom != nil {
			h := in.HistoryFrom.UTC()
			from = &h
			d.HistoryAt, d.HistoryDay = &h, Date(h, now, "2 Jan")
		}
	}
	d.TestDetail = TestNone
	if t := in.Test; t != nil && (t.Result == TestResultPassed || t.Result == TestResultFailed) {
		at := t.At.UTC()
		day := Date(at, now, "Mon 2 Jan")
		if at.Year() == now.Year() && at.YearDay() == now.YearDay() {
			day = SavedToday
		}
		d.TestAt, d.TestValue = at, TestPassed
		d.TestDetail = strings.NewReplacer("{day}", day, "{time}", at.Format("15:04")).Replace(TestWhen)
		if t.Result == TestResultFailed {
			d.TestValue, d.TestGap = TestFailed, true
			if t.Alerted {
				d.TestNote = TestAlerted
			}
		}
	}
	d.TestTile = d.Tiles || d.TestValue != ""
	if pull {
		// db pull needs --out, a path that doesn't exist yet: the host's
		// first label, and for --at the time too, so the two don't clash.
		file, _, _ := strings.Cut(in.Host, ".")
		at := AtExample(from, now)
		d.PullLatest = fmt.Sprintf("carlos db pull --app %s --instance %s --out %s.db", in.App, in.Host, file)
		d.PullAt = fmt.Sprintf("carlos db pull --app %s --instance %s --at %s --out %s-%s.db",
			in.App, in.Host, at.Format(time.RFC3339), file, at.Format("20060102T1504Z"))
	}
	return d
}

// Date is t in layout, with the year when it isn't now's.
func Date(t, now time.Time, layout string) string {
	if t.Year() != now.Year() {
		layout += " 2006"
	}
	return t.Format(layout)
}

// AtExample is the --at in the second command: a day before now, on the
// hour, unless the kept history starts later, and then the first whole
// minute inside it. db pull refuses a time after now and one before the
// history.
func AtExample(from *time.Time, now time.Time) time.Time {
	at := now.UTC().Add(-24 * time.Hour).Truncate(time.Hour)
	if from == nil || !at.Before(*from) {
		return at
	}
	at = from.Truncate(time.Minute)
	if at.Before(*from) {
		at = at.Add(time.Minute)
	}
	if at.After(now) {
		at = *from
	}
	return at
}
