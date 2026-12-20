package edge

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/assetcache"
	"github.com/carlosframework/platform/internal/imageurl"
	"github.com/carlosframework/platform/internal/imagewire"
	"github.com/carlosframework/platform/internal/registry"
)

// Serving /.carlos/img/ on a box that holds the route (edge image resize spec
// §6). A box without the route never comes here: it backhauls the request.

// imageHeader says how an image request was answered: one of the outcomes
// below. The refusals that come before any work carry none.
const imageHeader = "Carlos-Image"

// platformPrefix is the tree the platform answers itself. The app's copy of
// anything in it is never a source.
const platformPrefix = "/.carlos/"

// imageOutcome is what became of one variant, shared by every request that
// waited for it. Its status is the Carlos-Image value: resized and
// passthrough carry the entry to serve, the others are refusals.
type imageOutcome struct {
	status string
	entry  *assetcache.Entry
	// filled: the entry was not in the store before this request.
	filled bool
}

const (
	imageResized            = "resized"
	imagePassthrough        = "passthrough"
	imageSourceNotCacheable = "source-not-cacheable"
	imageNoTransform        = "no-transform"
	imageTooLarge           = "too-large"
	imageInvalid            = "invalid"
	imageBusy               = "busy"
)

// variantKey is the key of src transformed (spec §6, plan 1 spec gap 11): the
// source's own key, so a purge or a new owner drops it with the source, under
// a path no URL can have. opts is the canonical options without s.
func variantKey(src assetcache.Key, opts string, class imageurl.Class, engine string) assetcache.Key {
	src.Path = strings.Join([]string{"img:v1", opts, string(class), engine, src.Path}, "|")
	return src
}

// serveImageLocal answers every request under imageurl.Prefix for a route
// this box serves, and reports whether it did. False is an unarmed box,
// another path, or a route served over a tunnel or a fleet's channel, whose
// own box answers: the request goes on as if this were not here.
//
// The caller has run every gate, those that judge by path on the source's path
// too (imageSourcePath), and has not yet looked at anything that would pass
// the request on.
func (e *Edge) serveImageLocal(w http.ResponseWriter, r *http.Request, host string, up upstream) bool {
	st := e.images.Load()
	if st == nil || !strings.HasPrefix(r.URL.Path, imageurl.Prefix) || up.viaTunnel || up.route.IsForward() {
		return false
	}
	// No refusal is for a cache: each is about this moment's keys, sizes,
	// routes or load.
	noStore := func() { w.Header().Set("Cache-Control", "no-store") }
	notFound := func() bool {
		noStore()
		http.Error(w, http.StatusText(http.StatusNotFound), http.StatusNotFound)
		return true
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		noStore()
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return true
	}
	// Door traffic (lruBypassed, one-platform P15) is answered as a marked
	// request is: every variant and source is in the shared store, which a
	// door call never reads or fills, and the prefix never reaches the app.
	a, ok := e.localAssetHost(host, up)
	if !ok || lruBypassed(r) {
		return notFound()
	}
	if !assetUpstreamMatches(a, up) {
		// The policy's snapshot and the route's disagree about whose host
		// this is, for a moment. Neither's copy may be served.
		MarkAnswered(r)
		noStore()
		w.Header().Set(imageHeader, imageBusy)
		Unavailable(w, "image-upstream-mismatch", "temporarily busy", 2)
		return true
	}
	seg, source, ok := imageurl.SplitURL(r.URL)
	if !ok {
		return notFound()
	}
	opts, err := imageurl.ParseOptions(seg)
	if err != nil {
		noStore()
		http.Error(w, http.StatusText(http.StatusBadRequest), http.StatusBadRequest)
		return true
	}
	if !imageurl.CanonicalSource(source) || !assetPrefixMatch(a.Paths, source) || strings.HasPrefix(source, platformPrefix) {
		return notFound()
	}
	var keys []imageurl.Key
	if opts.Sig != "" {
		keys = st.keys.keys(up.route)
	}
	signed, ok := authoriseImage(opts, source, r.URL.RawQuery, a.Sizes, keys)
	if !ok {
		noStore()
		http.Error(w, http.StatusText(http.StatusForbidden), http.StatusForbidden)
		return true
	}
	if !e.planThrottleAdmit(w, r, up) {
		return true
	}
	in := imageInput{route: up.route, host: host, a: a, opts: opts, source: source, rawQuery: r.URL.RawQuery, signed: signed}
	e.serveImage(w, r, in, func(ctx context.Context, k assetcache.Key) (*assetcache.Entry, imageSourceResult) {
		return e.acquireSourceLocal(ctx, imageSourceRequest(ctx, r, source), up, k)
	})
	return true
}

