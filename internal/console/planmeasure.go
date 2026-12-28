package console

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/plans"
	"github.com/carlosframework/platform/internal/usage"
)

// capMeasure is one cap's usage against the account's effective limit.
type capMeasure struct {
	Used, Limit int64
	// Since, when set, is when what is measured began: a clock that started
	// before it was about something else.
	Since time.Time
}

// planStorageLookback is how many days back the storage cap looks for the
// daily sweep, the storeSize precedent (apistore.go).
const planStorageLookback = 3

// measureCaps measures every cap the account's limits offer (a limit above
// zero), from what the console already records (plans 4a, spec §6). A cap
// that cannot be read lands in the error map, not the result: the grace
// pass leaves its row alone rather than read a failure as zero.
func (s *Server) measureCaps(ctx context.Context, acct *Account, l *plans.Limits, now time.Time) (map[capID]capMeasure, map[capID]error) {
	got, errs := map[capID]capMeasure{}, map[capID]error{}
	put := func(c capID, used, limit int64, err error) {
		if err != nil {
			errs[c] = err
			return
		}
		got[c] = capMeasure{Used: used, Limit: limit}
	}
	if l.RunningThings > 0 {
		n, err := s.runningThings(ctx, acct)
		put(capRunningThings, int64(n), int64(l.RunningThings), err)
	}
	if l.AwakeHoursMonth > 0 || l.BandwidthBytesMonth > 0 {
		meters, err := s.monthMeters(ctx, acct, now)
		if l.AwakeHoursMonth > 0 {
			put(capAwakeHours, int64(math.Floor(meters[usage.MeterInstanceHours])), int64(l.AwakeHoursMonth), err)
		}
		if l.BandwidthBytesMonth > 0 {
			put(capBandwidth, int64(math.Floor(meters[usage.MeterEgressGB]*1e9)), l.BandwidthBytesMonth, err)
		}
	}
	if l.StorageBytes > 0 {
		if s.keptUnsettled() {
			errs[capStorage] = errKeptUnsettled
		} else {
			n, err := s.accountStoreBytes(ctx, acct, now)
			put(capStorage, n, l.StorageBytes, err)
		}
	}
	if l.EmailPerDay > 0 {
		n, err := s.store.AccountSends(ctx, acct.Sqid, usage.DayOf(now))
		put(capEmail, n, int64(l.EmailPerDay), err)
	}
	if l.PDFRendersMonth > 0 {
		n, err := s.store.AccountPDFRenders(ctx, acct.Sqid, pdfMonthStart(now))
		put(capPDF, n, int64(l.PDFRendersMonth), err)
	}
	if l.MediaMinutesMonth > 0 {
		// The door's figure (mediaFairUse): settled charges in the UTC
		// month each job ended, so a job that ends after midnight on the
		// last day counts in the month it ended.
		n, err := s.mediaJobs().ChargedMinutes(ctx, acct.Sqid, pdfMonthStart(now))
		put(capMedia, n, int64(l.MediaMinutesMonth), err)
	}
	if unpaid, since, err := s.unpaidBoxes(ctx, acct); err != nil {
		errs[capUnpaidBoxes] = err
	} else if len(unpaid) > 0 {
		got[capUnpaidBoxes] = capMeasure{Used: int64(len(unpaid)), Since: since}
	}
	return got, errs
}

// monthMeters is this UTC month's statement meters. No statement yet means
// nothing used yet: a true zero, not an unknown.
func (s *Server) monthMeters(ctx context.Context, acct *Account, now time.Time) (map[string]float64, error) {
	st, err := usage.GetStatement(ctx, s.cfg.Releases, acct.Sqid, capPeriod(capBandwidth, now))
	if errors.Is(err, os.ErrNotExist) {
		return map[string]float64{}, nil
	}
	if err != nil {
		return nil, err
	}
	return st.Meters, nil
}

// accountStoreBytes sums the account's object-store bytes from the newest
// daily storage sweep in the last planStorageLookback days. No sweep, or a
// store the sweep could not size, is unknown rather than a smaller total.
func (s *Server) accountStoreBytes(ctx context.Context, acct *Account, now time.Time) (int64, error) {
	prefix := acct.Sqid + "/"
	for i := 0; i < planStorageLookback; i++ {
		key := usage.StorageDayKey(usage.DayOf(now.AddDate(0, 0, -i)))
		raw, _, err := s.cfg.Releases.Get(ctx, key)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return 0, err
		}
		var day usage.StorageDay
		if err := json.Unmarshal(raw, &day); err != nil {
			return 0, fmt.Errorf("%s: %w", key, err)
		}
		var total int64
		for k, a := range day.Apps {
			if !strings.HasPrefix(k, prefix) {
				continue
			}
			if a.StoreUnswept {
				return 0, fmt.Errorf("%s: store %s was not sized", key, k)
			}
			total += a.StoreBytes
		}
		return total, nil
	}
	return 0, fmt.Errorf("no storage sweep in the last %d days", planStorageLookback)
}
