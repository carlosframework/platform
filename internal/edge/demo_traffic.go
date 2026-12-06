package edge

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httputil"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/edgeguard"
	"github.com/carlosframework/platform/internal/geoip"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/tunnelclient"
)

const demoWriteTimeout = 5 * time.Second
const demoDebitChunk = 32 << 10

type demoTrafficState struct {
	gate    *sync.RWMutex
	counter demo.TrafficCounter
	serving func(registry.Route, time.Time) bool
	mu      sync.Mutex
	retired map[demo.TrafficIdentity]bool
	active  map[*demoActive]demo.TrafficIdentity
}
type demoActive struct {
	cancel context.CancelFunc
	done   chan struct{}
}

// SetDemoTraffic is a startup hook. Serving is always checked separately from
// counter availability; forwarding edges need no local counter.
func (e *Edge) SetDemoTraffic(counter demo.TrafficCounter, serving func(registry.Route, time.Time) bool, gate ...*sync.RWMutex) {
	e.demoTrafficOnce.Do(func() {
		s := &demoTrafficState{counter: counter, serving: serving, retired: make(map[demo.TrafficIdentity]bool), active: make(map[*demoActive]demo.TrafficIdentity), gate: new(sync.RWMutex)}
		if len(gate) > 0 && gate[0] != nil {
			s.gate = gate[0]
		}
		e.demoTraffic = s
	})
}

// Fleet identity is distinct from the label used to group metrics.
func (e *Edge) SetDemoBoxLabel(box string) { e.demoBox = box }

func (e *Edge) demoReadLock() func() {
	if e.demoTraffic == nil {
		return func() {}
	}
	e.demoTraffic.gate.RLock()
	return e.demoTraffic.gate.RUnlock
}