// imageSourcePath is the source path inside a resize URL's path, false for any
// other path. The gates that judge a request by its path judge that too: the
// app's private paths (edgeRulesAdmit), the guard (guardServed) and the rate
// limit's path rules (rateAdmit). They do it wherever they run, on a box in
// front of the one that resizes and on one that is not armed, so it takes any
// spelling, not only the ones the handler accepts.
func imageSourcePath(p string) (string, bool) {
	rest, ok := strings.CutPrefix(p, imageurl.Prefix)
	if !ok {
		return "", false
	}
	i := strings.IndexByte(rest, '/')
	if i < 0 {
		return "", false
	}
	return rest[i:], true
}

// imageInput is one allowed request: whose it is, what it asks for, and
// whether it was signed.
type imageInput struct {
	route            registry.Route
	host             string
	a                HostAssets
	opts             imageurl.Options
	source, rawQuery string
	signed           bool
}

// serveImage answers an allowed request: from the stored variant, from
// another request's work on it, or by making it. acquire gets the source.
//
// The work is not the visitor's alone, so it goes on when they leave: others
// may be waiting on it, and the next request finds the variant stored. Every
// part of it has its own time limit.
func (e *Edge) serveImage(w http.ResponseWriter, r *http.Request, in imageInput, acquire func(ctx context.Context, srcKey assetcache.Key) (*assetcache.Entry, imageSourceResult)) {
	st, as := e.images.Load(), e.assets.Load()
	srcKey := assetcache.Key{Account: in.a.Account, App: in.a.App, Gen: in.a.Gen, Host: in.host, Path: in.source, RawQuery: in.rawQuery}
	class := imageurl.FormatClass(in.opts, r.Header, st.engine.AVIF)
	vk := variantKey(srcKey, in.opts.WithoutSig(), class, st.engine.Engine)

	if ent, ok := as.store.Get(vk); ok && e.serveImageEntry(w, r, ent, imageResized, "hit") == nil {
		return
	}
	leader, wait, done := st.flight.join(vk.ID())
	if !leader {
		o, ok := wait(r.Context())
		if !ok {
			o = &imageOutcome{status: imageBusy}
		}
		e.answerImage(w, r, o, "hit")
		return
	}
	// A panic leaves the waiters an answer too.
	defer done(&imageOutcome{status: imageBusy})
	o := e.makeImage(context.WithoutCancel(r.Context()), in, srcKey, vk, class, acquire)
	done(o)
	result := "hit"
	if o.filled {
		result = "miss"
	}
	e.answerImage(w, r, o, result)
}

// makeImage is the flight leader's work (spec §6 steps 3 to 6).
func (e *Edge) makeImage(ctx context.Context, in imageInput, srcKey, vk assetcache.Key, class imageurl.Class, acquire func(context.Context, assetcache.Key) (*assetcache.Entry, imageSourceResult)) *imageOutcome {
	st, as := e.images.Load(), e.assets.Load()
	refuse := func(status string) *imageOutcome { return &imageOutcome{status: status} }
	// Another leader may have stored it between this one's look and its join.
	if ent, ok := as.store.Get(vk); ok {
		return &imageOutcome{status: imageResized, entry: ent}
	}
	src, got := acquire(ctx, srcKey)
	switch got {
	case sourceOK, sourceFilled:
	case sourceNotCacheable:
		return refuse(imageSourceNotCacheable)
	default:
		return refuse(imageBusy)
	}
	if hasCCDirective(joinHeader(src.Meta.Header, "Cache-Control"), "no-transform") {
		return refuse(imageNoTransform)
	}
	resizable, err := imageResizable(src, st.engine.Inputs)
	if err != nil {
		return refuse(imageBusy)
	}
	passthrough := &imageOutcome{status: imagePassthrough, entry: src, filled: got == sourceFilled}
	if !resizable {
		return passthrough
	}

	release, ok := st.admit.acquire(ctx, srcKey.AppScope(), in.signed)
	if !ok {
		return refuse(imageBusy)
	}
	// The wait may have outlived the source: what it makes would have no
	// lifetime left to take from it.
	if !as.clock().Before(src.Meta.Expires) {
		release(true)
		return refuse(imageSourceNotCacheable)
	}
	began := time.Now()
	rep, out, busy, err := e.runImageJob(ctx, st.helper, st.engine.Engine, src, in.opts.WithoutSig(), class, vk, as.store, release)
	// Busy is no job, as no worker had the image, except when a worker made
	// something that was then not stored: the store had no room for it, or
	// another engine made it.
	if m := e.usageMeter.Load(); m != nil && (!busy || errors.Is(err, assetcache.ErrBusy) || errors.Is(err, errImageEngine)) {
		m.RecordImageTransform(in.route, time.Since(began))
	}
	if err != nil {
		e.logThrottled("image-job "+in.host, fmt.Sprintf("edge: resizing %s%s (%s): %v", in.host, in.source, in.opts.WithoutSig(), err))
	}
	switch {
	case busy:
		return refuse(imageBusy)
	case rep.Status == imagewire.StatusPassthrough:
		return passthrough
	case rep.Status == imagewire.StatusTooLarge:
		return refuse(imageTooLarge)
	case rep.Status != imagewire.StatusResized:
		return refuse(imageInvalid)
	}
	err = out.Commit(assetcache.Meta{
		Header:   variantHeader(src.Meta.Header, rep.Type, out.sha256, in.opts.F == ""),
		Lifetime: src.Meta.Lifetime,
		Expires:  src.Meta.Expires,
	}, false)
	if err != nil {
		out.Abort() // a no-op once Commit has settled the fill
		if errors.Is(err, assetcache.ErrTooLarge) {
			return refuse(imageSourceNotCacheable) // the app's headers: the body has fitted
		}
		e.logThrottled("image-commit "+in.host, fmt.Sprintf("edge: storing %s%s (%s): %v", in.host, in.source, in.opts.WithoutSig(), err))
	}
	ent, ok := as.store.Get(vk)
	if !ok {
		return refuse(imageBusy)
	}
	return &imageOutcome{status: imageResized, entry: ent, filled: true}
}

