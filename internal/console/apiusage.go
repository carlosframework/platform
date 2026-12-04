package console

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/usage"
)

// The usage read, `carlos usage` (instance usage design §8): one app's
// bytes and requests per instance for one whole UTC month at or after the
// attribution start (usagefrom.go), summed from the per-box, per-date
// objects under usage/instances/ in this console's own store. It wakes
// nothing and reads no record.

// The route's copy (docs/superpowers/notes/instance-usage-copy.md §F).
const (
	msgUsageMonthMalformed = "month: want YYYY-MM, such as 2027-01"                                                                                             // F1
	msgUsageNotActive      = "Usage by instance is not available on this console: its hostname history is not active, so bytes cannot be tied to one instance." // F4
	msgUsagePending        = "The console is still checking its hostname history. Try again in a minute."                                                       // F5
	msgUsageUnreadable     = "Could not read this app's usage. Try again in a minute."                                                                          // F6
	msgUsageOverCap        = "This app has more than 10,000 instances with traffic this month, so the results cannot fit in one answer. Ask for paging."        // F7
)

// msgUsageMonthFuture is F2.
func msgUsageMonthFuture(month string) string {
	return "month: " + month + " has not started yet"
}

// msgUsageBeforeFrom is F3, from the first day counting covers.
func msgUsageBeforeFrom(from time.Time) string {
	return "Counting by instance starts on " + from.Format("2 January 2006") + ". Ask for " + from.Format("2006-01") + " or later."
}

// usageInstanceCap is the most instances one answer lists (about 1.1 MB of
// JSON); past it the route refuses rather than pages.
const usageInstanceCap = 10000

// usageMemoTTL is how long an answer is reused for one account, app and
// month. Counts reach the objects within a five-minute flush anyway.
const usageMemoTTL = time.Minute

// usageRetryAfter is the Retry-After of every 503 the route gives.
const usageRetryAfter = "60"

// usageMonthLayout is the month parameter's one form.
const usageMonthLayout = "2006-01"

type usageResponse struct {
	App          string          `json:"app"`
	Month        string          `json:"month"`
	From         string          `json:"from"` // month start, RFC 3339
	To           string          `json:"to"`   // next month start
	Instances    []usageInstance `json:"instances"`
	Unattributed usageTotals     `json:"unattributed"`
	Total        usageTotals     `json:"total"`
	ReadAt       string          `json:"read_at"`
}

// usageInstance is one instance host's counts. The hop fields are the
// subset served through another box: inside the totals, never added.
type usageInstance struct {
	Host        string `json:"host"`
	BytesOut    int64  `json:"bytes_out"`
	Requests    int64  `json:"requests"`
	HopBytesOut int64  `json:"hop_bytes_out,omitempty"`
	HopRequests int64  `json:"hop_requests,omitempty"`
}

type usageTotals struct {
	BytesOut int64 `json:"bytes_out"`
	Requests int64 `json:"requests"`
}

// usageMemo holds the route's answers for usageMemoTTL, keyed by the
// gate's account sqid, the app and the month. Only answers are kept: a
// read fault never is. Expired entries are dropped on every put, so it
// holds at most a minute of distinct asks.
type usageMemo struct {
	mu sync.Mutex
	m  map[string]usageMemoEntry
}

// usageMemoEntry is one answer: a 200 with its body, or the over-cap 409.
type usageMemoEntry struct {
	at      time.Time
	status  int
	resp    usageResponse
	overCap bool
}

func (c *usageMemo) get(key string, now time.Time) (usageMemoEntry, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.m[key]
	if !ok || now.Sub(e.at) >= usageMemoTTL || now.Before(e.at) {
		return usageMemoEntry{}, false
	}
	return e, true
}

func (c *usageMemo) put(key string, e usageMemoEntry) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil {
		c.m = map[string]usageMemoEntry{}
	}
	for k, o := range c.m {
		if e.at.Sub(o.at) >= usageMemoTTL || e.at.Before(o.at) {
			delete(c.m, k)
		}
	}
	c.m[key] = e
}

