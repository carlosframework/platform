package console

import (
	"fmt"
	"time"

	"github.com/carlosframework/platform/internal/plans"
)

// The billing page's usage (2026-10-29): an owner deciding on packs or an
// upgrade sees what the account uses beside each limit. The figures are
// the plan-limits pass's (plangracepass.go): every hour it measures every
// cap the account's limits offer and stores one plan_cap_state row per
// cap, at every level. The page reads those rows from the console
// database and nothing else: a page view measures nothing and makes no
// bucket or provider request.
//
// A row counts only in its own period: an email row from an earlier UTC
// day, or a bandwidth row from an earlier UTC month, is not this period's
// use, so it shows as not known, never as its old figure or as zero.
// Disk is a per-app limit nothing measures centrally: its limit alone.

// usageCaps are the caps the page shows, in order.
var usageCaps = []capID{capRunningThings, capStorage, capEmail, capBandwidth, capPDF, capMedia}

// usageCapLabels is each of usageCaps' label key in billingCopy: the usage
// summary's rows and the billing overview's nearest limit.
var usageCapLabels = map[capID]string{capRunningThings: "usage.label.running", capStorage: "usage.label.storage",
	capEmail: "usage.label.email", capBandwidth: "usage.label.bandwidth", capPDF: "usage.label.pdf", capMedia: "usage.label.media"}

// billingUse is a use beside a limit as the page shows it. Level is ""
// below 80% of the limit, "warn" from 80% up to it, "over" past it.
type billingUse struct {
	Text, Level string
}

// billingUsageRow is one line of the summary's usage list.
type billingUsageRow struct {
	Label string
	Use   *billingUse
}

// billingUsageView is the account's usage on the page. AsOf is the "Usage
// as of" line, at the oldest measurement shown. Rows is the summary's
// list, for usage no pack row carries.
type billingUsageView struct {
	AsOf string
	Rows []billingUsageRow
}

// accountUsage is the account's use per cap, from rows measured in their
// cap's current period, and the oldest such measurement. Nothing current
// is (nil, zero).
func accountUsage(rows []capState, now time.Time) (map[capID]int64, time.Time) {
	var used map[capID]int64
	var oldest time.Time
	for _, st := range rows {
		shown := false
		for _, c := range usageCaps {
			shown = shown || st.Cap == c
		}
		if !shown || st.Period != capPeriod(st.Cap, now) || st.UpdatedAt.IsZero() {
			continue
		}
		if used == nil {
			used = map[capID]int64{}
		}
		used[st.Cap] = st.Used
		if oldest.IsZero() || st.UpdatedAt.Before(oldest) {
			oldest = st.UpdatedAt
		}
	}
	return used, oldest
}

// capLimit is l's limit for c, 0 for none.
func capLimit(l plans.Limits, c capID) int64 {
	switch c {
	case capRunningThings:
		return int64(l.RunningThings)
	case capStorage:
		return l.StorageBytes
	case capEmail:
		return int64(l.EmailPerDay)
	case capBandwidth:
		return l.BandwidthBytesMonth
	case capPDF:
		return int64(l.PDFRendersMonth)
	case capMedia:
		return int64(l.MediaMinutesMonth)
	}
	return 0
}

// capAmount is an amount of c as the page writes it: a count or a size.
func capAmount(c capID, n int64) string {
	if c == capStorage || c == capBandwidth {
		return billingBytes(n)
	}
	return billingCount(n)
}

// useLevel is the emphasis for used against limit: levelOf's, at the limit
// shown (which may be a pack or plan away from the one the pass measured
// against).
func useLevel(c capID, used, limit int64) string {
	switch l := levelOf(c, used, limit); {
	case l.over():
		return "over"
	case l == levelWarn:
		return "warn"
	}
	return ""
}

