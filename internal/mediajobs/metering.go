package mediajobs

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/media"
)

// unitsPerMinute is one allowance minute in units: a video minute,
// 60,000 ms at weight 10 tenths.
const unitsPerMinute = 600000

// chargeWeightSQL is a settled row's weight in tenths: the weight_tenths
// its settlement wrote (media.ChargeWeightTenths), or, on a row settled
// before that column existed (0), its preset's weight then, at or below
// 1080p.
var chargeWeightSQL = fmt.Sprintf(`(CASE WHEN weight_tenths > 0 THEN weight_tenths
	ELSE (CASE preset WHEN '%s' THEN %d WHEN '%s' THEN %d ELSE 0 END) END)`,
	media.PresetVideo720p, media.WeightTenths(media.PresetVideo720p, false),
	media.PresetAudioAAC, media.WeightTenths(media.PresetAudioAAC, false))

// reserveWeightSQL is a dispatched, unsettled row's weight in tenths, by its class
// (media.ReserveWeightTenths): the long video class at the weight above
// 1080p, since nothing is known of the picture before the probe.
var reserveWeightSQL = func() string {
	b := strings.Builder{}
	b.WriteString(`(CASE`)
	for _, p := range []string{media.PresetVideo720p, media.PresetAudioAAC} {
		for _, c := range []string{media.ClassShort, media.ClassLong} {
			fmt.Fprintf(&b, ` WHEN preset = '%s' AND class = '%s' THEN %d`, p, c, media.ReserveWeightTenths(media.ClassKey{Preset: p, Class: c}))
		}
	}
	b.WriteString(` ELSE 0 END)`)
	return b.String()
}()

// stopGraceS is the stop grace in whole seconds.
const stopGraceS = int64(media.StopGrace / time.Second)

// usageSQL is an account's units in the month [?, ?): charged is every
// settled row that ended in it, a done row by w × source_ms and any other
// by w × charged_ms, w its charge weight; reserved is every dispatched
// unsettled row's w × max(granted_s, deadline_s + stop grace) in
// milliseconds, a done row whose task has yet to stop included, w its class's reservation weight, whatever month it was
// dispatched in. A charge weight is never above its class's reservation
// weight (media.ChargeWeightTenths), so settling never adds to what a
// running row held.
var usageSQL = fmt.Sprintf(`SELECT
	COALESCE(SUM(CASE WHEN settled = 1 AND ended_at >= ? AND ended_at < ?
		THEN %[1]s * (CASE WHEN state = 'done' THEN source_ms ELSE charged_ms END) ELSE 0 END), 0),
	COALESCE(SUM(CASE WHEN settled = 0 AND state IN ('running', 'done') AND execution_id != ''
		THEN %[2]s * MAX(granted_s, deadline_s + %[3]d) * 1000 ELSE 0 END), 0)
	FROM media_jobs WHERE account = ?`, chargeWeightSQL, reserveWeightSQL, stopGraceS)

// monthOf is the UTC month that holds t, as its first instant.
func monthOf(t time.Time) time.Time {
	t = t.UTC()
	return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC)
}

// usage reads an account's usage through q: the DB, or the dispatch
// transaction so the reservation it writes is measured in the same
// transaction.
func usage(ctx context.Context, q queryer, account string, monthStart time.Time) (Usage, error) {
	start := monthOf(monthStart)
	var u Usage
	err := q.QueryRowContext(ctx, usageSQL, start.UnixMilli(), start.AddDate(0, 1, 0).UnixMilli(), account).Scan(&u.Charged, &u.Reserved)
	return u, err
}

// Usage is the account's charged and reserved units this month.
func (j *Jobs) Usage(ctx context.Context, account string, monthStart time.Time) (Usage, error) {
	return usage(ctx, j.db, account, monthStart)
}

// ChargedMinutes is the account's settled charge this month, in allowance
// minutes rounded up.
func (j *Jobs) ChargedMinutes(ctx context.Context, account string, monthStart time.Time) (int64, error) {
	u, err := j.Usage(ctx, account, monthStart)
	if err != nil {
		return 0, err
	}
	if u.Charged <= 0 {
		return 0, nil
	}
	return (u.Charged + unitsPerMinute - 1) / unitsPerMinute, nil
}
