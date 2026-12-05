package console

// Fleet boxes' per-instance readings, for the operator's live-tenancy read
// (`carlos status --instances`, #1716).
//
// A fleet box publishes its metrics under fleets/<fleet>/metrics/boxes/,
// never the platform root's metrics/boxes/ (internal/host
// resolveStatusPrefix: the store door admits a fleet box's writes under its
// own fleet's prefix only). LoadMetrics reads the root alone, on purpose: its
// callers are the operator dashboard, the alert pass and every owner's app
// pages, and a customer's hardware belongs on none of them. So until #1716 a
// fleet's instances were missing from the one listing meant to answer "who
// is using what, right now", although every fleet box had been reporting
// them all along.
//
// This sweep reads those prefixes for that listing only. It is a separate
// read with its own cache rather than a wider LoadMetrics, so the dashboard,
// the alerts and the owner pages read exactly what they read before, and a
// console pays for fleet chunks only when an operator asks.
//
// TRUST: a fleet box is its owner's machine, and it writes what it likes
// under its own prefix, tags included. So the listing gives a fleet box's
// reading to an account only when that account owns the fleet
// (fleetStatusRow): a tag or hostname naming anyone else is shown as
// unattributed, and the box's own overhead is the fleet owner's, never the
// platform's.

import (
	"context"
	"errors"
	"log"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/usage"
)

// fleetBoxMetrics is one fleet box's swept view and the fleet it publishes
// under.
type fleetBoxMetrics struct {
	Fleet, Account string
	View           BoxMetricsView
}

// fleetMetricsCache holds the last fleet sweep for metricsCacheTTL. Its
// mutex IS held across the sweep: the one caller is an operator-only door,
// so a second operator asking at the same moment waits for the first
// sweep rather than starting another, and nothing a tenant loads ever
// waits here. The sweep is bounded by metricsSweepTimeout.
type fleetMetricsCache struct {
	mu     sync.Mutex
	at     time.Time
	key    string // the fleets the held sweep covered
	boxes  []fleetBoxMetrics
	unread []string
	// chunks is each fleet's own chunk cache, so a fleet box never shares
	// entries with a root box or another fleet's box of the same label.
	chunks map[string]*chunkCache
}

// fleetsKey names a fleet list: a fleet created, deleted or handed to
// another account since the held sweep makes the cache miss.
func fleetsKey(fleets []registry.Fleet) string {
	parts := make([]string, 0, len(fleets))
	for _, f := range fleets {
		parts = append(parts, f.Name+"="+f.Account)
	}
	sort.Strings(parts)
	return strings.Join(parts, ",")
}

// loadFleetMetrics is every listed fleet's boxes, swept for the last 48
// hours, in fleet then box order. unread names each fleet whose metrics
// could not be read; its boxes are left out whole rather than in part.
func (s *Server) loadFleetMetrics(ctx context.Context, fleets []registry.Fleet) (boxes []fleetBoxMetrics, unread []string) {
	if s.cfg.Releases == nil {
		return nil, nil
	}
	c := &s.fleetMetrics
	c.mu.Lock()
	defer c.mu.Unlock()
	key := fleetsKey(fleets)
	if !c.at.IsZero() && c.key == key && time.Since(c.at) < metricsCacheTTL {
		return c.boxes, c.unread
	}
	sweepCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), metricsSweepTimeout)
	defer cancel()

	if c.chunks == nil {
		c.chunks = map[string]*chunkCache{}
	}
	listed := map[string]bool{}
	sorted := append([]registry.Fleet(nil), fleets...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Name < sorted[j].Name })
	for _, f := range sorted {
		if !keySegment(f.Name) {
			// Not a name a prefix can be built from safely; the registry
			// should never hold one.
			unread = append(unread, f.Name)
			continue
		}
		listed[f.Name] = true
		chunks := c.chunks[f.Name]
		if chunks == nil {
			chunks = &chunkCache{}
			c.chunks[f.Name] = chunks
		}
		views, err := sweepFleet(sweepCtx, release.NewPrefixStore(s.cfg.Releases, "fleets/"+f.Name+"/"), chunks)
		if err != nil {
			log.Printf("console: fleet metrics %s: %v", f.Name, err)
			unread = append(unread, f.Name)
			continue
		}
		for _, v := range views {
			boxes = append(boxes, fleetBoxMetrics{Fleet: f.Name, Account: f.Account, View: v})
		}
	}
	for name := range c.chunks {
		if !listed[name] {
			delete(c.chunks, name)
		}
	}
	c.at, c.key, c.boxes, c.unread = time.Now(), key, boxes, unread
	return boxes, unread
}

