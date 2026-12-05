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

	views := make([][]BoxMetricsView, len(targets))
	errs := make([]error, len(targets))
	stores := make([]*fleetChunkStore, len(targets))
	var wg sync.WaitGroup
	sem := make(chan struct{}, fleetSweepFleets)
	for i, t := range targets {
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
			views[i], errs[i] = sweepFleet(fctx, st, t.Labels)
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

// sweepFleet is one fleet's registered boxes, each swept for 48 hours,
// metricsSweepBoxes at a time. Nothing under the fleet's prefix is listed:
// each box's 48 window keys are read by name (sweepBoxIn with no ETags), so
// keys a box writes beside its chunks cost nothing, and no parsed chunk is
// kept between sweeps (review round 3). A box with no chunks has no units
// and so no rows. Any box failing fails the fleet.
func sweepFleet(ctx context.Context, st release.Store, labels []string) ([]BoxMetricsView, error) {
	views := make([]BoxMetricsView, len(labels))
	errs := make([]error, len(labels))
	var wg sync.WaitGroup
	sem := make(chan struct{}, metricsSweepBoxes)
	for i, box := range labels {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			// No ETags: the chunk cache is neither read nor written.
			views[i], errs[i] = sweepBoxIn(ctx, st, &chunkCache{}, box, nil)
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

// The strict fleet-chunk limits (Paul, 2026-12-05, #1716: stopping rule
// 2, option 1; the unit budget in round 4). A box samples once a minute,
// so an hour's chunk holds about 60 samples of 10 to 15 units, about 900
// units in all. Bytes alone do not bound the work: the sweep builds a
// series per unit as long as all the box's samples together, and keeps
// the parsed samples while it does, so a chunk of empty samples or one
// very wide sample, well under fleetChunkReadCap, could cost gigabytes.
// With these limits a box is at most 48 chunks of 8,192 units each.
const (
	fleetChunkMaxSamples = 120
	fleetSampleMaxUnits  = 512
	fleetChunkMaxUnits   = 8192
)

// errFleetChunkRefused is a fleet chunk past the limits, or one the strict
// reader could not read.
var errFleetChunkRefused = errors.New("fleet chunk refused")

// fleetChunkAdmissible reports whether a fleet's raw chunk for the hour
// starting at hour is admitted: a JSON object whose samples, if any, are
// at most fleetChunkMaxSamples, each a JSON object with its time inside the
// hour and at most fleetSampleMaxUnits units, and at most
// fleetChunkMaxUnits units over the chunk.
//
// It fails closed, twice. First it walks the JSON tokens without building
// the samples, so a refused chunk costs no more than its bytes; any shape
// it does not expect, or JSON it cannot read, refuses (encoding/json skips
// a mistyped field and still builds the rest, so leaving such a body to
// the decoder is not safe). Field names are matched as encoding/json
// matches them, regardless of case. Then it decodes the chunk as the sweep
// will: a decode error refuses, and the decoded counts are checked again,
// so no difference between the two readers can let a chunk through.
func fleetChunkAdmissible(body []byte, hour time.Time) error {
	if err := fleetChunkTokens(body, hour); err != nil {
		return err
	}
	var chunk metrics.RawChunk
	if err := json.Unmarshal(body, &chunk); err != nil {
		return errFleetChunkRefused
	}
	if len(chunk.Samples) > fleetChunkMaxSamples {
		return errFleetChunkRefused
	}
	total := 0
	for _, sm := range chunk.Samples {
		total += len(sm.Units)
		if len(sm.Units) > fleetSampleMaxUnits || total > fleetChunkMaxUnits || !inHour(sm.At, hour) {
			return errFleetChunkRefused
		}
	}
	return nil
}

func inHour(at, hour time.Time) bool {
	return !at.Before(hour) && at.Before(hour.Add(time.Hour))
}

// fleetChunkTokens is fleetChunkAdmissible's token walk. Every path that
// is not the expected shape refuses.
func fleetChunkTokens(body []byte, hour time.Time) error {
	dec := json.NewDecoder(bytes.NewReader(body))
	if !nextDelim(dec, '{') {
		return errFleetChunkRefused
	}
	samples, units := 0, 0
	for dec.More() {
		key, ok := keyToken(dec)
		if !ok {
			return errFleetChunkRefused
		}
		if !strings.EqualFold(key, "samples") {
			if skipValue(dec) != nil {
				return errFleetChunkRefused
			}
			continue
		}
		null, ok := openOrNull(dec, '[')
		if !ok {
			return errFleetChunkRefused
		}
		if null {
			continue
		}
		for dec.More() {
			samples++
			if samples > fleetChunkMaxSamples {
				return errFleetChunkRefused
			}
			n, err := sampleTokens(dec, hour)
			if err != nil {
				return err
			}
			units += n
			if units > fleetChunkMaxUnits {
				return errFleetChunkRefused
			}
		}
		if !nextDelim(dec, ']') {
			return errFleetChunkRefused
		}
	}
	if !nextDelim(dec, '}') {
		return errFleetChunkRefused
	}
	// Nothing after the object: encoding/json refuses trailing data too,
	// and a walk that stopped early must not let it through.
	if _, err := dec.Token(); err != io.EOF {
		return errFleetChunkRefused
	}
	return nil
}

// sampleTokens walks one sample: a JSON object whose time is inside the
// hour and whose units are at most the limit. It returns its unit count.
// A sample with no time, or a time that is not a string, is refused.
func sampleTokens(dec *json.Decoder, hour time.Time) (int, error) {
	if !nextDelim(dec, '{') {
		return 0, errFleetChunkRefused
	}
	sawAt, units := false, 0
	for dec.More() {
		key, ok := keyToken(dec)
		if !ok {
			return 0, errFleetChunkRefused
		}
		switch {
		case strings.EqualFold(key, "at"):
			tok, err := dec.Token()
			str, isStr := tok.(string)
			if err != nil || !isStr {
				return 0, errFleetChunkRefused
			}
			at, err := time.Parse(time.RFC3339Nano, str)
			if err != nil || !inHour(at, hour) {
				return 0, errFleetChunkRefused
			}
			sawAt = true
		case strings.EqualFold(key, "units"):
			null, ok := openOrNull(dec, '{')
			if !ok {
				return 0, errFleetChunkRefused
			}
			if null {
				continue
			}
			for dec.More() {
				if _, ok := keyToken(dec); !ok {
					return 0, errFleetChunkRefused
				}
				units++
				if units > fleetSampleMaxUnits {
					return 0, errFleetChunkRefused
				}
				if skipValue(dec) != nil {
					return 0, errFleetChunkRefused
				}
			}
			if !nextDelim(dec, '}') {
				return 0, errFleetChunkRefused
			}
		default:
			if skipValue(dec) != nil {
				return 0, errFleetChunkRefused
			}
		}
	}
	if !nextDelim(dec, '}') || !sawAt {
		return 0, errFleetChunkRefused
	}
	return units, nil
}

// nextDelim reads the next token and reports whether it is the delimiter d.
func nextDelim(dec *json.Decoder, d json.Delim) bool {
	tok, err := dec.Token()
	got, ok := tok.(json.Delim)
	return err == nil && ok && got == d
}

// openOrNull reads a value that must be the opening delimiter d or JSON
// null; ok is false for anything else.
func openOrNull(dec *json.Decoder, d json.Delim) (null, ok bool) {
	tok, err := dec.Token()
	if err != nil {
		return false, false
	}
	if tok == nil {
		return true, true
	}
	got, isDelim := tok.(json.Delim)
	return false, isDelim && got == d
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
// refused. No chunk is kept between sweeps (sweepFleet), so every sweep
// reads, refuses and reports it again.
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
		log.Printf("console: fleet metrics: %s refused: not a chunk within %d samples, each inside its hour with %d units at most, %d units in all",
			key, fleetChunkMaxSamples, fleetSampleMaxUnits, fleetChunkMaxUnits)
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
				raw, err := readUsageDayCapped(readCtx, st, key)
				if errors.Is(err, os.ErrNotExist) {
					continue
				}
				if err != nil {
					log.Printf("console: status request rates: fleet %q key %s: %v", k.fleet, key, err)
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

// readUsageDayCapped streams a usage day and reads no more than
// usageDayReadCap and one byte of it (review round 3): a box writes its own
// usage days, up to the store door's PUT limit. A store that cannot stream
// is not read whole instead; the day is left out.
func readUsageDayCapped(ctx context.Context, st release.Store, key string) ([]byte, error) {
	rc, _, err := release.OpenObjectStreaming(ctx, st, key)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	b, err := io.ReadAll(io.LimitReader(rc, usageDayReadCap+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > usageDayReadCap {
		return nil, errUsageDayTooLarge
	}
	return b, nil
}
