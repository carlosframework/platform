package usage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// EdgeRow is one route's traffic within one hour on one box.
type EdgeRow struct {
	Account  string `json:"account"`
	App      string `json:"app"`
	Requests int64  `json:"requests"`
	BytesOut int64  `json:"bytes_out"`
	// HopRequests/HopBytesOut are the SUBSET of Requests/BytesOut that
	// arrived over a verified backhaul hop (multi-region spec Part 3) — an
	// annotation inside the totals, never an addition to them: a consumer
	// that sums BytesOut already includes every hop byte, and must never add
	// HopBytesOut on top. They exist so the platform can see which traffic
	// crossed a region (its own egress is doubled by a hop) and so backhaul
	// can be priced later without a shape change; nothing bills them today.
	//
	// Additive and omitempty: a day object written before these existed
	// parses with both zero, one written after them is ignored field-for-
	// field by an older binary, and a single-region deployment's objects
	// stay byte-identical to what it wrote yesterday.
	HopRequests int64 `json:"hop_requests,omitempty"`
	HopBytesOut int64 `json:"hop_bytes_out,omitempty"`
	// RateShed and RateCeiling count the requests the per-instance rate
	// limit refused (or, in observe mode, would have refused): RateShed by
	// fair share while the instance was busy, RateCeiling by the per-client
	// backstop. Two counters because they mean different things: shedding is
	// the limit working under load, while backstop refusals of a real
	// customer mean the defaults are wrong. Both are inside Requests, never
	// added to it. Additive and omitempty, for the hop counters' reason.
	RateShed    int64 `json:"rate_shed,omitempty"`
	RateCeiling int64 `json:"rate_ceiling,omitempty"`
	// PlanThrottled counts requests refused because the account is slowed
	// down by its plan (plans 4c), apart from the per-instance rate limit's
	// two reasons. Inside Requests; additive and omitempty.
	PlanThrottled int64 `json:"plan_throttled,omitempty"`
	// ImageTransforms counts the image resize jobs this box ran for the app,
	// and ImageTransformMS their wall time in milliseconds (edge image resize
	// spec §10). A job is one worker given one image, whatever came of it; a
	// request answered from a stored copy has none. Not a part of Requests:
	// one job may serve many, and its visitor may have left. Data, priced
	// nowhere. Additive and omitempty.
	ImageTransforms  int64 `json:"image_transforms,omitempty"`
	ImageTransformMS int64 `json:"image_transform_ms,omitempty"`
}

// GuardHour is one hour's edge-protection counts for one host and owner:
// the requests the guard looked at, and those it only noted (watch) or
// refused (block). Additive and omitempty, like the counters on EdgeRow.
type GuardHour struct {
	Checked int64 `json:"checked,omitempty"`
	Watch   int64 `json:"watch,omitempty"`
	Block   int64 `json:"block,omitempty"`
}

// GuardTally is one host-owner's protection counts for the day: hourly
// counts, and a tally of which rule groups fired. It is keyed by GuardKey,
// and the owner is part of the key on purpose: when a host changes hands
// mid-hour both owners keep their own counts, where EdgeRow restarts its
// counters (SetOwner) and so would otherwise show one account the other's
// bad traffic.
type GuardTally struct {
	Host    string               `json:"host,omitempty"`
	Account string               `json:"account,omitempty"`
	App     string               `json:"app,omitempty"`
	Hours   map[string]GuardHour `json:"hours,omitempty"`
	Groups  map[string]int64     `json:"groups,omitempty"`
}

// GuardDelta is what the edge meter accumulates for one host-owner between
// flushes, before AddFlush folds it into the day.
type GuardDelta struct {
	Host, Account, App string
	Checked, Watch     int64
	Block              int64
	Groups             map[string]int64
}

// GuardKey is the key of a host-owner's tally on the day, and of its delta
// in a flush.
func GuardKey(host, account, app string) string {
	return host + "|" + account + "|" + app
}

// GuardGroupCap bounds how many group names one tally holds, "other"
// included, so a scanner that invents a new rule group per request cannot
// grow the day object without limit. GuardGroupOther takes the overflow.
const (
	GuardGroupCap   = 32
	GuardGroupOther = "other"
)

// AddGroup adds n to a group's count. A group already in the map always
// sums; a new one is admitted only while fewer than GuardGroupCap-1 named
// groups exist, so there is always room for "other", which takes the rest.
func AddGroup(groups map[string]int64, group string, n int64) {
	if _, ok := groups[group]; !ok && group != GuardGroupOther {
		named := len(groups)
		if _, ok := groups[GuardGroupOther]; ok {
			named--
		}
		if named >= GuardGroupCap-1 {
			group = GuardGroupOther
		}
	}
	groups[group] += n
}

// EdgeFlush is what one meter drain hands to UpsertEdgeDay: the traffic
// rows by host, and the protection counts by GuardKey.
type EdgeFlush struct {
	Rows  map[string]EdgeRow
	Guard map[string]GuardDelta
	// Instances is the per-instance meter's drain. UpsertEdgeDay ignores it:
	// it belongs to the usage/instances/ family, not the old day file.
	// Instances is in memory only, never serialised: the instance family has
	// its own object shape.
	Instances map[InstanceBucket]InstanceCount `json:"-"`
}