// useOfLimit is "12 of 35 used" for c against limit, "today" or "this
// month" for a cap counted per UTC day or month; not known when the pass
// has no current row; nil when there is no limit to show it beside.
func useOfLimit(used map[capID]int64, c capID, limit int64) *billingUse {
	if limit <= 0 {
		return nil
	}
	n, ok := used[c]
	if !ok {
		return &billingUse{Text: billingCopy["usage.unknown"]}
	}
	key := "usage.of"
	switch c {
	case capEmail:
		key = "usage.of_today"
	case capBandwidth:
		key = "usage.of_month"
	}
	if limit == sponsorMost {
		// No limit to be "of": the launch sponsorship's figure.
		return &billingUse{Text: fmt.Sprintf(billingCopy["usage.you_use"], capAmount(c, n))}
	}
	if c == capPDF {
		return &billingUse{Text: fmt.Sprintf(billingCopy["usage.pdf"], n, limit), Level: useLevel(c, n, limit)}
	}
	if c == capMedia {
		return &billingUse{Text: fmt.Sprintf(billingCopy["usage.media"], billingCount(n), billingCount(limit)), Level: useLevel(c, n, limit)}
	}
	return &billingUse{Text: fmt.Sprintf(billingCopy[key], capAmount(c, n), capAmount(c, limit)), Level: useLevel(c, n, limit)}
}

// packCap is the measured cap a pack raises, "" for none.
func packCap(adds plans.Limits) capID {
	for _, c := range usageCaps {
		if capLimit(adds, c) > 0 {
			return c
		}
	}
	return ""
}

// packUse is a pack row's use: of the limit the pack raises, at the
// account's limits today, or disk's limit alone; nil when the pack raises
// nothing the page measures.
func packUse(used map[capID]int64, adds, limits plans.Limits) *billingUse {
	if c := packCap(adds); c != "" {
		return useOfLimit(used, c, capLimit(limits, c))
	}
	if adds.DiskBytes > 0 && limits.DiskBytes > 0 {
		return &billingUse{Text: fmt.Sprintf(billingCopy["usage.disk"], billingBytes(limits.DiskBytes))}
	}
	return nil
}

// addUsage puts the account's usage on v: each pack row's, beside each
// plan card's apps and instances, and the as-of line; in the summary when
// no pack row carries it. Nothing measured this period leaves v as it was.
func addUsage(v *billingView, cat *plans.Catalog, rows []capState, now time.Time) {
	used, oldest := accountUsage(rows, now)
	if used == nil || v.limits == nil {
		return
	}
	u := &billingUsageView{AsOf: fmt.Sprintf(billingCopy["usage.as_of"], oldest.UTC().Format("2006-01-02 15:04 UTC"))}
	inPacks := false
	carried := map[capID]bool{}
	packs := func(ps []billingPackInput) {
		for i := range ps {
			adds := cat.Packs[ps[i].Name].Adds
			if ps[i].Use = packUse(used, adds, *v.limits); ps[i].Use != nil {
				inPacks = true
				carried[packCap(adds)] = true
			}
		}
	}
	if v.Buy != nil {
		packs(v.Buy.Packs)
		if n, ok := used[capRunningThings]; ok {
			for i := range v.Buy.Plans {
				opt := &v.Buy.Plans[i]
				l, err := cat.Effective(opt.Name, nil, nil)
				if err != nil || l.RunningThings <= 0 {
					continue
				}
				for j := range opt.Includes {
					if opt.Includes[j].running {
						opt.Includes[j].Use = &billingUse{Text: fmt.Sprintf(billingCopy["usage.you_use"], billingCount(n)),
							Level: useLevel(capRunningThings, n, int64(l.RunningThings))}
					}
				}
			}
		}
	}
	if v.Change != nil {
		packs(v.Change.Packs)
	}
	// No pack row carries it (a member, or no packs to change): the
	// summary lists it instead. PDFs have no pack row, so their usage
	// always belongs in the summary, and media minutes do whenever no
	// media pack row shows them (a plan that offers no media pack).
	for _, c := range usageCaps {
		if inPacks && c != capPDF && (c != capMedia || carried[capMedia]) {
			continue
		}
		if use := useOfLimit(used, c, capLimit(*v.limits, c)); use != nil {
			u.Rows = append(u.Rows, billingUsageRow{Label: billingCopy[usageCapLabels[c]], Use: use})
		}
	}
	if !inPacks && len(u.Rows) == 0 {
		return
	}
	v.Usage = u
}
