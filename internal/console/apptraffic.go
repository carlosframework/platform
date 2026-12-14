package console

import (
	"context"
	"fmt"
	"log"
	"sort"
	"strings"
	"sync"
	"time"
)

// App traffic on the Apps list: each app's page views on seven full UTC
// days, held in memory and filled by one background worker. The page only
// looks the counts up and, when an app has none for the current window,
// queues its account; it never reads the bucket. A console restart empties
// the cache, and the next visit refills it.

// appTraffic is one app's page views on seven consecutive UTC days ending Last.
type appTraffic struct {
	Last  string   // "2006-01-02"
	Views [7]int64 // oldest first
}

const (
	appTrafficDay      = "2006-01-02"
	appTrafficRetry    = 10 * time.Minute // between tries of one app
	appTrafficTimeout  = 20 * time.Second // for one app's read
	appTrafficQueueLen = 64               // accounts waiting for the worker
	appTrafficJobMax   = 200              // apps one queued account holds
	appTrafficMax      = 5000             // entries held
	// appTrafficSettle is how long after midnight UTC the window waits
	// before it takes the day that just ended: boxes write a day's last
	// counts a few minutes late.
	appTrafficSettle = 15 * time.Minute
)

// appTrafficWindow is the seven full days to show at now, both ends
// inclusive. Today is never in it.
func appTrafficWindow(now time.Time) (from, to time.Time) {
	day := now.UTC().Add(-appTrafficSettle).Truncate(24 * time.Hour)
	to = day.AddDate(0, 0, -1)
	return to.AddDate(0, 0, -6), to
}

// appTrafficKey is an account and an app's lifetime: a rename keeps the
// counts, a deleted and recreated app has none.
type appTrafficKey struct {
	acct     int64
	lifetime string
}

type appTrafficEntry struct {
	traffic appTraffic
	have    bool
	window  string    // last day of the window the counts were read for
	tried   time.Time // the last try, successful or not
}

// appTrafficJob is what the page asked the worker to read for an account.
type appTrafficJob struct {
	sqid      string
	lifetimes map[string]bool
}

// appTrafficCache holds counts by account ID and app lifetime. The zero
// value is ready.
type appTrafficCache struct {
	mu      sync.Mutex
	entries map[appTrafficKey]*appTrafficEntry
	queued  map[int64]*appTrafficJob
	ch      chan int64
	max     int // 0: appTrafficMax
	// lives is the account's app rows, s.store.AppLivesIn when nil; a test
	// counts the calls through it.
	lives func(ctx context.Context, acct int64) ([]AppLife, error)
}

func (c *appTrafficCache) channel() chan int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ch == nil {
		c.ch = make(chan int64, appTrafficQueueLen)
	}
	return c.ch
}

// lookup is what the page draws and whether the app is due a read: no
// counts for the window ending to, and no try in the last ten minutes. The
// counts returned are a copy, nil when there is nothing to draw.
func (c *appTrafficCache) lookup(k appTrafficKey, to string, now time.Time) (*appTraffic, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e := c.entries[k]
	if e == nil {
		return nil, true
	}
	due := e.window != to && now.Sub(e.tried) >= appTrafficRetry
	if !e.have || !e.traffic.drawable(to) {
		return nil, due
	}
	t := e.traffic
	return &t, due
}

// Spark is the polyline's points on a 60 by 20 box: x from 2 to 58, y from 18
// (no views) up to 2 (the app's own busiest day).
func (t appTraffic) Spark() string {
	var most int64
	for _, v := range t.Views {
		most = max(most, v)
	}
	pts := make([]string, len(t.Views))
	for i, v := range t.Views {
		y := 18.0
		if most > 0 {
			y -= 16 * float64(v) / float64(most)
		}
		pts[i] = fmt.Sprintf("%.1f,%.1f", 2+56*float64(i)/float64(len(t.Views)-1), y)
	}
	return strings.Join(pts, " ")
}

// drawable: counts the cache holds, not older than a week before the
// window's end. Seven zeros are counts: a flat line, not a missing one.
func (t appTraffic) drawable(to string) bool {
	last, err1 := time.Parse(appTrafficDay, t.Last)
	end, err2 := time.Parse(appTrafficDay, to)
	return err1 == nil && err2 == nil && end.Sub(last) <= 7*24*time.Hour
}

