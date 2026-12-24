// /fleet/backups and GET /api/cli/system/backups (member backups slice
// 2b, Task 7): the operator view of Task 6 (fleetbackups.go) as a page in
// the operator shell, and as JSON for `carlos system`. The page is a
// function of the view alone, ages and dates included (read against the
// view's GeneratedAt), so the JSON is exactly what the page rendered.

package console

import (
	"log"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/backupswords"
	"github.com/carlosframework/platform/internal/plaincopy"
)

// fleetBackupsWords is the page's words; fbCopy holds them.
type fleetBackupsWords struct {
	Rail, Lede, RegionHeading                              string
	PassedLabel, PassedDetail, FailedLabel, FailedDetail   string
	NeverLabel, OldestLabel                                string
	AgeHour, AgeHours, AgeDay, AgeDays, AgeNow             string
	BoxesHeading, BoxesBox, BoxesLast, BoxesProblem        string
	BoxesNever, ChipQuiet, ChipStatusStale, ChipUnreadable string
	InstancesHeading, InstancesCopy, InstancesWhy          string
	InstancesCount                                         string
	NotReachedLabel, NotReachedValue, OffsiteLabel         string
	OffsiteNone, PrefixLabel                               string
	BannerPartial, BannerNotLoaded, BannerEmpty            string
	BannerFailed                                           string
	ChipCopied, ChipNotCopied, ChipNotShown                string
	DailyHeading, DailyResult, DailyCount, DailyCopied     string
	ConsoleLabel, ConsoleOff, ConsoleStarting              string
	ConsoleCopied, ConsoleBehind, ConsoleStopped           string
	reasons                                                map[string]string
	noCopyOrder, notShownOrder                             []string
	dailyReasons                                           map[string]string
	dailyOrder                                             []string
}

// fbCopy is the page's words: the approved copy of the slice 2b review
// (docs/superpowers/plans/member-backups-slice2b-copy.json, ids
// fleetbackups.*), verbatim. {region} and {n} are filled in when shown.
// The instances table's chips are slice 1's (backupswords), so operators
// and owners use the same words.
var fbCopy = fleetBackupsWords{
	Rail:             "Backups",
	Lede:             "What the nightly restore tests found, region by region.",
	RegionHeading:    "{region}",
	PassedLabel:      "Passed in 7 days",
	PassedDetail:     "of {n} copied instances",
	FailedLabel:      "Failed",
	FailedDetail:     "See alerts",
	NeverLabel:       "Never tested",
	OldestLabel:      "Oldest test",
	AgeHour:          "1 hour ago",
	AgeHours:         "{n} hours ago",
	AgeDay:           "1 day ago",
	AgeDays:          "{n} days ago",
	AgeNow:           "within the hour",
	BoxesHeading:     "Boxes to look at",
	BoxesBox:         "Box",
	BoxesLast:        "Last test",
	BoxesProblem:     "Problem",
	BoxesNever:       "never",
	ChipQuiet:        "No recent test",
	ChipStatusStale:  "Status stale",
	ChipUnreadable:   "Record unreadable",
	InstancesHeading: "Instances",
	InstancesCopy:    "Copy",
	InstancesWhy:     "Why",
	InstancesCount:   "Count",
	NotReachedLabel:  "Not reached last run",
	NotReachedValue:  "Not available yet",
	OffsiteLabel:     "Off-account copy",
	OffsiteNone:      "No record",
	PrefixLabel:      "Tests refused: storage prefix differs",
	BannerPartial:    "Some test records couldn't be read, so these counts may be low.",
	BannerNotLoaded:  "Restore tests haven't been read yet.",
	BannerEmpty:      "No box has published a restore test yet.",
	BannerFailed:     "The restore tests couldn't be read just now. Try again in a minute.",
	ChipCopied:       backupswords.ChipCopied,
	ChipNotCopied:    backupswords.ChipNotCopied,
	ChipNotShown:     backupswords.ChipNotShown,
	reasons: map[string]string{
		backupReasonNoSleep:     "Never sleeps",
		backupReasonOwnAddress:  "Runs outside the platform",
		backupReasonDemo:        "Demo",
		backupReasonNotInstance: "Redirect or site",
		backupReasonPooled:      "Pooled",
		backupReasonFleet:       "Own servers",
	},
	noCopyOrder:   []string{backupReasonNoSleep, backupReasonOwnAddress, backupReasonNotInstance, backupReasonDemo},
	notShownOrder: []string{backupReasonPooled, backupReasonFleet},
	// The Daily copies table: the approved copy of the plain-backup review
	// (~/amadan.net/carlos/copy-plain-backup/copy-review/result.json, ids
	// fleetbackups.daily.*), verbatim, in the approved mockup's row order.
	ConsoleLabel:    "Console database",
	ConsoleOff:      "Not copied by this console",
	ConsoleStarting: "Starting",
	ConsoleCopied:   "Copied",
	ConsoleBehind:   "Behind",
	ConsoleStopped:  "Not copied",
	DailyHeading:    "Daily copies",
	DailyResult:     "Last attempt",
	DailyCount:      "Hosts",
	DailyCopied:     "Copied in the last 2 days",
	dailyReasons: map[string]string{
		string(plaincopy.Off):              "Switched off on the box",
		string(plaincopy.Scope):            "Not covered yet",
		string(plaincopy.HA):               "High availability, not covered yet",
		string(plaincopy.Claims):           "Box has claims on",
		string(plaincopy.Trashed):          "App in trash",
		string(plaincopy.Plan):             "Not in the account's plan",
		string(plaincopy.BucketUnverified): "Data bucket not verified",
		string(plaincopy.TooLarge):         "Over 4 GiB",
		string(plaincopy.RecordChanged):    "Record changed during the test",
		string(plaincopy.PutFailed):        "Upload failed",
		string(plaincopy.NotSafe):          "Restored file not safe to upload",
	},
	dailyOrder: []string{
		string(plaincopy.Off), string(plaincopy.Plan), string(plaincopy.Scope), string(plaincopy.HA),
		string(plaincopy.Trashed), string(plaincopy.TooLarge), string(plaincopy.RecordChanged),
		string(plaincopy.PutFailed), string(plaincopy.NotSafe), string(plaincopy.Claims),
		string(plaincopy.BucketUnverified),
	},
}

