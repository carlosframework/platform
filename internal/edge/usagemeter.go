package edge

import (
	"bufio"
	"fmt"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/edgeguard"
	"github.com/carlosframework/platform/internal/ratelimit"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/usage"
)

// UsageMeter accumulates per-route request/byte counters between flushes.
// Record sits on the serving path: one lock and at most two map updates per
// request, no I/O. Drain swaps the maps out for the usage flush loop
// (internal/host), so a slow bucket write never blocks serving.
//
// It also keeps the edge-protection counts (RecordGuard) per host-owner,
// apart from the traffic rows: a row restarts its refusal counters when its
// owner changes, while each owner keeps its own protection counts.
//
// And it keeps the per-instance family (instance usage spec §4, §5): an
// instance route's exchanges by the UTC hour Record ran in, and by the
// route row's account, app and instance host at that moment. Record runs
// after the last byte, so an exchange counts whole in the hour it
// completed.
type UsageMeter struct {
	mu    sync.Mutex
	m     map[string]usage.EdgeRow
	guard map[guardOwner]usage.GuardDelta
	inst  map[usage.InstanceBucket]usage.InstanceCount
	// now is the clock the hour is read from; time.Now unless SetClock.
	now func() time.Time
	// instOff: CARLOS_INSTANCE_USAGE=off. The old family counts as ever.
	instOff bool
}

// guardOwner keys a protection delta between flushes. A struct rather than
// usage.GuardKey's string, so counting a check on the serving path builds no
// string; Drain makes the keys once per flush.
type guardOwner struct{ host, account, app string }

// NewUsageMeter returns an empty meter.
func NewUsageMeter() *UsageMeter {
	return &UsageMeter{
		m:     map[string]usage.EdgeRow{},
		guard: map[guardOwner]usage.GuardDelta{},
		inst:  map[usage.InstanceBucket]usage.InstanceCount{},
		now:   time.Now,
	}
}

// SetClock replaces the clock the per-instance hour is read from. For tests.
func (u *UsageMeter) SetClock(now func() time.Time) {
	u.mu.Lock()
	u.now = now
	u.mu.Unlock()
}

// DisableInstances stops the per-instance family (CARLOS_INSTANCE_USAGE=off):
// Record then counts only the old per-host rows, and Drain returns no
// Instances.
func (u *UsageMeter) DisableInstances() {
	u.mu.Lock()
	u.instOff = true
	u.inst = map[usage.InstanceBucket]usage.InstanceCount{}
	u.mu.Unlock()
}

// Record adds one served exchange for rt. hopped says the request arrived
// over a verified backhaul hop from a sibling edge (homemap.go) — the same
// exchange is then ALSO added to the row's hop counters, which are a subset
// annotation inside Requests/BytesOut and never a second exchange (see
// usage.EdgeRow). One method rather than a separate RecordHop: two methods
// for one exchange invite calling both, which is exactly the double count
// this arrangement exists to make impossible.
//
// instance is the instance host the per-instance family counts the
// exchange under, read only when rt is an instance route: rt.Host where the
// route row served is the instance's own, "" where the exchange is this
// app's but not attributable to one instance (a far alias delivery). It
// never changes the old per-host row, which keys by rt.Host as ever.
func (u *UsageMeter) Record(rt registry.Route, instance string, requests, bytes int64, hopped bool) {
	account := release.RouteAccount(rt)
	u.mu.Lock()
	row := u.m[rt.Host]
	row.SetOwner(account, rt.App)
	row.Requests += requests
	row.BytesOut += bytes
	if hopped {
		row.HopRequests += requests
		row.HopBytesOut += bytes
	}
	u.m[rt.Host] = row
	if rt.Kind == "instance" && !u.instOff {
		k := usage.InstanceBucket{Hour: u.now().Unix() / 3600, Account: account, App: rt.App, Instance: instance}
		c := u.inst[k]
		c.Requests += requests
		c.BytesOut += bytes
		if hopped {
			c.HopRequests += requests
			c.HopBytesOut += bytes
		}
		u.inst[k] = c
	}
	u.mu.Unlock()
}

// RecordRateLimited counts one request the rate limit refused, or in
// observe mode would have refused, against rt. The request itself is
// counted by Record like any other answer; these counters say why it was
// (or would have been) a 429.
func (u *UsageMeter) RecordRateLimited(rt registry.Route, d ratelimit.Decision) {
	if d == ratelimit.Allow {
		return
	}
	u.mu.Lock()
	row := u.m[rt.Host]
	row.SetOwner(release.RouteAccount(rt), rt.App)
	if d == ratelimit.Shed {
		row.RateShed++
	} else {
		row.RateCeiling++
	}
	u.m[rt.Host] = row
	u.mu.Unlock()
}

// RecordPlanThrottled counts one request refused because rt's account is
// slowed down by its plan (plans 4c).
func (u *UsageMeter) RecordPlanThrottled(rt registry.Route) {
	u.mu.Lock()
	row := u.m[rt.Host]
	row.SetOwner(release.RouteAccount(rt), rt.App)
	row.PlanThrottled++
	u.m[rt.Host] = row
	u.mu.Unlock()
}

// RecordImageTransform counts one image resize job for rt's app and its wall
// time d, in whole milliseconds rounded up. The job is not a request; what
// the visitor is sent is counted by Record.
func (u *UsageMeter) RecordImageTransform(rt registry.Route, d time.Duration) {
	u.mu.Lock()
	row := u.m[rt.Host]
	row.SetOwner(release.RouteAccount(rt), rt.App)
	row.ImageTransforms++
	row.ImageTransformMS += int64((d + time.Millisecond - 1) / time.Millisecond)
	u.m[rt.Host] = row
	u.mu.Unlock()
}

