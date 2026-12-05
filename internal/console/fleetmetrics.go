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
	"fmt"
	"io"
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

// fleetSweepTarget is one fleet to sweep: its owner and the labels of its
// ACTIVE boxes in the registry. Only those boxes are read: a fleet box can
// write under any label in its fleet's prefix, and a detached box's last
// readings are history (review round 1, P2-2).
type fleetSweepTarget struct {
	Name, Account string
	Labels        []string
}

// fleetChunkReadCap bounds one raw chunk read from a fleet's prefix. A box
// writes about 100 KB an hour; the store door accepts up to 32 MiB a PUT.
// A chunk past the cap is not read into memory and counts as an
// unparsable one: that box's hour is skipped. A variable only so a test
// can show it with a small chunk.
var fleetChunkReadCap int64 = 4 << 20

// fleetSweepFleets is how many fleets are swept at once, each with its own
// metricsSweepTimeout, so one slow or crowded fleet cannot use up the
// others' time.
const fleetSweepFleets = 4

// fleetMetricsCache holds the last fleet sweep: for metricsCacheTTL, or
// boxReportFailTTL when a fleet could not be read, so a failure is retried
// soon. Its mutex IS held across the sweep: the one caller is an
// operator-only door, so a second operator asking at the same moment waits
// for the first sweep rather than starting another, and nothing a tenant
// loads ever waits here.
type fleetMetricsCache struct {
	mu     sync.Mutex
	at     time.Time
	ttl    time.Duration
	key    string // the fleets and boxes the held sweep covered
	boxes  []fleetBoxMetrics
	unread []string
	// chunks is each fleet's own chunk cache, so a fleet box never shares
	// entries with a root box or another fleet's box of the same label.
	chunks map[string]*chunkCache
}

// fleetSweepTargets is each fleet with its owner and active boxes, from the
// registry. A fleet whose boxes cannot be listed, or whose name could not
// make a safe prefix, is unread.
func fleetSweepTargets(ctx context.Context, reg consoleRegistry, fleets []registry.Fleet) (targets []fleetSweepTarget, unread []string) {
	for _, f := range fleets {
		if !keySegment(f.Name) {
			unread = append(unread, f.Name)
			continue
		}
		boxes, err := reg.ListFleetBoxesContext(ctx, f.Name)
		if err != nil {
			log.Printf("console: fleet metrics %s: list boxes: %v", f.Name, err)
			unread = append(unread, f.Name)
			continue
		}
		t := fleetSweepTarget{Name: f.Name, Account: f.Account}
		for _, b := range boxes {
			if b.Status == "active" && keySegment(b.Label) {
				t.Labels = append(t.Labels, b.Label)
			}
		}
		sort.Strings(t.Labels)
		targets = append(targets, t)
	}
	sort.Slice(targets, func(i, j int) bool { return targets[i].Name < targets[j].Name })
	sort.Strings(unread)
	return targets, unread
}

// fleetsKey names a sweep's targets: a fleet created, deleted or handed to
// another account, or a box added or detached, since the held sweep makes
// the cache miss.
func fleetsKey(targets []fleetSweepTarget) string {
	parts := make([]string, 0, len(targets))
	for _, t := range targets {
		parts = append(parts, t.Name+"="+t.Account+":"+strings.Join(t.Labels, ","))
	}
	return strings.Join(parts, ";")
}

