package analytics

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/usage"
)

// DaySummary is one UTC day across every box.
type DaySummary struct {
	Date      string    `json:"date"`
	PV        int64     `json:"pv"`
	Bots      int64     `json:"bots"`
	Bytes     int64     `json:"bytes"`
	Visitors  int64     `json:"visitors"`
	Hours     [24]int64 `json:"hours"`
	Restarted bool      `json:"restarted"`
	// Pages is the day's page views by page, merged across boxes and
	// folded as the window's own Pages is. The console's pages view draws
	// each page's days from it; the API leaves it out.
	Pages map[string]int64 `json:"-"`
}

// Summary is what the tab and the API render: per-day rows plus totals.
// Visitors is the SUM of daily estimates (spec §3.3: "daily visitors,
// summed"), never a cross-day union.
type Summary struct {
	From, To       string
	Days           []DaySummary
	PV, Bots       int64
	Bytes          int64
	Visitors       int64
	Pages          map[string]int64
	Referers       map[string]int64
	Events         map[string]int64
	Countries      map[string]int64
	GeoSources     map[string]int64
	BotNames       map[string]int64
	Browsers       map[string]int64
	Devices        map[string]int64
	PagesApprox    bool
	ReferersApprox bool
	EventsApprox   bool
	Dropped        Dropped
	Boxes          []string
}

// Dates lists the UTC dates from from to to inclusive.
func Dates(from, to time.Time) []string {
	var out []string
	for d := from.UTC().Truncate(24 * time.Hour); !d.After(to.UTC()); d = d.Add(24 * time.Hour) {
		out = append(out, usage.DayOf(d))
	}
	return out
}

// ReadRange lists the app's boxes and reads each day file in the range,
// merging across boxes: counters sum, visitor sketches union per day,
// top-key summaries merge and re-fold. A missing day file is an empty
// day; a store error fails the read.
func ReadRange(ctx context.Context, s release.Store, sqid, app string, from, to time.Time) (Summary, error) {
	sum := Summary{From: usage.DayOf(from), To: usage.DayOf(to)}
	prefix, err := Prefix(sqid, app)
	if err != nil {
		return sum, err
	}
	boxDirs, err := s.ListDirs(ctx, prefix)
	if err != nil {
		return sum, err
	}
	for _, dir := range boxDirs {
		sum.Boxes = append(sum.Boxes, boxName(dir))
	}
	sort.Strings(sum.Boxes)
	pages, refs, events := NewTopK(), NewTopK(), NewTopK()
	countries, sources := map[string]int64{}, map[string]int64{}
	botNames, browsers, devices := map[string]int64{}, map[string]int64{}, map[string]int64{}
	for _, date := range Dates(from, to) {
		ds := DaySummary{Date: date}
		vis := &HLL{}
		dayPages := NewTopK()
		for _, box := range sum.Boxes {
			key, err := DayKey(sqid, app, box, date)
			if err != nil {
				return sum, err
			}
			raw, _, err := s.Get(ctx, key)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return sum, err
			}
			var day Day
			if err := json.Unmarshal(raw, &day); err != nil {
				return sum, err
			}
			for h, row := range day.Hours {
				if i, err := strconv.Atoi(h); err == nil && i >= 0 && i < 24 {
					ds.Hours[i] += row.PV
				}
				ds.PV += row.PV
				ds.Bots += row.Bots
				ds.Bytes += row.Bytes
			}
			if v, err := DecodeHLL(day.Visitors); err == nil {
				vis.Merge(v)
			}
			pages.Merge(TopKFrom(day.Pages))
			dayPages.Merge(TopKFrom(day.Pages))
			refs.Merge(TopKFrom(day.Referers))
			events.Merge(TopKFrom(day.Events))
			mergeCounts(countries, day.Countries, maxCountryKeys, nil)
			mergeCounts(sources, day.GeoSources, maxGeoSourceKeys, attributed)
			mergeCounts(botNames, day.BotNames, maxBotNameKeys, nil)
			mergeCounts(browsers, day.Browsers, maxBrowserKeys, nil)
			mergeCounts(devices, day.Devices, maxDeviceKeys, nil)
			sum.Dropped.E = addDrops(sum.Dropped.E, day.Dropped.E)
			sum.Dropped.A = addDrops(sum.Dropped.A, day.Dropped.A)
			sum.Dropped.Flush += day.Dropped.Flush
			ds.Restarted = ds.Restarted || day.Restarted
		}
		if !vis.Empty() {
			ds.Visitors = int64(math.Round(vis.Count()))
		}
		ds.Pages = dayPages.Fold()
		sum.Days = append(sum.Days, ds)
		sum.PV += ds.PV
		sum.Bots += ds.Bots
		sum.Bytes += ds.Bytes
		sum.Visitors += ds.Visitors
	}
	sum.Pages, sum.PagesApprox = pages.Fold(), pages.Approximate()
	sum.Referers, sum.ReferersApprox = refs.Fold(), refs.Approximate()
	sum.Events, sum.EventsApprox = events.Fold(), events.Approximate()
	sum.Countries, sum.GeoSources = countries, sources
	sum.BotNames, sum.Browsers, sum.Devices = botNames, browsers, devices
	return sum, nil
}

func boxName(dir string) string {
	t := strings.TrimSuffix(dir, "/")
	if i := strings.LastIndexByte(t, '/'); i >= 0 {
		return t[i+1:]
	}
	return t
}