// StopDemoTraffic closes this lifetime permanently and waits for all writers.
// The retirement worker calls it before local purge. Task 4 can also call it
// when applying an authenticated retirement; a later on cannot undo it.
func (e *Edge) StopDemoTraffic(ctx context.Context, id demo.TrafficIdentity) error {
	s := e.demoTraffic
	if s == nil {
		return demo.ErrTrafficUnavailable
	}
	s.mu.Lock()
	s.retired[id] = true
	var active []*demoActive
	for a, key := range s.active {
		if key == id {
			a.cancel()
			active = append(active, a)
		}
	}
	s.mu.Unlock()
	for _, a := range active {
		select {
		case <-a.done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

func demoTrafficID(rt registry.Route) demo.TrafficIdentity {
	return demo.TrafficIdentity{ID: rt.DemoID, Lifetime: rt.DemoLifetime, Host: rt.Host}
}

func (e *Edge) demoTrafficAllowed(rt registry.Route) bool {
	up, ok := e.lookupUpstream(rt.Host)
	if !ok || !e.demoRouteOK(rt.Host, up.route) || up.alias || up.platformAlias {
		return false
	}
	now := up.route
	if now.DemoID != rt.DemoID || now.DemoLifetime != rt.DemoLifetime || now.DemoExpiresAt != rt.DemoExpiresAt || now.Account != rt.Account || now.App != rt.App || now.Region != rt.Region || now.Assigned != rt.Assigned || now.FleetBox != rt.FleetBox || now.FleetLabel != rt.FleetLabel || (now.HoldOp != "" || registry.IsHold(now.Status)) {
		return false
	}
	if rt.IsForward() {
		return now.IsForward()
	}
	box := e.demoBox
	if box == "" {
		box = e.box
	}
	s := e.demoTraffic
	if s == nil || s.counter == nil || s.serving == nil || now.IsForward() || up.viaTunnel || box == "" || now.FleetBox != box {
		return false
	}
	s.mu.Lock()
	retired := s.retired[demoTrafficID(rt)]
	s.mu.Unlock()
	return !retired && s.serving(now, time.Now())
}

type demoOutputKey struct{}

func demoPlatformResponse(r *http.Request) {
	if w, ok := r.Context().Value(demoOutputKey{}).(*demoTrafficWriter); ok {
		w.overhead = true
	}
}

// serveDemoTraffic is the demo-only route. It never enters a shared cache,
// local-asset catch, held-stream reconnect, or raw-socket upgrade path.
func (e *Edge) serveDemoTraffic(dst http.ResponseWriter, r *http.Request, up upstream) {
	host, valid := demoAuthority(r.Host)
	if !valid {
		serveDemoPlain(dst, r, 400, "DEMO-GONE")
		return
	}
	if !e.demoRouteOK(host, up.route) || up.alias || up.platformAlias {
		serveDemoPlain(dst, r, 404, "DEMO-GONE")
		return
	}
	if !e.demo.EdgeProtections || !e.demoTrafficAllowed(up.route) {
		serveDemoPlain(dst, r, 503, "DEMO-UNAVAILABLE")
		return
	}
	if !up.route.IsForward() && e.demoMovedPage(dst, r, host) {
		return
	}
	r = r.Clone(r.Context())
	r.Host = host
	// Reuse transport authentication and header scrubbing. Client-supplied
	// markers never grant an exemption from the resident counter.
	geo := geoip.Capture(r.Header)
	hopPresent := r.Header.Get(hopHeader) != ""
	r, hopped := e.acceptHop(r, host)
	for _, key := range []string{assetAckHeader, assetExpiresHeader, assetFillHeader, tunnelclient.UpgradeHeader, tunnelclient.ReplicaProbeHeader, tunnelclient.LinkAppHeader, tunnelclient.ManagedProbeHeader, fleetProbeChannelHeader} {
		r.Header.Del(key)
	}
	door, isDoor := doorCallerFrom(r.Context())
	if isDoor && !doorOwnsRoute(door, up.route) {
		serveDemoPlain(dst, r, 404, "DEMO-GONE")
		return
	}
	ans := e.decideGeo(r, geo, hopPresent, hopped, isDoor)
	r = r.WithContext(context.WithValue(r.Context(), geoResultKey{}, ans))
	ans.WriteApp(r.Header)
	r = e.withForwardKey(r)
	ctx, cancel := context.WithDeadline(r.Context(), time.Unix(up.route.DemoExpiresAt, 0))
	defer cancel()
	r = r.WithContext(ctx)
	active := &demoActive{cancel: cancel, done: make(chan struct{})}
	if !up.route.IsForward() {
		s := e.demoTraffic
		s.mu.Lock()
		if s.retired[demoTrafficID(up.route)] {
			s.mu.Unlock()
			serveDemoPlain(dst, r, 404, "DEMO-GONE")
			return
		}
		s.active[active] = demoTrafficID(up.route)
		s.mu.Unlock()
		defer func() { s.mu.Lock(); delete(s.active, active); close(active.done); s.mu.Unlock() }()
	}
	// This only observes local memory. It also cancels a silent upstream when
	// controls expire, without waiting for another request or another body write.
	monitorDone := make(chan struct{})
	go func() {
		defer close(monitorDone)
		tick := time.NewTicker(100 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				if !e.demoTrafficAllowed(up.route) {
					cancel()
					return
				}
			}
		}
	}()
	defer func() { cancel(); <-monitorDone }()
	var delivered int64
	ob := &countingWriter{ResponseWriter: dst, n: &delivered}
	r, out := withOutcome(r)
	// The visitor's country (geoanswer.go) is the edge's own answer on a
	// demo as on every other site: answered below, after the demo's own
	// refusals and before the guard, the throttles and the demo's traffic
	// allowance, and never metered, counted or recorded, as on the
	// ordinary path.
	geoAsk := isGeoPath(r.URL.Path)
	if e.guard != guardOff && !geoAsk && !isDoor && !hopDoorFrom(ctx) && !fromTunnel(ctx) {
		out.guard = e.newGuardState(up.route)
		out.guard.acct, out.guard.app = release.RouteAccount(up.route), up.route.App
	}
	defer func() {
		if geoAsk {
			return
		}
		if m := e.usageMeter.Load(); m != nil {
			m.Record(up.route, up.route.Host, 1, delivered, hopped)
		}
		if ob.status >= 500 && !out.answered {
			e.emitEdgeError(up.route, up.viaTunnel, r, ob.status, out.cause)
		}
		e.observeAnalytics(up.route, r, ob, delivered)
		e.observeRecords(up.route, up.viaTunnel, r, ob, out)
		e.observeGuardCount(up.route, out)
		e.noteBurst(up.route, r, ob.status, out)
	}()
	wire := &demoTrafficWriter{lock: e.demoReadLock, dst: ob, request: r, header: make(http.Header), cancel: cancel, allowed: func() bool { return ctx.Err() == nil && e.demoTrafficAllowed(up.route) }, id: demoTrafficID(up.route), overhead: true}
	if !up.route.IsForward() {
		wire.counter = e.demoTraffic.counter
	}
	r = r.WithContext(context.WithValue(r.Context(), demoOutputKey{}, wire))
	wire.request = r
	// The outer policy controls all early exits. The byte writer is below the
	// compressor, so only the final representation spends the byte allowance.
	var output http.ResponseWriter = wire
	var gz *gzipWriter
	if !up.route.IsForward() && e.gzipOn {
		gz = newGzipWriter(output, r)
		if gz != nil {
			output = gz
		}
	}
	policy := e.beginDemoResponse(output, r).(*demoResponseWriter)
	defer func() {
		if p := recover(); p != nil {
			if gz != nil && gz.gz != nil {
				gz.gz.Reset(io.Discard)
				gzipPool.Put(gz.gz)
				gz.gz = nil
			}
			if p == http.ErrAbortHandler && wire.fallback {
				return
			}
			panic(p)
		}
		if policy.status == 0 {
			serveDemoPlain(policy, r, 502, "DEMO-RESPONSE")
		}
		if gz != nil {
			gz.finish()
		}
		wire.finish()
	}()
	refusal := &demoRefusalWriter{dst: policy, request: r, header: make(http.Header)}
	if e.admissionRefuses(refusal, r, up.route, ArmNone) || !e.importGateAdmit(refusal, r, host, up.route) || !e.planDisabledAdmit(refusal, r, host, up.route) {
		return
	}
	if geoAsk {
		// Through the demo's response policy, which keeps its own headers
		// (Cache-Control becomes its no-store) and refuses a cookie.
		serveGeoAnswer(policy, r)
		return
	}
	if out.guard != nil {
		if hit, matched := edgeguard.Check(r.URL.Path, r.URL.RawQuery); matched {
			if until, from, cooling := out.guard.cooling(r); cooling && burstDecide(refusal, r, until, from, up.viaTunnel || up.route.IsForward()) {
				return
			}
			if guardDecide(refusal, r, hit) {
				return
			}
		}
	}
	if !e.planThrottleAdmit(refusal, r, up) {
		return
	}
	releaseSlot, ok := e.rateAdmit(refusal, r, up)
	if !ok {
		return
	}
	if releaseSlot != nil {
		defer releaseSlot()
	}
	var appWriter http.ResponseWriter = policy
	if releaseSlot != nil {
		appWriter = &slotWriter{ResponseWriter: policy, release: releaseSlot}
	}
	if isUpgradeRequest(r) {
		serveDemoPlain(policy, r, 400, "DEMO-RESPONSE")
		return
	}
	for _, dest := range r.Header.Values("Sec-Fetch-Dest") {
		dest = strings.ToLower(strings.TrimSpace(dest))
		if dest == "worker" || dest == "serviceworker" || dest == "sharedworker" {
			serveDemoPlain(policy, r, 400, "DEMO-RESPONSE")
			return
		}
	}
	if !up.route.IsForward() {
		if e.serveDemoAsset(policy, r) {
			return
		}
		unlock := e.demoReadLock()
		err := demo.ErrTrafficUnavailable
		if wire.allowed() {
			err = wire.counter.Admit(ctx, wire.id)
		}
		unlock()
		if err != nil {
			status, copyID := demoTrafficError(err)
			serveDemoPlain(policy, r, status, copyID)
			return
		}
	}
	if !wire.allowed() {
		serveDemoPlain(policy, r, 503, "DEMO-UNAVAILABLE")
		return
	}
	wire.overhead = false
	proxy := up.proxy
	if p, ok := proxy.(*httputil.ReverseProxy); ok {
		proxy = e.demoProxy(p, up.route)
	}

	if proxy == nil {
		serveDemoPlain(policy, r, 503, "DEMO-UNAVAILABLE")
		return
	}
	// The page mark holder every proxied instance request carries
	// (pagemark.go), as ServeHTTP attaches it on the ordinary path, and the
	// page diagnostics (pagerecord.go) around the app's writer, so a marked
	// response says Carlos-Cache: bypass here too. Diagnostic only: a demo
	// response is never recorded into either cache. Platform refusals go to
	// refusal, beside it, and carry no diagnostic.
	if up.route.Kind == "instance" {
		r = withPageMarkHolder(r)
		appWriter = e.pageDiagnostics(r, host, up).wrap(appWriter)
	}
	if up.hibernating && e.act != nil {
		// The activator's own answers are platform refusals. A successful wake
		// invokes the app proxy with the normal counted writer instead.
		appProxy := http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) { proxy.ServeHTTP(appWriter, req) })
		if e.act.ServeHTTP(refusal, r, up.route, appProxy) {
			return
		}
	}
	proxy.ServeHTTP(appWriter, r)
}