// fleetBackupsPage is the page's data. Banner is the one page-level state
// line ("" when the view is whole), BannerTone its callout tone ("" for
// the neutral callout). A view that failed to build has no regions and
// the failed banner alone (fleetBackupsPageFailed).
type fleetBackupsPage struct {
	Banner, BannerTone, BannerIcon string
	Console                        fleetBackupsPageConsole
	Regions                        []fleetBackupsPageRegion
}

// fleetBackupsPageRegion is one region's block. Stats is nil until the
// restore tests have been read, and then the tiles, the boxes table and
// the prefix row are left out; the instances table and the not-reached
// and off-account rows always show.
type fleetBackupsPageRegion struct {
	Heading    string
	Stats      []opStat
	Boxes      []fleetBackupsPageBox
	Classes    []fleetBackupsPageClass
	Daily      []fleetBackupsPageDaily
	ShowPrefix bool
	Prefix     string
	PrefixChip bool
	Offsite    string
}

// fleetBackupsPageDaily is a row of the Daily copies table: Label in a
// status pill of Tone when Tone is set, as plain text otherwise, or as
// code when Code (a reason the copy has no words for, shown as its code).
type fleetBackupsPageDaily struct {
	Label, Tone string
	Code        bool
	Count       string
}

// fleetBackupsPageBox is a box to look at. Last is an age, "never", or ""
// for a box whose record never read; At is its time for <time datetime>.
type fleetBackupsPageBox struct {
	Box, Name, Last, At string
	Chips               []opPill
}

// fleetBackupsPageClass is a row of the instances table. Why is "" for
// the copied row and for a reason the copy has no label for.
type fleetBackupsPageClass struct {
	Chip  opPill
	Why   string
	Count string
}

// W is the page's words, for the template.
func (*fleetBackupsPage) W() *fleetBackupsWords { return &fbCopy }

// fleetBackupsPageOf is the page for v. Banners: not loaded alone, else
// partial, else no records; one line at most. Partial wins over no
// records: a walk that missed something leaves the counts low even before
// the first publication, and the empty state would hide that. Partial is
// in the warning tone, as failed restores are: it says the counts may be
// low, not that anything failed.
func fleetBackupsPageOf(v fleetBackupsView) *fleetBackupsPage {
	p := &fleetBackupsPage{}
	switch {
	case !v.Loaded:
		p.Banner, p.BannerIcon = fbCopy.BannerNotLoaded, "info"
	case !v.Complete:
		p.Banner, p.BannerTone, p.BannerIcon = fbCopy.BannerPartial, "warning", "triangle-alert"
	case v.NoRecords:
		p.Banner, p.BannerIcon = fbCopy.BannerEmpty, "info"
	}
	p.Console = fleetBackupsConsoleRow(v.Console)
	now := v.GeneratedAt
	for _, g := range v.Regions {
		r := fleetBackupsPageRegion{
			Heading: strings.ReplaceAll(fbCopy.RegionHeading, "{region}", g.Label),
			Classes: fleetBackupsClassRows(g.Classes),
		}
		if g.Offsite == fleetBackupsOffsiteNoRecord {
			r.Offsite = fbCopy.OffsiteNone
		}
		if v.Loaded {
			r.Stats = fleetBackupsStats(g, now)
			r.Boxes = fleetBackupsBoxRows(g, now)
			r.ShowPrefix, r.Prefix, r.PrefixChip = true, opNumber(g.PrefixRefused), g.PrefixRefused > 0
			r.Daily = fleetBackupsDailyRows(g.Daily)
		}
		p.Regions = append(p.Regions, r)
	}
	return p
}