// loadFleetMetrics is every target's boxes, swept for the last 48 hours, in
// fleet then box order. unread names each fleet whose metrics could not be
// read; its boxes are left out whole rather than in part.
func (s *Server) loadFleetMetrics(ctx context.Context, targets []fleetSweepTarget) (boxes []fleetBoxMetrics, unread []string) {
	if s.cfg.Releases == nil {
		return nil, nil
	}
	c := &s.fleetMetrics
	c.mu.Lock()
	defer c.mu.Unlock()
	key := fleetsKey(targets)
	if !c.at.IsZero() && c.key == key && time.Since(c.at) < c.ttl {
		return c.boxes, c.unread
	}

	if c.chunks == nil {
		c.chunks = map[string]*chunkCache{}
	}
	listed := map[string]bool{}
	for _, t := range targets {
		listed[t.Name] = true
		if c.chunks[t.Name] == nil {
			c.chunks[t.Name] = &chunkCache{}
		}
	}
	for name := range c.chunks {
		if !listed[name] {
			delete(c.chunks, name)
		}
	}

	views := make([][]BoxMetricsView, len(targets))
	errs := make([]error, len(targets))
	var wg sync.WaitGroup
	sem := make(chan struct{}, fleetSweepFleets)
	for i, t := range targets {
		chunks := c.chunks[t.Name]
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			// Each fleet its own deadline, detached from the request.
			fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), metricsSweepTimeout)
			defer cancel()
			st := cappedChunkStore{release.NewPrefixStore(s.cfg.Releases, "fleets/"+t.Name+"/")}
			views[i], errs[i] = sweepFleet(fctx, st, chunks, t.Labels)
		}()
	}
	wg.Wait()
	for i, t := range targets {
		if errs[i] != nil {
			log.Printf("console: fleet metrics %s: %v", t.Name, errs[i])
			unread = append(unread, t.Name)
			continue
		}
		for _, v := range views[i] {
			boxes = append(boxes, fleetBoxMetrics{Fleet: t.Name, Account: t.Account, View: v})
		}
	}
	c.at, c.key, c.boxes, c.unread, c.ttl = time.Now(), key, boxes, unread, metricsCacheTTL
	if len(unread) > 0 {
		c.ttl = boxReportFailTTL
	}
	return boxes, unread
}

// sweepFleet is one fleet's registered boxes, each listed under its own
// raw/ prefix (never the whole fleet's) and swept for 48 hours,
// metricsSweepBoxes at a time. A box with nothing listed is left out. Any
// box failing fails the fleet.
func sweepFleet(ctx context.Context, st release.Store, chunks *chunkCache, labels []string) ([]BoxMetricsView, error) {
	var etags map[string]string
	names := labels
	if el, ok := st.(release.ETagLister); ok {
		etags = map[string]string{}
		names = nil
		for _, label := range labels {
			listed, err := el.ListETags(ctx, metricsBoxesPrefix+label+"/raw/")
			if errors.Is(err, errors.ErrUnsupported) {
				etags, names = nil, labels
				break
			}
			if err != nil {
				return nil, fmt.Errorf("list %s%s/raw/: %w", metricsBoxesPrefix, label, err)
			}
			for _, ke := range listed {
				etags[ke.Key] = ke.ETag
			}
			if len(listed) > 0 {
				names = append(names, label)
			}
		}
	}
	chunks.keepOnly(names)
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

// cappedChunkStore is a fleet's store for the sweep: Get streams the object
// and reads no more than fleetChunkReadCap and one byte. A chunk past the
// cap answers as the JSON null, which the sweep reads as a chunk with no
// samples, the way it skips any unparsable chunk; the ETag is kept, so the
// same object is not fetched again. Listings pass through.
type cappedChunkStore struct{ release.Store }

func (c cappedChunkStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	rc, etag, err := release.OpenObject(ctx, c.Store, key)
	if err != nil {
		return nil, "", err
	}
	defer rc.Close()
	b, err := io.ReadAll(io.LimitReader(rc, fleetChunkReadCap+1))
	if err != nil {
		return nil, "", err
	}
	if int64(len(b)) > fleetChunkReadCap {
		log.Printf("console: fleet metrics: %s is over %d bytes, skipped", key, fleetChunkReadCap)
		return []byte("null"), etag, nil
	}
	return b, etag, nil
}

func (c cappedChunkStore) ListETags(ctx context.Context, prefix string) ([]release.KeyETag, error) {
	if el, ok := c.Store.(release.ETagLister); ok {
		return el.ListETags(ctx, prefix)
	}
	return nil, errors.ErrUnsupported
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
		counts = map[dayKey]map[string]float64{}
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
			// Summed in float64: the counts come from the box (a fleet
			// box's from its owner's hardware), and an int64 sum could
			// wrap to a negative rate. A negative count is no count.
			got := map[string]float64{}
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
					if c.Requests >= 0 {
						got[host] += float64(c.Requests)
					}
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
		rate := n / hours
		r.RequestsPerHour = &rate
	}
}