func demoTrafficError(err error) (int, string) {
	if errors.Is(err, demo.ErrTrafficLimit) {
		return 429, "DEMO-LIMIT-PRECLAIM"
	}
	return 503, "DEMO-UNAVAILABLE"
}

// No embedding, Unwrap, Hijack or ReaderFrom: all output passes Write.
// Headers are delayed until a successful debit, so failure before output can
// still produce the bounded platform page instead of an empty app response.
type demoTrafficWriter struct {
	lock                                  func() func()
	dst                                   http.ResponseWriter
	request                               *http.Request
	header                                http.Header
	counter                               demo.TrafficCounter
	id                                    demo.TrafficIdentity
	cancel                                context.CancelFunc
	allowed                               func() bool
	status                                int
	committed, overhead, failed, fallback bool
}

func (w *demoTrafficWriter) Header() http.Header { return w.header }
func (w *demoTrafficWriter) WriteHeader(status int) {
	if w.status == 0 && status >= 200 {
		w.status = status
	}
}
func (w *demoTrafficWriter) deadline() error {
	err := http.NewResponseController(w.dst).SetWriteDeadline(time.Now().Add(demoWriteTimeout))
	if errors.Is(err, http.ErrNotSupported) {
		return nil
	}
	return err
}
func (w *demoTrafficWriter) commit() error {
	if w.committed {
		return nil
	}
	if w.status == 0 {
		w.status = 200
	}
	if err := w.deadline(); err != nil {
		return err
	}
	clear(w.dst.Header())
	for k, v := range w.header {
		w.dst.Header()[k] = append([]string(nil), v...)
	}
	w.dst.WriteHeader(w.status)
	w.committed = true
	return nil
}
func (w *demoTrafficWriter) check() error {
	if w.failed || !w.allowed() {
		return demo.ErrTrafficUnavailable
	}
	return nil
}
func (w *demoTrafficWriter) fail(err error) error {
	if w.failed {
		return err
	}
	w.failed = true
	w.cancel()
	if !w.committed {
		w.fallback = true
		status, copyID := demoTrafficError(err)
		// The fallback goes straight to the policy writer, outside this debit.
		_ = w.deadline()
		serveDemoPlain(w.dst, w.request, status, copyID)
	}
	return err
}
func (w *demoTrafficWriter) Write(p []byte) (int, error) {
	total := 0
	for len(p) > 0 {
		n, err := w.writeChunk(p[:min(len(p), demoDebitChunk)])
		total += n
		if err != nil {
			return total, err
		}
		if n == 0 {
			return total, io.ErrShortWrite
		}
		p = p[n:]
	}
	return total, nil
}
func (w *demoTrafficWriter) writeChunk(p []byte) (int, error) {
	if w.lock != nil {
		unlock := w.lock()
		defer unlock()
	}
	if err := w.check(); err != nil {
		return 0, w.fail(err)
	}
	if w.status == 0 {
		w.status = 200
	}
	if w.request.Method == "HEAD" || w.status == 204 || w.status == 205 || w.status == 304 {
		return len(p), nil
	}
	written := 0
	for len(p) > 0 {
		if err := w.check(); err != nil {
			return written, w.fail(err)
		}
		n := min(len(p), demoDebitChunk)
		allowed := int64(n)
		if w.counter != nil && !w.overhead {
			var err error
			allowed, err = w.counter.DebitBytes(w.request.Context(), w.id, int64(n))
			if err != nil {
				return written, w.fail(err)
			}
			if allowed < 0 || allowed > int64(n) {
				return written, w.fail(demo.ErrTrafficUnavailable)
			}
		}
		if allowed == 0 {
			return written, w.fail(demo.ErrTrafficLimit)
		}
		if err := w.check(); err != nil {
			return written, w.fail(err)
		}
		if err := w.commit(); err != nil {
			return written, w.fail(err)
		}
		if err := w.deadline(); err != nil {
			return written, w.fail(err)
		}
		got, err := w.dst.Write(p[:int(allowed)])
		written += got
		if err != nil {
			return written, w.fail(err)
		}
		if got != int(allowed) {
			return written, w.fail(io.ErrShortWrite)
		}
		if allowed < int64(n) {
			return written, w.fail(demo.ErrTrafficLimit)
		}
		p = p[n:]
	}
	return written, nil
}
func (w *demoTrafficWriter) FlushError() error {
	if w.lock != nil {
		unlock := w.lock()
		defer unlock()
	}
	if err := w.check(); err != nil {
		return w.fail(err)
	}
	if w.counter != nil && !w.overhead && !w.committed {
		if _, err := w.counter.DebitBytes(w.request.Context(), w.id, 0); err != nil {
			return w.fail(err)
		}
	}
	if err := w.commit(); err != nil {
		return w.fail(err)
	}
	if err := w.deadline(); err != nil {
		return w.fail(err)
	}
	if err := http.NewResponseController(w.dst).Flush(); err != nil {
		return w.fail(err)
	}
	return nil
}
func (w *demoTrafficWriter) Flush() { _ = w.FlushError() }
func (w *demoTrafficWriter) finish() {
	if w.lock != nil {
		unlock := w.lock()
		defer unlock()
	}
	if !w.failed && !w.allowed() {
		w.fail(demo.ErrTrafficUnavailable)
	}
	if !w.failed && !w.committed {
		if err := w.check(); err != nil {
			w.fail(err)
		} else if w.counter != nil && !w.overhead {
			if _, err := w.counter.DebitBytes(w.request.Context(), w.id, 0); err != nil {
				w.fail(err)
			}
		}
		if !w.failed {
			if err := w.commit(); err != nil {
				w.fail(err)
			}
		}
	}
	if w.failed && !w.fallback {
		panic(http.ErrAbortHandler)
	}
}