// queue asks the worker to read lifetimes of one account. An account
// already queued, or a full queue, is a no-op.
func (c *appTrafficCache) queue(acct int64, sqid string, lifetimes []string) {
	job := &appTrafficJob{sqid: sqid, lifetimes: make(map[string]bool, len(lifetimes))}
	for _, l := range lifetimes {
		job.lifetimes[l] = true
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ch == nil {
		c.ch = make(chan int64, appTrafficQueueLen)
	}
	if c.queued[acct] != nil {
		return
	}
	select {
	case c.ch <- acct:
	default:
		return
	}
	if c.queued == nil {
		c.queued = map[int64]*appTrafficJob{}
	}
	c.queued[acct] = job
}

func (c *appTrafficCache) job(acct int64) *appTrafficJob {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.queued[acct]
}

func (c *appTrafficCache) done(acct int64) {
	c.mu.Lock()
	delete(c.queued, acct)
	c.mu.Unlock()
}

// admit is the app's entry, made if need be. The caller holds c.mu. Past
// the cap, the entry tried longest ago goes, but never one that holds the
// window's counts or was tried in the last ten minutes: those keep the read
// budget and the failure wait. With every entry protected it returns nil.
func (c *appTrafficCache) admit(k appTrafficKey, to string, now time.Time) *appTrafficEntry {
	if e := c.entries[k]; e != nil {
		return e
	}
	if c.entries == nil {
		c.entries = map[appTrafficKey]*appTrafficEntry{}
	}
	limit := c.max
	if limit == 0 {
		limit = appTrafficMax
	}
	for len(c.entries) >= limit {
		var oldest appTrafficKey
		var at time.Time
		found := false
		for k, e := range c.entries {
			if e.window == to || now.Sub(e.tried) < appTrafficRetry {
				continue
			}
			if !found || e.tried.Before(at) {
				oldest, at, found = k, e.tried, true
			}
		}
		if !found {
			return nil
		}
		delete(c.entries, oldest)
	}
	e := &appTrafficEntry{}
	c.entries[k] = e
	return e
}

// begin checks the window and the ten minutes again and, if the app is
// still due, records the try. Every try is recorded, so a failure or a
// page that arrives while the read runs does not start another. When the
// cache is full of protected entries the app is not read.
func (c *appTrafficCache) begin(k appTrafficKey, to string, now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e := c.entries[k]; e != nil && (e.window == to || now.Sub(e.tried) < appTrafficRetry) {
		return false
	}
	e := c.admit(k, to, now)
	if e == nil {
		return false
	}
	e.tried = now
	return true
}

// finish keeps a successful read for the window ending to. It never makes
// room: if the app's entry is gone, the result is dropped.
func (c *appTrafficCache) finish(k appTrafficKey, to string, t appTraffic) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e := c.entries[k]; e != nil {
		e.traffic, e.have, e.window = t, true, to
	}
}

// setTraffic gives the row its counts, and says whether the app is due a
// read. It is a lookup under a short lock, nothing more.
func (s *Server) setTraffic(acct *Account, row *appRow, l AppLife, to string, now time.Time, due map[string]bool) {
	if l.Lifetime == "" || l.Trashed() || row.URL == "" || (row.Verdict == "notdeployed" && !l.Temporary()) {
		return
	}
	t, want := s.appTraffic.lookup(appTrafficKey{acct.ID, l.Lifetime}, to, now)
	row.Traffic = t
	if want && len(due) < appTrafficJobMax {
		due[l.Lifetime] = true
	}
}

// queueTraffic hands the apps found due to the worker. A console with no
// deployment bucket has nothing to read.
func (s *Server) queueTraffic(acct *Account, due map[string]bool) {
	if len(due) == 0 || s.cfg.Releases == nil {
		return
	}
	ls := make([]string, 0, len(due))
	for l := range due {
		ls = append(ls, l)
	}
	s.appTraffic.queue(acct.ID, acct.Sqid, ls)
}

// RunAppTraffic fills the cache for queued accounts until ctx ends, one
// app at a time.
func (s *Server) RunAppTraffic(ctx context.Context) {
	ch := s.appTraffic.channel()
	for {
		select {
		case <-ctx.Done():
			return
		case id := <-ch:
			s.fillAppTraffic(ctx, id)
			s.appTraffic.done(id)
		}
	}
}

func (s *Server) fillAppTraffic(ctx context.Context, acct int64) {
	job := s.appTraffic.job(acct)
	if job == nil || s.cfg.Releases == nil {
		return
	}
	lifetimes := make([]string, 0, len(job.lifetimes))
	for l := range job.lifetimes {
		lifetimes = append(lifetimes, l)
	}
	sort.Strings(lifetimes)
	// One query for the account, none per app. Counts are keyed by
	// lifetime, so counts read for an app deleted or recreated during the
	// pass can never be shown for another.
	livesIn := s.appTraffic.lives
	if livesIn == nil {
		livesIn = s.store.AppLivesIn
	}
	lives, err := livesIn(ctx, acct)
	if err != nil {
		if ctx.Err() == nil {
			log.Printf("console: app traffic: account %d: %v", acct, err)
		}
		return
	}
	names := map[string]string{}
	for _, l := range lives {
		if !l.Trashed() {
			names[l.Lifetime] = l.App
		}
	}
	for _, lifetime := range lifetimes {
		if ctx.Err() != nil {
			return
		}
		app := names[lifetime]
		if app == "" {
			continue
		}
		now := s.now()
		from, to := appTrafficWindow(now)
		toDay := to.Format(appTrafficDay)
		k := appTrafficKey{acct, lifetime}
		if !s.appTraffic.begin(k, toDay, now) {
			continue
		}
		rctx, cancel := context.WithTimeout(ctx, appTrafficTimeout)
		sum, err := s.readAnalyticsRange(rctx, job.sqid, app, from, to, now)
		cancel()
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			log.Printf("console: app traffic %s/%s: %v", job.sqid, app, err)
			continue
		}
		t := appTraffic{Last: toDay}
		pv := map[string]int64{}
		for _, d := range sum.Days {
			pv[d.Date] = d.PV
		}
		for i := range t.Views {
			t.Views[i] = pv[from.AddDate(0, 0, i).Format(appTrafficDay)]
		}
		s.appTraffic.finish(k, toDay, t)
	}
}
