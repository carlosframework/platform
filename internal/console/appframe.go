package console

import (
	"context"
	"crypto/ed25519"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// The app-tab frame: the release-store reads every app tab makes before its
// own part (the channel listing and each channel pointer, the production
// flag, the pipeline), kept per app for appFrameTTL so a person moving
// between tabs does not pay them again on every view.
//
// READ YOUR OWN WRITES. Every console door that writes one of these objects
// sits under an {app} route, and registerRoute clears that app's entry
// before the door's response goes out (frameClearingWriter), so the page a
// write redirects to always loads fresh. A door with only {sqid} (or
// {account}) clears the whole account: the new-app and trash doors. That
// segment may be the account's NAME as well as its sqid (the browser and
// the CLI both resolve either), so a slot also remembers the account name
// its last view used and a clear matches the segment against both. Rename
// clears the new name itself. A writer outside the console (another
// console, a box, an operator's script) is seen within appFrameTTL.
//
// WRITE DOORS NEVER READ IT. A non-GET request's context carries
// frameBypassKey (registerRoute), and appFrame loads fresh for it without
// storing, so a write door that builds its page through appPage decides on
// nothing older than its own request. Doors that decide on these objects
// read them directly anyway.

// appFrameTTL is how long a frame is served without asking the bucket.
const appFrameTTL = 30 * time.Second

// frameChannel is one channel pointer as read: the verified pointer, or the
// read's error.
type frameChannel struct {
	Name    string
	Pointer *release.ChannelPointer
	Err     string
}

// appFrame is one app's frame. Each *Err holds the read's error text; a
// frame with any of them set is never cached.
type appFrame struct {
	Channels      []frameChannel
	ChannelsErr   string
	Production    *release.ProductionFlag
	ProductionErr string
	Pipeline      *release.Pipeline
	PipelineErr   string
}

// failed reports whether any read in the frame failed.
func (f appFrame) failed() bool {
	if f.ChannelsErr != "" || f.ProductionErr != "" || f.PipelineErr != "" {
		return true
	}
	for _, c := range f.Channels {
		if c.Err != "" {
			return true
		}
	}
	return false
}

// clone is a deep copy: every slice, every pointed-to struct and its slices.
// Cached frames are shared; what a caller gets is its own.
func (f appFrame) clone() appFrame {
	out := f
	if f.Channels != nil {
		out.Channels = make([]frameChannel, len(f.Channels))
		for i, c := range f.Channels {
			if c.Pointer != nil {
				p := *c.Pointer
				p.History = slices.Clone(c.Pointer.History)
				p.HistoryDigests = slices.Clone(c.Pointer.HistoryDigests)
				p.Audit = slices.Clone(c.Pointer.Audit)
				c.Pointer = &p
			}
			out.Channels[i] = c
		}
	}
	if f.Production != nil {
		p := *f.Production
		out.Production = &p
	}
	if f.Pipeline != nil {
		p := *f.Pipeline
		p.Channels = slices.Clone(f.Pipeline.Channels)
		out.Pipeline = &p
	}
	return out
}

// loadAppFrame makes the frame's reads: the channel listing and each
// channel, the production flag, and the pipeline (bounded by
// pipelineStoreTimeout, as it always was). The three are independent and
// run at once, and the channels are read readConcurrency at a time, kept in
// name order.
//
// A console without a deployment bucket (Config.Releases nil) has none of
// these objects, so its frame is the empty one: no channels, no production
// flag, no pipeline. Every app page reads the frame, so this is the one
// place a bucketless console must stop; the pages then say "no deployment
// bucket" where a section needs one (#720).
func loadAppFrame(ctx context.Context, st release.Store, pub ed25519.PublicKey, acct, app string) appFrame {
	var f appFrame
	if st == nil {
		return f
	}
	runConcurrently(
		func() { f.Channels, f.ChannelsErr = loadFrameChannels(ctx, st, pub, acct, app) },
		func() {
			if flag, err := release.GetProduction(ctx, st, pub, acct, app); err != nil {
				f.ProductionErr = err.Error()
			} else {
				f.Production = flag
			}
		},
		func() {
			pctx, cancel := context.WithTimeout(ctx, pipelineStoreTimeout)
			defer cancel()
			if pipe, err := release.GetPipeline(pctx, st, pub, acct, app); err != nil {
				f.PipelineErr = err.Error()
			} else {
				f.Pipeline = pipe
			}
		},
	)
	return f
}

// loadFrameChannels is the frame's channel listing and every channel's
// pointer, sorted by name, or the listing's error text.
func loadFrameChannels(ctx context.Context, st release.Store, pub ed25519.PublicKey, acct, app string) ([]frameChannel, string) {
	prefix := release.ChannelsPrefix(acct, app)
	keys, err := st.List(ctx, prefix)
	if err != nil {
		return nil, err.Error()
	}
	var names []string
	for _, k := range keys {
		name := strings.TrimPrefix(k, prefix)
		if !strings.HasSuffix(name, ".json") {
			continue
		}
		names = append(names, strings.TrimSuffix(name, ".json"))
	}
	sort.Strings(names)
	var out []frameChannel
	if len(names) > 0 {
		out = make([]frameChannel, len(names))
	}
	forEachLimit(len(names), readConcurrency, func(i int) {
		p, err := release.Channel(ctx, st, pub, acct, app, names[i])
		if err != nil {
			out[i] = frameChannel{Name: names[i], Err: err.Error()}
			return
		}
		out[i] = frameChannel{Name: names[i], Pointer: p}
	})
	return out, ""
}

type frameKey struct{ acct, app string }

// frameSlot is one (account, app)'s place in the cache: the stored frame,
// if any, and the generation every clear of it bumps. A slot exists only
// while it holds a frame or a load for it is in flight. name is the
// account's name as the last view of the slot knew it ("" when that view
// did not say), so an account-wide clear addressed by name finds the slot
// without a lookup.
type frameSlot struct {
	name    string
	frame   appFrame
	at      time.Time
	has     bool
	gen     uint64
	loading int
}

// appFrames is the cache. The zero value is ready (ttl 0 is appFrameTTL, nil
// now is time.Now), like keyedLocks, so &Server{} literals stay safe. It
// holds one slot per app viewed; nothing refreshes in the background.
//
// The generation is what stops a view that began before a write from
// putting the old frame back after the write's clear: get notes its slot's
// generation before loading and stores only if no clear of that slot has
// happened since. Generations live on the slots, so a clear only touches
// slots that already exist: the clears run on every non-GET request before
// any gate, and a name nobody has viewed allocates nothing. Slots are made
// only by get, which page views reach after their gate.
type appFrames struct {
	mu    sync.Mutex
	ttl   time.Duration
	now   func() time.Time
	slots map[frameKey]*frameSlot
}

func (c *appFrames) clock() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

func (c *appFrames) lifetime() time.Duration {
	if c.ttl > 0 {
		return c.ttl
	}
	return appFrameTTL
}

// get answers acct/app's frame from the cache while it is fresh, else from
// load, storing the result only when it has no error and no clear of this
// app happened while it loaded. Either way the caller gets its own copy.
func (c *appFrames) get(ctx context.Context, acct, app string, load func(context.Context) appFrame) appFrame {
	return c.getAs(ctx, acct, "", app, load)
}

// getAs is get for a caller that knows the account's name: the slot keeps
// it for clearAccount (see frameSlot).
func (c *appFrames) getAs(ctx context.Context, acct, name, app string, load func(context.Context) appFrame) appFrame {
	k := frameKey{acct, app}
	c.mu.Lock()
	now := c.clock()
	sl := c.slots[k]
	if sl != nil && name != "" {
		sl.name = name
	}
	if sl != nil && sl.has && now.Before(sl.at.Add(c.lifetime())) {
		f := sl.frame.clone()
		c.mu.Unlock()
		return f
	}
	if sl == nil {
		if c.slots == nil {
			c.slots = make(map[frameKey]*frameSlot)
		}
		sl = &frameSlot{name: name}
		c.slots[k] = sl
	}
	sl.loading++
	gen := sl.gen
	c.mu.Unlock()

	f := load(ctx)

	c.mu.Lock()
	defer c.mu.Unlock()
	sl.loading--
	if sl.gen == gen && !f.failed() {
		// Stamped with the time the load began: an entry never outlives
		// the TTL measured from its oldest read.
		sl.frame, sl.at, sl.has = f.clone(), now, true
	}
	c.dropIfIdle(k, sl)
	return f
}

// dropIfIdle removes a slot that holds no frame and has no load in flight.
// The slot is only removed from the map while no get holds it, so a clear
// always reaches the slot an in-flight load will check.
func (c *appFrames) dropIfIdle(k frameKey, sl *frameSlot) {
	if !sl.has && sl.loading == 0 && c.slots[k] == sl {
		delete(c.slots, k)
	}
}

// clearWhere drops the frame of every slot match picks and bumps its
// generation, so a load in flight for it will not store.
func (c *appFrames) clearWhere(match func(frameKey) bool) {
	c.clearSlots(func(k frameKey, _ *frameSlot) bool { return match(k) })
}

// clearSlots is clearWhere for a match that also reads the slot.
func (c *appFrames) clearSlots(match func(frameKey, *frameSlot) bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for k, sl := range c.slots {
		if !match(k, sl) {
			continue
		}
		sl.gen++
		sl.frame, sl.has = appFrame{}, false
		c.dropIfIdle(k, sl)
	}
}

// clearApp drops app's frame in every account (app names are per account,
// and a CLI door's account segment is not checked here).
func (c *appFrames) clearApp(app string) {
	c.clearWhere(func(k frameKey) bool { return k.app == app })
}

// clearAccount drops every frame of the account that seg names: seg is a
// request's raw path segment, so it matches a slot's account sqid or its
// account name (compared as matchAccounts does, ignoring case). It looks
// nothing up: a segment no slot knows clears, and allocates, nothing.
func (c *appFrames) clearAccount(seg string) {
	c.clearSlots(func(k frameKey, sl *frameSlot) bool {
		return k.acct == seg || (sl.name != "" && strings.EqualFold(sl.name, seg))
	})
}

// frameBypassKey marks a non-GET request's context: appFrame loads fresh
// for it and stores nothing.
type frameBypassKey struct{}

// appFrame is the frame for a page view: the cache over the console's
// release store, or a fresh load for a write door's request.
// acctName is the account's name when the caller has it (see frameSlot).
func (s *Server) appFrame(ctx context.Context, acct, acctName, app string) appFrame {
	load := func(ctx context.Context) appFrame {
		return loadAppFrame(ctx, s.cfg.Releases, s.cfg.ReleasePub, acct, app)
	}
	if ctx.Value(frameBypassKey{}) != nil {
		return load(ctx)
	}
	return s.frames.getAs(ctx, acct, acctName, app, load)
}

// frameClear is the clear registerRoute runs for a write request: the app
// for a pattern with {app}, else the account for one with {sqid} or
// {account}, else nothing (nil).
func (s *Server) frameClear(pattern string) func(r *http.Request) {
	switch {
	case strings.Contains(pattern, "{app}"):
		return func(r *http.Request) { s.frames.clearApp(r.PathValue("app")) }
	case strings.Contains(pattern, "{sqid}"):
		return func(r *http.Request) { s.frames.clearAccount(r.PathValue("sqid")) }
	case strings.Contains(pattern, "{account}"):
		return func(r *http.Request) { s.frames.clearAccount(r.PathValue("account")) }
	}
	return nil
}

// patternMethod is a mux pattern's method, "" for a method-less pattern.
func patternMethod(pattern string) string {
	if i := strings.IndexByte(pattern, ' '); i > 0 && !strings.Contains(pattern[:i], "/") {
		return pattern[:i]
	}
	return ""
}

// readOnlyMethod reports whether a request with this method cannot write.
func readOnlyMethod(m string) bool { return m == http.MethodGet || m == http.MethodHead }

// frameClearingWriter runs clear before the first byte of the response,
// header included, so a client that follows the response (a redirect, a
// reload) never sees a frame from before the write. The wrapper changes
// nothing else: Unwrap keeps http.ResponseController working.
type frameClearingWriter struct {
	http.ResponseWriter
	clear   func()
	cleared bool
}

func (w *frameClearingWriter) before() {
	if !w.cleared {
		w.cleared = true
		w.clear()
	}
}

func (w *frameClearingWriter) WriteHeader(code int) {
	w.before()
	w.ResponseWriter.WriteHeader(code)
}

func (w *frameClearingWriter) Write(b []byte) (int, error) {
	w.before()
	return w.ResponseWriter.Write(b)
}

func (w *frameClearingWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// withFrameClear wraps h for pattern: a GET or HEAD request passes through
// untouched; any other request is marked frameBypassKey and has its clear
// run before its first response byte and again when h returns (for work
// done after the response was started). Gate order is h's own: this runs
// nothing before h but the clear itself.
func (s *Server) withFrameClear(pattern string, h http.HandlerFunc) http.HandlerFunc {
	method := patternMethod(pattern)
	if readOnlyMethod(method) {
		return h
	}
	clear := s.frameClear(pattern)
	return func(w http.ResponseWriter, r *http.Request) {
		if readOnlyMethod(r.Method) {
			h(w, r)
			return
		}
		r = r.WithContext(context.WithValue(r.Context(), frameBypassKey{}, true))
		if clear == nil {
			h(w, r)
			return
		}
		cw := &frameClearingWriter{ResponseWriter: w, clear: func() { clear(r) }}
		defer clear(r)
		h(cw, r)
	}
}