// SetOwner labels the row with the route's current account and app. When
// that changes who owns a row, the rate-limit refusal counters start again
// from zero first: the owner reads them back (the console's rate-limit GET
// filters rows by account and app), and the previous owner's refusals are
// not the new owner's to see. So do the image job counters: a new owner that
// resizes nothing has no jobs, and the old owner's few in that hour, priced
// nowhere, are let go. Requests, BytesOut and the hop subset carry on
// summing under the new label as they always have (modelling grade, see
// AddFlush).
func (r *EdgeRow) SetOwner(account, app string) {
	if r.Account != account || r.App != app {
		r.RateShed, r.RateCeiling, r.PlanThrottled = 0, 0, 0
		r.ImageTransforms, r.ImageTransformMS = 0, 0
	}
	r.Account, r.App = account, app
}

// EdgeDay is usage/edge/<box>/days/<date>.json — a box's edge traffic for
// one UTC day, hour-bucketed like metrics.DayRollup. Unlike metrics there is
// no separate raw-chunk family: the 5-minute flush CAS-merges deltas
// straight into this object, which is both the durability write and the
// rollup.
type EdgeDay struct {
	V     int                           `json:"v"` // 1
	Box   string                        `json:"box"`
	Date  string                        `json:"date"`
	Hours map[string]map[string]EdgeRow `json:"hours"` // "09" -> host -> row
	// Guard is the day's edge-protection tally per host-owner, keyed by
	// GuardKey. Additive and omitempty: a day written before it parses with
	// it nil, and a box that catches nothing writes the object it always did.
	Guard map[string]GuardTally `json:"guard,omitempty"`
}

// EdgeDayKey is the bucket key for a box's day object.
func EdgeDayKey(box, date string) string {
	return "usage/edge/" + box + "/days/" + date + ".json"
}

// EdgeDaysPrefix is the List prefix for a box's day objects.
func EdgeDaysPrefix(box string) string { return "usage/edge/" + box + "/days/" }

// EdgeBoxesPrefix is the ListDirs prefix that discovers metering boxes.
const EdgeBoxesPrefix = "usage/edge/"

// AddFlush folds a drained flush into the day's hour bucket. Rows sum
// counters and refresh the route identity (a host re-pointed to a new app
// mid-hour lands on the later identity — modelling grade); the rate-limit
// and image job counters are the exception: a new identity starts them afresh
// (SetOwner).
// Each guard delta sums into the tally for its host-owner, whose key carries
// the owner, so a host that changes hands keeps both owners' counts apart.
func (d *EdgeDay) AddFlush(hour string, f EdgeFlush) {
	if d.Hours == nil {
		d.Hours = map[string]map[string]EdgeRow{}
	}
	rows := d.Hours[hour]
	if rows == nil {
		rows = map[string]EdgeRow{}
		d.Hours[hour] = rows
	}
	d.addGuard(hour, f.Guard)
	for host, delta := range f.Rows {
		row := rows[host]
		row.SetOwner(delta.Account, delta.App)
		row.Requests += delta.Requests
		row.BytesOut += delta.BytesOut
		row.HopRequests += delta.HopRequests
		row.HopBytesOut += delta.HopBytesOut
		row.RateShed += delta.RateShed
		row.RateCeiling += delta.RateCeiling
		row.PlanThrottled += delta.PlanThrottled
		row.ImageTransforms += delta.ImageTransforms
		row.ImageTransformMS += delta.ImageTransformMS
		rows[host] = row
	}
}

// addGuard sums each delta into its host-owner's tally for the hour. Group
// names go in sorted order, so when a tally is at its cap the same flush
// always overflows the same names into "other".
func (d *EdgeDay) addGuard(hour string, deltas map[string]GuardDelta) {
	if len(deltas) == 0 {
		return
	}
	if d.Guard == nil {
		d.Guard = map[string]GuardTally{}
	}
	for key, delta := range deltas {
		t := d.Guard[key]
		t.Host, t.Account, t.App = delta.Host, delta.Account, delta.App
		if t.Hours == nil {
			t.Hours = map[string]GuardHour{}
		}
		h := t.Hours[hour]
		h.Checked += delta.Checked
		h.Watch += delta.Watch
		h.Block += delta.Block
		t.Hours[hour] = h
		if len(delta.Groups) > 0 {
			if t.Groups == nil {
				t.Groups = map[string]int64{}
			}
			names := make([]string, 0, len(delta.Groups))
			for g := range delta.Groups {
				names = append(names, g)
			}
			sort.Strings(names)
			for _, g := range names {
				AddGroup(t.Groups, g, delta.Groups[g])
			}
		}
		d.Guard[key] = t
	}
}

// UpsertEdgeDay CAS-merges a flush into the box's day object for now's UTC
// day and hour: read (etag), add, conditional put; on ErrCASConflict re-read
// and retry, three attempts. An empty flush writes nothing.
func UpsertEdgeDay(ctx context.Context, s release.Store, box string, now time.Time, f EdgeFlush) error {
	if len(f.Rows) == 0 && len(f.Guard) == 0 {
		return nil
	}
	date, hour := DayOf(now), HourLabel(now)
	key := EdgeDayKey(box, date)
	for attempt := 0; attempt < 3; attempt++ {
		day := EdgeDay{V: 1, Box: box, Date: date}
		raw, etag, err := s.Get(ctx, key)
		switch {
		case err == nil:
			if uerr := json.Unmarshal(raw, &day); uerr != nil {
				return fmt.Errorf("usage: parse %s: %w", key, uerr)
			}
		case errors.Is(err, os.ErrNotExist):
			etag = "" // create-only Put
		default:
			return err
		}
		day.AddFlush(hour, f)
		out, err := json.Marshal(day)
		if err != nil {
			return err
		}
		if _, err := s.Put(ctx, key, out, etag); err == nil {
			return nil
		} else if !errors.Is(err, release.ErrCASConflict) {
			return err
		}
	}
	return fmt.Errorf("usage: %s: lost CAS race three times", key)
}