// handleAPIUsage answers `carlos usage`. In order: the instance gate (a
// member, or a credential the door admits, bound to this app); the month;
// the hostname history and the attribution start (usageFromCheck), before
// any memo answer; a month before the start; the memo; the read.
func (s *Server) handleAPIUsage(w http.ResponseWriter, r *http.Request) {
	_, acct, app, ok := s.instanceGate(w, r)
	if !ok {
		return
	}
	now := s.usageClock().UTC()
	month := r.URL.Query().Get("month")
	if month == "" {
		month = now.Format(usageMonthLayout)
	}
	start, err := time.Parse(usageMonthLayout, month)
	if err != nil || start.Format(usageMonthLayout) != month {
		jsonError(w, http.StatusBadRequest, msgUsageMonthMalformed)
		return
	}
	if start.After(now) {
		jsonError(w, http.StatusBadRequest, msgUsageMonthFuture(month))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), instanceStoreTimeout)
	defer cancel()
	v, err := s.usageFromCheck(ctx, now)
	if err != nil {
		log.Printf("console: api usage %s/%s: the attribution start: %v", acct.Sqid, app, err)
		usageUnavailable(w, msgUsageUnreadable)
		return
	}
	if v.Status == http.StatusServiceUnavailable {
		usageUnavailable(w, v.Msg)
		return
	}
	if v.Status != 0 {
		jsonError(w, v.Status, v.Msg)
		return
	}
	from, err := time.Parse(time.DateOnly, v.From.From)
	if err != nil { // decodeUsageFrom and firstOfNextMonth make this impossible
		log.Printf("console: api usage %s/%s: the attribution start %q: %v", acct.Sqid, app, v.From.From, err)
		usageUnavailable(w, msgUsageUnreadable)
		return
	}
	if start.Before(from) {
		writeJSON(w, http.StatusConflict, map[string]string{"error": msgUsageBeforeFrom(from), "first_month": from.Format(usageMonthLayout)})
		return
	}

	key := acct.Sqid + "/" + app + "/" + month
	if e, ok := s.usageMemo.get(key, now); ok {
		writeUsageEntry(w, e)
		return
	}
	e := usageMemoEntry{at: now, status: http.StatusOK}
	err = s.jobs.Run(ctx, "InstanceUsageRead", func(ctx context.Context) error {
		sums, _, err := s.readInstanceUsage(ctx, acct.Sqid, app, usageDates(start, from, now), now)
		if err != nil {
			return err
		}
		e.resp, e.overCap, err = buildUsageResponse(app, month, start, sums, now)
		return err
	})
	if err != nil {
		log.Printf("console: api usage %s/%s %s: %v", acct.Sqid, app, month, err)
		usageUnavailable(w, msgUsageUnreadable)
		return
	}
	if e.overCap {
		e.status = http.StatusConflict
	}
	s.usageMemo.put(key, e)
	writeUsageEntry(w, e)
}

func writeUsageEntry(w http.ResponseWriter, e usageMemoEntry) {
	if e.overCap {
		jsonError(w, http.StatusConflict, msgUsageOverCap)
		return
	}
	writeJSON(w, e.status, e.resp)
}

// usageUnavailable is a 503 the caller may retry in a minute.
func usageUnavailable(w http.ResponseWriter, msg string) {
	w.Header().Set("Retry-After", usageRetryAfter)
	jsonError(w, http.StatusServiceUnavailable, msg)
}

// usageDates is every date of the month starting at start, from the later
// of start and from, to the earlier of the month's last day and today.
func usageDates(start, from, now time.Time) []string {
	first := start
	if from.After(first) {
		first = from
	}
	last := start.AddDate(0, 1, -1)
	if today := now.UTC().Truncate(24 * time.Hour); today.Before(last) {
		last = today
	}
	var out []string
	for d := first; !d.After(last); d = d.AddDate(0, 0, 1) {
		out = append(out, d.Format(time.DateOnly))
	}
	return out
}

// errUsageOverflow is a sum past int64: a read fault, never a figure.
var errUsageOverflow = errors.New("console: instance usage: a count is too large to sum")

// addCounted is a+b, or errUsageOverflow when it does not fit an int64.
func addCounted(a, b int64) (int64, error) {
	sum := a + b
	if (b > 0 && sum < a) || (b < 0 && sum > a) {
		return 0, errUsageOverflow
	}
	return sum, nil
}

// addInstanceCount adds every counter of b into a, checked.
func addInstanceCount(a *usage.InstanceCount, b usage.InstanceCount) error {
	var err error
	for _, f := range []struct {
		into *int64
		v    int64
	}{{&a.BytesOut, b.BytesOut}, {&a.Requests, b.Requests}, {&a.HopBytesOut, b.HopBytesOut}, {&a.HopRequests, b.HopRequests}} {
		if *f.into, err = addCounted(*f.into, f.v); err != nil {
			return err
		}
	}
	return nil
}

