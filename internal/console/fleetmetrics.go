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
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/metrics"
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
// A chunk past the cap is not read into memory; it is refused like one
// past the strict limits (fleetChunkStore). A variable only so a test can
// show it with a small chunk.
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
	// refused is "<fleet>/<box>" for each box with a chunk past the
	// strict limits in the held sweep.
	refused []string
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
// read; its boxes are left out whole rather than in part. refused names
// each box ("<fleet>/<box>") with a chunk past the strict limits, whose
// hours are left out.
func (s *Server) loadFleetMetrics(ctx context.Context, targets []fleetSweepTarget) (boxes []fleetBoxMetrics, unread, refused []string) {
	if s.cfg.Releases == nil {
		return nil, nil, nil
	}
	c := &s.fleetMetrics
	c.mu.Lock()
	defer c.mu.Unlock()
	key := fleetsKey(targets)
	if !c.at.IsZero() && c.key == key && time.Since(c.at) < c.ttl {
		return c.boxes, c.unread, c.refused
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
	stores := make([]*fleetChunkStore, len(targets))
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
			st := &fleetChunkStore{Store: release.NewPrefixStore(s.cfg.Releases, "fleets/"+t.Name+"/")}
			stores[i] = st
			views[i], errs[i] = sweepFleet(fctx, st, chunks, t.Labels)
		}()
	}
	wg.Wait()
	for i, t := range targets {
		for _, b := range stores[i].refusedBoxes() {
			refused = append(refused, t.Name+"/"+b)
		}
		if errs[i] != nil {
			log.Printf("console: fleet metrics %s: %v", t.Name, errs[i])
			unread = append(unread, t.Name)
			continue
		}
		for _, v := range views[i] {
			boxes = append(boxes, fleetBoxMetrics{Fleet: t.Name, Account: t.Account, View: v})
		}
	}
	c.at, c.key, c.boxes, c.unread, c.refused, c.ttl = time.Now(), key, boxes, unread, refused, metricsCacheTTL
	if len(unread) > 0 {
		c.ttl = boxReportFailTTL
	}
	return boxes, unread, refused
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

// The strict fleet-chunk limits (Paul, 2026-12-05, #1716 stopping rule 2,
// option 1). A box samples once a minute, so an hour's chunk holds about 60
// samples; a box runs far fewer than 512 units. Bytes alone do not bound
// the work: the sweep builds a series per unit as long as all the box's
// samples together, so a chunk of empty samples or one very wide sample,
// well under fleetChunkReadCap, could cost the console gigabytes. With
// these limits a box is at most 48 x 120 samples x 512 units.
const (
	fleetChunkMaxSamples = 120
	fleetSampleMaxUnits  = 512
)

// errFleetChunkRefused is a fleet chunk past the limits.
var errFleetChunkRefused = errors.New("fleet chunk past the limits")

// fleetChunkAdmissible reports whether a fleet's raw chunk for the hour
// starting at hour is within the limits: at most fleetChunkMaxSamples
// samples, each with its time inside the hour and at most
// fleetSampleMaxUnits units. It checks twice. First it walks the JSON
// tokens without building the samples, so a chunk past the limits costs
// no more than its bytes; field names are matched the way encoding/json
// matches them, regardless of case, or "SAMPLES" would slip past. Then it
// decodes the chunk as the sweep will and checks the result, so no
// difference between the two readers can let a chunk through.
func fleetChunkAdmissible(body []byte, hour time.Time) error {
	if err := fleetChunkTokens(body, hour); err != nil {
		return err
	}
	var chunk metrics.RawChunk
	if err := json.Unmarshal(body, &chunk); err != nil {
		return nil // unparsable: the sweep skips it anyway
	}
	if len(chunk.Samples) > fleetChunkMaxSamples {
		return errFleetChunkRefused
	}
	for _, sm := range chunk.Samples {
		if len(sm.Units) > fleetSampleMaxUnits || !inHour(sm.At, hour) {
			return errFleetChunkRefused
		}
	}
	return nil
}

func inHour(at, hour time.Time) bool {
	return !at.Before(hour) && at.Before(hour.Add(time.Hour))
}

// fleetChunkTokens is fleetChunkAdmissible's token walk. JSON that will
// not tokenise is left to the decoder, which skips it as unparsable.
func fleetChunkTokens(body []byte, hour time.Time) error {
	dec := json.NewDecoder(bytes.NewReader(body))
	if !openDelim(dec, '{') {
		return nil
	}
	for dec.More() {
		key, ok := keyToken(dec)
		if !ok {
			return nil
		}
		if !strings.EqualFold(key, "samples") {
			if skipValue(dec) != nil {
				return nil
			}
			continue
		}
		if !openDelim(dec, '[') {
			continue // null or not an array: nothing to count
		}
		n := 0
		for dec.More() {
			n++
			if n > fleetChunkMaxSamples {
				return errFleetChunkRefused
			}
			if err := sampleTokens(dec, hour); err != nil {
				return err
			}
		}
		if _, err := dec.Token(); err != nil { // ']'
			return nil
		}
	}
	return nil
}