// fleetBackupsPageFailed is the page when the view failed to build: the
// failed banner in the negative callout, and nothing under it.
func fleetBackupsPageFailed() *fleetBackupsPage {
	return &fleetBackupsPage{Banner: fbCopy.BannerFailed, BannerTone: "negative", BannerIcon: "triangle-alert"}
}

// fleetBackupsStats is the four tiles. A failed count above zero is in
// the warning tone and links to the alerts; zero is plain. The oldest
// test is an age with its date, and empty when there is none.
func fleetBackupsStats(g fleetBackupsRegion, now time.Time) []opStat {
	passed := opStat{Label: fbCopy.PassedLabel, Value: opNumber(g.Tests.PassedWeek),
		Note: strings.ReplaceAll(fbCopy.PassedDetail, "{n}", opNumber(g.Classes.Replicated))}
	failed := opStat{Label: fbCopy.FailedLabel, Value: opNumber(g.Tests.Failed)}
	if g.Tests.Failed > 0 {
		failed.Href, failed.Link, failed.Warn = "/fleet/alerts", fbCopy.FailedDetail, true
	}
	never := opStat{Label: fbCopy.NeverLabel, Value: opNumber(g.Tests.NeverTested)}
	oldest := opStat{Label: fbCopy.OldestLabel}
	if at := g.Tests.OldestAt; at != nil {
		oldest.Value = fleetBackupsAge(*at, now)
		oldest.Note = backupswords.Date(at.UTC(), now.UTC(), "Mon 2 Jan")
	}
	return []opStat{passed, failed, never, oldest}
}

// fleetBackupsBoxRows is the boxes table: each quiet box (with "never"
// when it has no record), its status stale and unreadable chips beside
// the first, then each box that is only unreadable, with no last test.
func fleetBackupsBoxRows(g fleetBackupsRegion, now time.Time) []fleetBackupsPageBox {
	warn := func(label string) opPill { return opPill{Label: label, Tone: "warning"} }
	var out []fleetBackupsPageBox
	for _, b := range g.QuietBoxes {
		row := fleetBackupsPageBox{Box: b.Box, Last: fbCopy.BoxesNever, Chips: []opPill{warn(fbCopy.ChipQuiet)}}
		if b.Name != b.Box {
			row.Name = b.Name
		}
		if b.LastRecord != nil {
			row.Last, row.At = fleetBackupsAge(*b.LastRecord, now), b.LastRecord.UTC().Format(time.RFC3339)
		}
		if b.StatusStale {
			row.Chips = append(row.Chips, warn(fbCopy.ChipStatusStale))
		}
		if b.Unreadable {
			row.Chips = append(row.Chips, warn(fbCopy.ChipUnreadable))
		}
		out = append(out, row)
	}
	for _, ref := range g.UnreadableBoxes {
		out = append(out, fleetBackupsPageBox{Box: ref, Chips: []opPill{warn(fbCopy.ChipUnreadable)}})
	}
	return out
}

// fleetBackupsClassRows is the instances table: the copied row first,
// whatever its count, then each reason not copied and each reason not
// shown with a count, in a fixed order; a reason the copy has no label
// for comes last in its chip's rows, its Why empty.
func fleetBackupsClassRows(c fleetBackupsClasses) []fleetBackupsPageClass {
	out := []fleetBackupsPageClass{{Chip: opPill{Label: fbCopy.ChipCopied, Tone: "neutral"}, Count: opNumber(c.Replicated)}}
	add := func(counts map[string]int, order []string, chip opPill) {
		seen := map[string]bool{}
		for _, reason := range order {
			seen[reason] = true
			if n := counts[reason]; n > 0 {
				out = append(out, fleetBackupsPageClass{Chip: chip, Why: fbCopy.reasons[reason], Count: opNumber(n)})
			}
		}
		var rest []string
		for reason, n := range counts {
			if !seen[reason] && n > 0 {
				rest = append(rest, reason)
			}
		}
		sort.Strings(rest)
		for _, reason := range rest {
			out = append(out, fleetBackupsPageClass{Chip: chip, Why: fbCopy.reasons[reason], Count: opNumber(counts[reason])})
		}
	}
	add(c.NoCopy, fbCopy.noCopyOrder, opPill{Label: fbCopy.ChipNotCopied, Tone: "warning"})
	add(c.NotShown, fbCopy.notShownOrder, opPill{Label: fbCopy.ChipNotShown, Tone: "neutral"})
	return out
}

