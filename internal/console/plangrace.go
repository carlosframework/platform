package console

import "time"

// Plans 4a (spec §6): one engine for warnings, grace and notice. A row per
// account per cap says where the account stands; evaluateCap moves it on
// from a fresh measurement, and afterGraceDue is the one question Plan 4b's
// after-grace stages ask of it. Nothing here refuses or slows anything.

// capID names a measured cap. The strings are stored and sent; keep them.
type capID string

const (
	capRunningThings capID = "running_things" // count
	capStorage       capID = "storage"        // bytes, per account
	capEmail         capID = "email"          // sends, per UTC day
	capBandwidth     capID = "bandwidth"      // bytes, per UTC month
	capPDF           capID = "pdf"            // renders, per UTC month
	capMedia         capID = "media"          // allowance minutes charged, per UTC month (internal/mediajobs)
	capAwakeHours    capID = "awake_hours"    // hours, per UTC month
	capSidecars      capID = "sidecars"       // workers beyond the per-app cap, summed; lapse only
	capCustomDomains capID = "custom_domains" // custom domains on a plan without them; lapse only
	capUnpaidBoxes   capID = "unpaid_boxes"   // managed boxes nobody pays for any more (boxlapse.go)
)

// capOrder is the order caps are listed in, everywhere.
var capOrder = []capID{capRunningThings, capStorage, capEmail, capBandwidth, capPDF, capMedia, capAwakeHours, capSidecars, capCustomDomains, capUnpaidBoxes}

// leftoverCap names the caps only a lapse measures (plans 4d): what an
// account kept from a plan, or from a box subscription, it no longer has. Their level is ok (nothing
// left over) or over (anything left over), never warn or ceiling; grace is
// 7 days and they have no period.
func leftoverCap(c capID) bool {
	return c == capSidecars || c == capCustomDomains || c == capUnpaidBoxes
}

// capLevel is how close to its limit an account is on one cap.
type capLevel string

const (
	levelOK      capLevel = "ok"      // under 80%
	levelWarn    capLevel = "warn"    // 80% up to the limit
	levelOver    capLevel = "over"    // past the limit: in grace
	levelCeiling capLevel = "ceiling" // 2x the limit, for caps whose grace is "up to 2x"
)

func (l capLevel) over() bool { return l == levelOver || l == levelCeiling }

// capState is one plan_cap_state row. A zero time is unset.
type capState struct {
	AccountID   int64
	Cap         capID
	Period      string // "" counts and sizes, "2006-01-02" email, "2006-01" monthly
	Level       capLevel
	Used, Limit int64
	FirstOver   time.Time // when this period's over began
	GraceEnds   time.Time
	WarnedAt    time.Time // the 80% warning went out this period
	RemindedAt  time.Time // the last over notice or reminder went out
	NoticeAt    time.Time // an owner received notice after the cap went over
	UpdatedAt   time.Time
}

// capPeriod is the window a cap's usage counts over: a daily cap rolls at
// UTC midnight, a monthly one at the UTC month, counts and sizes never.
func capPeriod(c capID, now time.Time) string {
	switch c {
	case capEmail:
		return now.UTC().Format("2006-01-02")
	case capBandwidth, capPDF, capMedia, capAwakeHours:
		return now.UTC().Format("2006-01")
	}
	return ""
}

// hasCeiling: email, bandwidth, PDFs, media minutes and awake hours give
// grace "up to 2x" (spec §6), so 2x is a level of its own. Counts and sizes
// do not.
func hasCeiling(c capID) bool {
	return c == capEmail || c == capBandwidth || c == capPDF || c == capMedia || c == capAwakeHours
}

// graceEnd is when grace started at first runs out (spec §6): 7 days for
// counts and sizes, the rest of the UTC day for email, the rest of the
// UTC month for bandwidth, PDFs, media minutes and awake hours.
func graceEnd(c capID, first time.Time) time.Time {
	u := first.UTC()
	switch c {
	case capEmail:
		return time.Date(u.Year(), u.Month(), u.Day()+1, 0, 0, 0, 0, time.UTC)
	case capBandwidth, capPDF, capMedia, capAwakeHours:
		return time.Date(u.Year(), u.Month()+1, 1, 0, 0, 0, 0, time.UTC)
	}
	return u.Add(7 * 24 * time.Hour)
}

func levelOf(c capID, used, limit int64) capLevel {
	if leftoverCap(c) {
		if used > 0 {
			return levelOver
		}
		return levelOK
	}
	switch {
	case hasCeiling(c) && used >= 2*limit:
		return levelCeiling
	case used > limit:
		return levelOver
	case used*5 >= limit*4:
		return levelWarn
	}
	return levelOK
}

// evaluateCap is the next row for cap c given a fresh measurement. A row
// from an earlier period is not carried; within one, the over clock runs
// from the first over and stops only when usage falls back under the
// limit. WarnedAt and RemindedAt are the grace pass's to set.
func evaluateCap(prev *capState, c capID, used, limit int64, now time.Time) capState {
	next := capState{Cap: c, Period: capPeriod(c, now), Used: used, Limit: limit, UpdatedAt: now}
	if prev != nil {
		next.AccountID = prev.AccountID
		if prev.Period == next.Period {
			next.FirstOver, next.GraceEnds, next.NoticeAt = prev.FirstOver, prev.GraceEnds, prev.NoticeAt
			next.WarnedAt, next.RemindedAt = prev.WarnedAt, prev.RemindedAt
		}
	}
	next.Level = levelOf(c, used, limit)
	if !next.Level.over() {
		next.FirstOver, next.GraceEnds, next.NoticeAt = time.Time{}, time.Time{}, time.Time{}
		return next
	}
	if next.FirstOver.IsZero() {
		next.FirstOver = now
		next.GraceEnds = graceEnd(c, now)
	}
	return next
}

// afterGraceDue is whether an after-grace stage may start (spec §6): over
// in the current period (a row from an ended day or month is never due,
// Astra plans-4a finding 4), grace run out, and an owner received notice
// at least 3 days before now.
func afterGraceDue(st capState, now time.Time) bool {
	return st.Period == capPeriod(st.Cap, now) && st.Level.over() && !st.GraceEnds.IsZero() && !now.Before(st.GraceEnds) &&
		!st.NoticeAt.IsZero() && !st.NoticeAt.After(now.Add(-72*time.Hour))
}