// sampleTokens walks one sample: its time must be inside the hour and its
// units no more than the limit. A sample with no time is outside it.
func sampleTokens(dec *json.Decoder, hour time.Time) error {
	if !openDelim(dec, '{') {
		return errFleetChunkRefused
	}
	sawAt := false
	for dec.More() {
		key, ok := keyToken(dec)
		if !ok {
			return errFleetChunkRefused
		}
		switch {
		case strings.EqualFold(key, "at"):
			tok, err := dec.Token()
			str, isStr := tok.(string)
			if err != nil || !isStr {
				return errFleetChunkRefused
			}
			at, err := time.Parse(time.RFC3339Nano, str)
			if err != nil || !inHour(at, hour) {
				return errFleetChunkRefused
			}
			sawAt = true
		case strings.EqualFold(key, "units"):
			if !openDelim(dec, '{') {
				continue // null: no units
			}
			n := 0
			for dec.More() {
				if _, ok := keyToken(dec); !ok {
					return errFleetChunkRefused
				}
				n++
				if n > fleetSampleMaxUnits {
					return errFleetChunkRefused
				}
				if skipValue(dec) != nil {
					return errFleetChunkRefused
				}
			}
			if _, err := dec.Token(); err != nil { // '}'
				return errFleetChunkRefused
			}
		default:
			if skipValue(dec) != nil {
				return errFleetChunkRefused
			}
		}
	}
	if _, err := dec.Token(); err != nil { // '}'
		return errFleetChunkRefused
	}
	if !sawAt {
		return errFleetChunkRefused
	}
	return nil
}

// openDelim reads the next token and reports whether it is the delimiter d.
func openDelim(dec *json.Decoder, d json.Delim) bool {
	tok, err := dec.Token()
	got, ok := tok.(json.Delim)
	return err == nil && ok && got == d
}

// keyToken reads an object key.
func keyToken(dec *json.Decoder) (string, bool) {
	tok, err := dec.Token()
	key, ok := tok.(string)
	return key, err == nil && ok
}

// skipValue reads past one value, however deeply nested, building nothing.
func skipValue(dec *json.Decoder) error {
	depth := 0
	for {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		if d, ok := tok.(json.Delim); ok {
			switch d {
			case '{', '[':
				depth++
			case '}', ']':
				depth--
			}
		}
		if depth == 0 {
			return nil
		}
	}
}

// fleetChunkStore is one fleet's store for one sweep. Get streams the
// object and reads no more than fleetChunkReadCap and one byte, then holds
// it to the strict limits (fleetChunkAdmissible). A chunk past either
// answers as the JSON null, which the sweep reads as a chunk with no
// samples, the way it skips any unparsable chunk, and its box is noted in
// refused. It answers with no ETag, so the chunk cache never reuses the
// refusal and the next sweep reads, refuses and reports it again.
// Listings pass through.
type fleetChunkStore struct {
	release.Store
	mu      sync.Mutex
	refused map[string]bool // box labels
}

func (c *fleetChunkStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	rc, etag, err := release.OpenObject(ctx, c.Store, key)
	if err != nil {
		return nil, "", err
	}
	defer rc.Close()
	b, err := io.ReadAll(io.LimitReader(rc, fleetChunkReadCap+1))
	if err != nil {
		return nil, "", err
	}
	box, hour, ok := rawChunkKey(key)
	switch {
	case !ok:
		// Not a raw chunk key: the sweep reads only those.
		return b, etag, nil
	case int64(len(b)) > fleetChunkReadCap:
		log.Printf("console: fleet metrics: %s is over %d bytes, refused", key, fleetChunkReadCap)
	case fleetChunkAdmissible(b, hour) != nil:
		log.Printf("console: fleet metrics: %s is past the limits (%d samples, %d units a sample, each inside its hour), refused",
			key, fleetChunkMaxSamples, fleetSampleMaxUnits)
	default:
		return b, etag, nil
	}
	c.mu.Lock()
	if c.refused == nil {
		c.refused = map[string]bool{}
	}
	c.refused[box] = true
	c.mu.Unlock()
	return []byte("null"), "", nil
}

func (c *fleetChunkStore) ListETags(ctx context.Context, prefix string) ([]release.KeyETag, error) {
	if el, ok := c.Store.(release.ETagLister); ok {
		return el.ListETags(ctx, prefix)
	}
	return nil, errors.ErrUnsupported
}

// refusedBoxes is the sorted labels of the boxes a refusal was noted for.
func (c *fleetChunkStore) refusedBoxes() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]string, 0, len(c.refused))
	for b := range c.refused {
		out = append(out, b)
	}
	sort.Strings(out)
	return out
}

// rawChunkKey is the box and hour of metrics/boxes/<box>/raw/<hour>.json.
func rawChunkKey(key string) (box string, hour time.Time, ok bool) {
	rest, found := strings.CutPrefix(key, metricsBoxesPrefix)
	if !found {
		return "", time.Time{}, false
	}
	box, rest, found = strings.Cut(rest, "/raw/")
	if !found || !keySegment(box) {
		return "", time.Time{}, false
	}
	h, found := strings.CutSuffix(rest, ".json")
	if !found {
		return "", time.Time{}, false
	}
	t, err := time.Parse("2006-01-02-15", h)
	if err != nil || metrics.RawKey(box, h) != key {
		return "", time.Time{}, false
	}
	return box, t.UTC(), true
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
// the row's own account and app. A fleet row is read for only when its
// account has an instance record for its app (recorded), so the reads are
// bounded by real apps, not by the names a box chooses.
func (s *Server) statusRequestRates(ctx context.Context, rows []apiStatusInstance, now time.Time, recorded map[metrics.Owner]bool) {
	if s.cfg.Releases == nil {
		return
	}
	type dayKey struct{ fleet, box, account, app string }
	need := map[dayKey]bool{}
	for _, r := range rows {
		if r.Platform || r.Unattributed || r.Account == "" || r.App == "" || r.Host == "" {
			continue
		}
		if r.Fleet != "" && !recorded[metrics.Owner{Account: r.Account, App: r.App}] {
			// A fleet box tags readings with any app name under its
			// fleet's account; only an app with a record is read for.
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