// RecordGuard counts one request the hard and probe checks looked at on
// this box, against rt's host and current owner. rule is the rule that
// matched it, nil when none did, and blocked says the block page answered
// it. A match on a burst rule is checked but not caught: an admin page is a
// normal thing to visit once, so counting it would show a site's own
// visitors as bad traffic. The host's traffic row is not touched; the
// request itself is counted by Record like any other answer.
func (u *UsageMeter) RecordGuard(rt registry.Route, rule *edgeguard.Rule, blocked bool) {
	k := guardOwner{host: rt.Host, account: release.RouteAccount(rt), app: rt.App}
	u.mu.Lock()
	d := u.guard[k]
	d.Host, d.Account, d.App = k.host, k.account, k.app
	d.Checked++
	if rule != nil && rule.Mode != edgeguard.ModeBurst {
		if blocked {
			d.Block++
		} else {
			d.Watch++
		}
		if d.Groups == nil {
			d.Groups = map[string]int64{}
		}
		usage.AddGroup(d.Groups, rule.Tier.String()+"/"+rule.Group, 1)
	}
	u.guard[k] = d
	u.mu.Unlock()
}

// Drain returns the accumulated rows, protection counts and per-instance
// buckets (nil when there are none) and resets the meter.
func (u *UsageMeter) Drain() usage.EdgeFlush {
	u.mu.Lock()
	rows, guard, inst := u.m, u.guard, u.inst
	u.m = map[string]usage.EdgeRow{}
	u.guard = map[guardOwner]usage.GuardDelta{}
	u.inst = map[usage.InstanceBucket]usage.InstanceCount{}
	u.mu.Unlock()
	f := usage.EdgeFlush{Rows: rows}
	if len(inst) > 0 {
		f.Instances = inst
	}
	if len(guard) > 0 {
		f.Guard = make(map[string]usage.GuardDelta, len(guard))
		for k, d := range guard {
			f.Guard[usage.GuardKey(k.host, k.account, k.app)] = d
		}
	}
	return f
}

// countingWriter counts response body bytes and OBSERVES the final status
// and Content-Type (spec 2026-09-07 §3.3): it is the one wrapper installed
// at a single site for every response shape — cache hit, plain proxy,
// hibernating, upgrade — so it is where the edge learns that an upstream
// answered 5xx (an edge error) or served HTML (a pageview, step 2). It
// sits below the compressor, so Content-Type is the synced value
// gzipWriter.syncHeader copied down before calling this WriteHeader.
// Deliberately does NOT implement io.ReaderFrom: io.Copy falls back to
// Write, which counts. Hijack/Flush forward via the interfaces the wrapped
// writer provides, mirroring recordingResponseWriter (edge.go).
type countingWriter struct {
	http.ResponseWriter
	n        *int64
	status   int    // final status (>= 200); 0 until one is written
	ctype    string // Content-Type at the final WriteHeader
	wroteHdr bool
	// hijacked: a Hijack succeeded. On the serving path only
	// httputil.ReverseProxy hijacks, to relay an upstream's 101, which it
	// writes to the hijacked connection, never through WriteHeader, so
	// status stays 0. The request record reads this to file the answer as
	// the 101 it was (observeRecords).
	hijacked bool
	// privateNoStore: a sign-in admission let this response through (spec
	// §9), so it leaves with Cache-Control: private, no-store at its final
	// commit, whatever the app said.
	privateNoStore bool
}

// commitPrivate sets the sign-in admission's Cache-Control just before the
// response's headers are committed.
func (c *countingWriter) commitPrivate() {
	if c.privateNoStore && !c.wroteHdr {
		c.ResponseWriter.Header().Set("Cache-Control", "private, no-store")
	}
}

// WriteHeader latches the first final status. 1xx are forwarded and never
// latched (recordingResponseWriter.WriteHeader's reasoning).
func (c *countingWriter) WriteHeader(status int) {
	if status < 200 {
		c.ResponseWriter.WriteHeader(status)
		return
	}
	if !c.wroteHdr {
		c.commitPrivate()
		c.wroteHdr = true
		c.status = status
		c.ctype = c.ResponseWriter.Header().Get("Content-Type")
	}
	c.ResponseWriter.WriteHeader(status)
}

func (c *countingWriter) Write(p []byte) (int, error) {
	if !c.wroteHdr {
		c.commitPrivate()
		c.wroteHdr = true
		c.status = http.StatusOK
		c.ctype = c.ResponseWriter.Header().Get("Content-Type")
	}
	n, err := c.ResponseWriter.Write(p)
	*c.n += int64(n)
	return n, err
}

// Hijack forwards to the underlying ResponseWriter's http.Hijacker, when it
// implements one — the same optional-interface pattern the stdlib itself
// uses, and the same forwarding recordingResponseWriter provides.
func (c *countingWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	hj, ok := c.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, fmt.Errorf("edge: underlying ResponseWriter does not support http.Hijacker")
	}
	conn, brw, err := hj.Hijack()
	if err == nil {
		c.hijacked = true
	}
	return conn, brw, err
}

// Unwrap lets http.NewResponseController reach the underlying writer (write
// deadlines for held event streams).
func (c *countingWriter) Unwrap() http.ResponseWriter { return c.ResponseWriter }

// Flush forwards to the underlying ResponseWriter's http.Flusher, when it
// implements one — needed so a metered (non-upgrade) response can still
// stream incrementally to the real client, e.g. Server-Sent Events, instead
// of buffering until the handler returns.
func (c *countingWriter) Flush() {
	c.commitPrivate()
	if f, ok := c.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}