// Installed before the asset scrubber and version wrapper hide the proxy.
func (e *Edge) demoProxy(p *httputil.ReverseProxy, rt registry.Route) *httputil.ReverseProxy {
	cp := *p
	cp.ErrorHandler = func(w http.ResponseWriter, r *http.Request, _ error) { serveDemoPlain(w, r, 503, "DEMO-UNAVAILABLE") }
	if rt.IsForward() {
		base := cp.Transport
		if base == nil {
			base = http.DefaultTransport
		}
		if _, wrapped := base.(demoForwardTransport); !wrapped {
			cp.Transport = demoForwardTransport{base: base}
		}
	}
	if !rt.IsForward() {
		base := cp.Transport
		if base == nil {
			base = http.DefaultTransport
		}
		if _, wrapped := base.(demoBannerTransport); !wrapped {
			cp.Transport = demoBannerTransport{base: base, host: rt.Host, reportOrigin: e.demoReportOrigin, termsURL: e.demoTermsURL, expiresAt: rt.DemoExpiresAt}
		}
	}
	return &cp
}

// Existing admission/abuse/activation helpers keep their decision logic but
// demos use only bounded, approved plain refusals, outside lifetime bytes.
type demoRefusalWriter struct {
	dst     http.ResponseWriter
	request *http.Request
	header  http.Header
	wrote   bool
}