// answerImage answers r with o. result is the Carlos-Cache value when there
// is an entry to serve.
func (e *Edge) answerImage(w http.ResponseWriter, r *http.Request, o *imageOutcome, result string) {
	if o.entry != nil && e.serveImageEntry(w, r, o.entry, o.status, result) == nil {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if o.entry != nil || o.status == imageBusy { // an entry dropped since is busy too
		MarkAnswered(r)
		w.Header().Set(imageHeader, imageBusy)
		Unavailable(w, "image-busy", "temporarily busy", 2)
		return
	}
	w.Header().Set(imageHeader, o.status)
	http.Error(w, http.StatusText(http.StatusUnprocessableEntity), http.StatusUnprocessableEntity)
}

// serveImageEntry is serveAssetEntry with Carlos-Image saying status, whatever
// the entry's own header says. On an error nothing has been written.
func (e *Edge) serveImageEntry(w http.ResponseWriter, r *http.Request, ent *assetcache.Entry, status, result string) error {
	w.Header().Set(imageHeader, status)
	err := serveAssetEntry(w, r, ent, e.assets.Load().clock(), result)
	if err != nil {
		w.Header().Del(imageHeader)
	}
	return err
}

// variantHeader is what a variant keeps of its source's stored header: what
// the app says about the resource, without what describes the source's own
// bytes, and with the new bytes' type and ETag. auto is a format chosen by
// Accept, which the answer then varies by.
func variantHeader(src http.Header, mediaType, sha256 string, auto bool) http.Header {
	h := assetStoredHeader(src)
	for _, name := range []string{
		"Content-Type", "Content-Length", "Etag", "Last-Modified", "Content-Disposition",
		"Content-Md5", "Digest", "Content-Digest", "Repr-Digest",
	} {
		h.Del(name)
	}
	h.Set("Content-Type", mediaType)
	h.Set("ETag", `"`+sha256+`"`)
	if auto {
		h.Add("Vary", "Accept")
	}
	return h
}

// imageResizable reports whether src's first bytes are of a format the engine
// resizes: JPEG, PNG or WebP, and any other it names that is known here.
// Nothing is decoded.
func imageResizable(src *assetcache.Entry, inputs []string) (bool, error) {
	f, err := src.Open(false)
	if err != nil {
		return false, err
	}
	defer f.Close()
	head := make([]byte, 64)
	n, err := io.ReadFull(f, head)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return false, err
	}
	head = head[:n]
	format := imageFormat(head)
	return format == "jpeg" || format == "png" || format == "webp" || (format != "" && slices.Contains(inputs, format)), nil
}

// imageFormat names the raster format head starts, "" for anything else.
func imageFormat(head []byte) string {
	switch {
	case bytes.HasPrefix(head, []byte("\xff\xd8\xff")):
		return "jpeg"
	case bytes.HasPrefix(head, []byte("\x89PNG\r\n\x1a\n")):
		return "png"
	case len(head) >= 12 && string(head[:4]) == "RIFF" && string(head[8:12]) == "WEBP":
		return "webp"
	case len(head) >= 12 && string(head[4:8]) == "ftyp" && (string(head[8:12]) == "avif" || string(head[8:12]) == "avis"):
		return "avif"
	}
	return ""
}