// fleetBackupsDailyRows is the Daily copies table (plain-backup Task 0's
// mockup): copied first, in the success tone, then each reason with
// hosts in the mockup's order, an upload failure in the warning tone and
// the rest as plain text, then any reason the copy has no words for, by
// code. Only rows with hosts; none at all (nil d, or nothing counted)
// leaves the table out.
func fleetBackupsDailyRows(d *fleetBackupsDaily) []fleetBackupsPageDaily {
	if d == nil {
		return nil
	}
	var out []fleetBackupsPageDaily
	if d.Copied > 0 {
		out = append(out, fleetBackupsPageDaily{Label: fbCopy.DailyCopied, Tone: "success", Count: opNumber(d.Copied)})
	}
	seen := map[string]bool{}
	for _, reason := range fbCopy.dailyOrder {
		seen[reason] = true
		if n := d.Reasons[reason]; n > 0 {
			row := fleetBackupsPageDaily{Label: fbCopy.dailyReasons[reason], Count: opNumber(n)}
			if reason == string(plaincopy.PutFailed) {
				row.Tone = "warning"
			}
			out = append(out, row)
		}
	}
	var rest []string
	for reason, n := range d.Reasons {
		if !seen[reason] && n > 0 {
			rest = append(rest, reason)
		}
	}
	sort.Strings(rest)
	for _, reason := range rest {
		out = append(out, fleetBackupsPageDaily{Label: reason, Code: true, Count: opNumber(d.Reasons[reason])})
	}
	return out
}

// fleetBackupsAge is how long before now at was: within the hour, then
// in hours under two days, then in days.
func fleetBackupsAge(at, now time.Time) string {
	d := now.Sub(at)
	switch {
	case d < time.Hour:
		return fbCopy.AgeNow
	case d < 48*time.Hour:
		return fleetBackupsCount(int(d/time.Hour), fbCopy.AgeHour, fbCopy.AgeHours)
	default:
		return fleetBackupsCount(int(d/(24*time.Hour)), fbCopy.AgeDay, fbCopy.AgeDays)
	}
}

func fleetBackupsCount(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return strings.ReplaceAll(many, "{n}", strconv.Itoa(n))
}

// handleFleetBackups is /fleet/backups, behind operatorOnly. A view that
// fails to build is a 502 whose page is its header and the failed banner.
func (s *Server) handleFleetBackups(w http.ResponseWriter, r *http.Request) {
	addr, raw, ok := s.operatorOnly(w, r)
	if !ok {
		return
	}
	p := s.opPage(addr, raw, "backups")
	status := http.StatusOK
	v, err := s.fleetBackups(r.Context(), time.Now())
	v.Console = s.consoleBackupView(time.Now())
	if err != nil {
		log.Printf("console: fleet backups page: %v", err)
		status, p.FleetBackups = http.StatusBadGateway, fleetBackupsPageFailed()
		if v.Console != nil {
			// Known without the bucket, and most wanted when it cannot answer.
			p.FleetBackups.Console = fleetBackupsConsoleRow(v.Console)
		}
	} else {
		p.FleetBackups = fleetBackupsPageOf(v)
	}
	s.render(w, status, "fleet_backups", p)
}

// handleAPISystemBackups is GET /api/cli/system/backups: the page's view
// as JSON, for an ops-account owner or a system operator (apiSystemRoller,
// the gate of `carlos system status`; B-2). Closed to every service
// credential by its route's empty Set. A failed build is a 502 with the
// page's failed banner as the error.
func (s *Server) handleAPISystemBackups(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if _, _, ok := s.apiSystemRoller(w, r); !ok {
		return
	}
	v, err := s.fleetBackups(r.Context(), time.Now())
	v.Console = s.consoleBackupView(time.Now())
	if err != nil {
		log.Printf("console: api system backups: %v", err)
		writeJSON(w, http.StatusBadGateway, struct {
			Error   string               `json:"error"`
			Console *fleetBackupsConsole `json:"console_database,omitempty"`
		}{fbCopy.BannerFailed, v.Console}) // as the page: known without the bucket
		return
	}
	writeJSON(w, http.StatusOK, v)
}