func (w *demoRefusalWriter) Header() http.Header { return w.header }
func (w *demoRefusalWriter) WriteHeader(status int) {
	if w.wrote || status < 200 {
		return
	}
	w.wrote = true
	copyID := "DEMO-UNAVAILABLE"
	switch status {
	case 404:
		copyID = "DEMO-GONE"
	case 429:
		copyID = "DEMO-LIMIT-PRECLAIM"
	default:
		if status < 400 {
			status = 503
		}
	}
	serveDemoPlain(w.dst, w.request, status, copyID)
}
func (w *demoRefusalWriter) Write(p []byte) (int, error) {
	if !w.wrote {
		w.WriteHeader(503)
	}
	return len(p), nil
}
func (w *demoRefusalWriter) Flush() {
	if !w.wrote {
		w.WriteHeader(503)
	}
	http.NewResponseController(w.dst).Flush()
}

// CancelDemoResponses ends current resident streams without retiring their
// lifetimes. With identities, only those responses are cancelled; without
// identities, off/disconnect cancels every response. The caller holds the
// serving gate after draining writes and before acknowledging the control.
func (e *Edge) CancelDemoResponses(ids ...demo.TrafficIdentity) {
	s := e.demoTraffic
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for a, id := range s.active {
		if len(ids) == 0 {
			a.cancel()
			continue
		}
		for _, revoked := range ids {
			if id == revoked {
				a.cancel()
				break
			}
		}
	}
}

// An absent Accept-Encoding must not let net/http negotiate and transparently
// decompress on a forwarding hop. The resident owns the wire representation.
type demoForwardTransport struct{ base http.RoundTripper }

func (t demoForwardTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	req := r.Clone(r.Context())
	if req.Header.Get("Accept-Encoding") == "" {
		req.Header.Set("Accept-Encoding", "identity")
	}
	return t.base.RoundTrip(req)
}