// buildUsageResponse is the answer from the summed counts: instances by
// host, "" as unattributed, total both together. overCap when more than
// usageInstanceCap instances had traffic; errUsageOverflow when the total
// does not fit an int64.
func buildUsageResponse(app, month string, start time.Time, sums map[string]usage.InstanceCount, now time.Time) (usageResponse, bool, error) {
	out := usageResponse{
		App: app, Month: month,
		From:      start.Format(time.RFC3339),
		To:        start.AddDate(0, 1, 0).Format(time.RFC3339),
		Instances: []usageInstance{},
		ReadAt:    now.UTC().Format(time.RFC3339),
	}
	for host, c := range sums {
		var err error
		if out.Total.BytesOut, err = addCounted(out.Total.BytesOut, c.BytesOut); err != nil {
			return usageResponse{}, false, err
		}
		if out.Total.Requests, err = addCounted(out.Total.Requests, c.Requests); err != nil {
			return usageResponse{}, false, err
		}
		if host == "" {
			out.Unattributed = usageTotals{BytesOut: c.BytesOut, Requests: c.Requests}
			continue
		}
		out.Instances = append(out.Instances, usageInstance{Host: host, BytesOut: c.BytesOut, Requests: c.Requests,
			HopBytesOut: c.HopBytesOut, HopRequests: c.HopRequests})
	}
	if len(out.Instances) > usageInstanceCap {
		return usageResponse{}, true, nil
	}
	sort.Slice(out.Instances, func(i, j int) bool { return out.Instances[i].Host < out.Instances[j].Host })
	return out, false, nil
}

// instanceUsageDryBody is the smallest valid day object for key: the dry
// pass of readInstanceUsage takes it as it takes a real one, so every key
// is named and fetched ahead.
func instanceUsageDryBody(key string) []byte {
	box, date, account, app, ok := usage.ParseInstanceDayKey(key)
	if !ok {
		return []byte("{}")
	}
	raw, _ := json.Marshal(usage.InstanceDay{V: 1, Box: box, Date: date, Account: account, App: app,
		Applied: map[string]string{}, Instances: map[string]usage.InstanceCount{}})
	return raw
}

// readInstanceUsage sums one app's counts per host over every box under
// usage/instances/ and every date given: one LIST, then one GET per box
// and date, read concurrently through the settled-day cache. A missing
// object is a box that served none of the app's traffic that day; any
// other failure (a read error, a body over the read cap, one that does
// not parse or does not match its key) is the whole read's error, never a
// smaller figure.
func (s *Server) readInstanceUsage(ctx context.Context, sqid, app string, dates []string, now time.Time) (map[string]usage.InstanceCount, prefetchStats, error) {
	type out struct {
		sums map[string]usage.InstanceCount
		err  error
	}
	o, stats := readConcurrentlyStatsFor(ctx, s.usageDayReader(now), nil, instanceUsageDryBody, usageDayLimit, func(rs release.Store) out {
		sums, err := sumInstanceUsage(ctx, rs, sqid, app, dates)
		return out{sums, err}
	})
	if o.err == nil {
		if err := ctx.Err(); err != nil {
			o.err = fmt.Errorf("console: instance usage: %w", err)
		}
	}
	return o.sums, stats, o.err
}

// sumInstanceUsage is readInstanceUsage's reader over rs. Which keys it
// reads follows from the listing alone.
func sumInstanceUsage(ctx context.Context, rs release.Store, sqid, app string, dates []string) (map[string]usage.InstanceCount, error) {
	dirs, err := rs.ListDirs(ctx, usage.InstancesPrefix)
	if err != nil {
		return nil, fmt.Errorf("console: instance usage: list %s: %w", usage.InstancesPrefix, err)
	}
	var boxes []string
	for _, d := range dirs {
		box := strings.TrimSuffix(strings.TrimPrefix(d, usage.InstancesPrefix), "/")
		if keySegment(box) && d == usage.InstancesPrefix+box+"/" {
			boxes = append(boxes, box)
		}
	}
	sort.Strings(boxes)
	sums := map[string]usage.InstanceCount{}
	for _, box := range boxes {
		for _, date := range dates {
			key, err := usage.InstanceDayKey(box, date, sqid, app)
			if err != nil {
				return nil, fmt.Errorf("console: instance usage: %s/%s/%s/%s: %w", box, date, sqid, app, err)
			}
			raw, _, err := rs.Get(ctx, key)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return nil, fmt.Errorf("console: instance usage: read %s: %w", key, err)
			}
			if int64(len(raw)) > usageDayReadCap {
				return nil, fmt.Errorf("console: instance usage: %s: %w", key, errUsageDayTooLarge)
			}
			day, err := usage.DecodeInstanceDay(key, raw)
			if err != nil {
				return nil, err
			}
			for host, c := range day.Instances {
				cur := sums[host]
				if err := addInstanceCount(&cur, c); err != nil {
					return nil, fmt.Errorf("%w: %q in %s", err, host, key)
				}
				sums[host] = cur
			}
		}
	}
	return sums, nil
}