// sweepFleet is sweepAll's box half over one fleet's prefix store: discovery,
// then every box's 48h sweep, metricsSweepBoxes at a time. Any box failing
// fails the fleet.
func sweepFleet(ctx context.Context, st release.Store, chunks *chunkCache) ([]BoxMetricsView, error) {
	names, etags, ok, err := discoverChunksIn(ctx, st)
	if err != nil {
		return nil, err
	}
	if ok {
		chunks.keepOnly(names)
	}
	views := make([]BoxMetricsView, len(names))
	errs := make([]error, len(names))
	var wg sync.WaitGroup
	sem := make(chan struct{}, metricsSweepBoxes)
	for i, box := range names {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			views[i], errs[i] = sweepBoxIn(ctx, st, chunks, box, etags)
		}()
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return nil, err
		}
	}
	return views, nil
}

// statusRequestRates fills each tenant row's RequestsPerHour (#1716): the
// requests its box's edge counted for its host since 00:00 UTC yesterday,
// over the hours since then, from the per-instance usage days
// (usage.InstanceDayKey), read under the row's fleet's prefix for a fleet
// box and at the root otherwise. Two GETs per box, account and app listed,
// readConcurrency at a time; a day that is missing or unreadable adds
// nothing, and a row whose days hold no count for its host gets no figure
// rather than a zero, since a box that writes no usage looks the same as an
// instance nobody asked for.
//
// Only rows already attributed are read for, so a fleet box's counts reach
// only its fleet owner's rows (fleetmetrics.go's TRUST), and each key names
// the row's own account and app.
func (s *Server) statusRequestRates(ctx context.Context, rows []apiStatusInstance, now time.Time) {
	if s.cfg.Releases == nil {
		return
	}
	type dayKey struct{ fleet, box, account, app string }
	need := map[dayKey]bool{}
	for _, r := range rows {
		if r.Platform || r.Unattributed || r.Account == "" || r.App == "" || r.Host == "" {
			continue
		}
		need[dayKey{r.Fleet, r.Box, r.Account, r.App}] = true
	}
	if len(need) == 0 {
		return
	}
	now = now.UTC()
	start := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, -1)
	hours := now.Sub(start).Hours()
	dates := []string{start.Format("2006-01-02"), now.Format("2006-01-02")}

	readCtx, cancel := context.WithTimeout(ctx, metricsSweepTimeout)
	defer cancel()
	var (
		mu     sync.Mutex
		counts = map[dayKey]map[string]int64{}
		wg     sync.WaitGroup
		sem    = make(chan struct{}, readConcurrency)
	)
	for k := range need {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			st := s.cfg.Releases
			if k.fleet != "" {
				st = release.NewPrefixStore(st, "fleets/"+k.fleet+"/")
			}
			got := map[string]int64{}
			for _, date := range dates {
				key, err := usage.InstanceDayKey(k.box, date, k.account, k.app)
				if err != nil {
					continue
				}
				raw, _, err := st.Get(readCtx, key)
				if errors.Is(err, os.ErrNotExist) {
					continue
				}
				if err != nil || int64(len(raw)) > usageDayReadCap {
					log.Printf("console: status request rates: fleet %q key %s: unreadable (%d bytes): %v", k.fleet, key, len(raw), err)
					continue
				}
				day, err := usage.DecodeInstanceDay(key, raw)
				if err != nil {
					log.Printf("console: status request rates: fleet %q: %v", k.fleet, err)
					continue
				}
				for host, c := range day.Instances {
					got[host] += c.Requests
				}
			}
			mu.Lock()
			counts[k] = got
			mu.Unlock()
		}()
	}
	wg.Wait()
	for i := range rows {
		r := &rows[i]
		n, ok := counts[dayKey{r.Fleet, r.Box, r.Account, r.App}][r.Host]
		if !ok || r.Platform || r.Unattributed {
			continue
		}
		rate := float64(n) / hours
		r.RequestsPerHour = &rate
	}
}
