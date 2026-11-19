package mediajobs

import (
	"context"
	"fmt"
	"time"

	"github.com/carlosframework/platform/internal/media"
)

// unitsPerMinute is one allowance minute in units: a video minute,
// 60,000 ms at weight 10 tenths.
const unitsPerMinute = 600000

// weightSQL is the preset's weight in tenths (media.WeightTenths) as an
// SQL expression over the row.
var weightSQL = fmt.Sprintf(`(CASE preset WHEN '%s' THEN %d WHEN '%s' THEN %d ELSE 0 END)`,
	media.PresetVideo720p, media.WeightTenths(media.PresetVideo720p),
	media.PresetAudioAAC, media.WeightTenths(media.PresetAudioAAC))

// stopGraceS is the stop grace in whole seconds.
const stopGraceS = int64(media.StopGrace / time.Second)

// usageSQL is an account's units in the month [?, ?): charged is every
// settled row that ended in it, a done row by w × source_ms and any other
// by w × charged_ms; reserved is every running unsettled row's
// w × max(granted_s, deadline_s + stop grace) in milliseconds, whatever
// month it was dispatched in.
var usageSQL = fmt.Sprintf(`SELECT
	COALESCE(SUM(CASE WHEN settled = 1 AND ended_at >= ? AND ended_at < ?
		THEN %[1]s * (CASE WHEN state = 'done' THEN source_ms ELSE charged_ms END) ELSE 0 END), 0),
	COALESCE(SUM(CASE WHEN settled = 0 AND state = 'running' AND execution_id != ''
		THEN %[1]s * MAX(granted_s, deadline_s + %[2]d) * 1000 ELSE 0 END), 0)
	FROM media_jobs WHERE account = ?`, weightSQL, stopGraceS)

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
