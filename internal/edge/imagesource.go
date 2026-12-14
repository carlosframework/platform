package edge

import (
	"context"
	"errors"
	"net/http"
	"net/url"

	"github.com/carlosframework/platform/internal/assetcache"
)

// Acquiring a resize request's source image (edge image resize spec §6): from
// this box's asset cache, or from the app as an ordinary asset fill whose
// response goes to nobody.

type imageSourceResult int

const (
	// sourceBusy: the source could not be had now; the visitor may try again.
	sourceBusy imageSourceResult = iota
	// sourceOK: the entry was in the store, or another request's fill put it
	// there.
	sourceOK
	// sourceFilled: this request filled it.
	sourceFilled
	// sourceNotCacheable: the app answered with something the asset rules do
	// not store.
	sourceNotCacheable
)

// imageSourceRequest is the request for source that r stands for: r with the
// source's path, and a HEAD, so that a fill of it buffers, tees nobody the
// body and ends with the entry or an error.
func imageSourceRequest(ctx context.Context, r *http.Request, source string) *http.Request {
	req := r.Clone(ctx)
	req.Method = http.MethodHead
	req.URL = &url.URL{Scheme: r.URL.Scheme, Host: r.URL.Host, Path: source, RawQuery: r.URL.RawQuery}
	req.RequestURI = req.URL.RequestURI()
	req.Body, req.ContentLength = http.NoBody, 0
	return req
}

// acquireSourceLocal is the source entry of k for r, an imageSourceRequest
// for a route this box holds. It shares the key's asset flight, so a page
// that asks for an image and its resized copies at once makes one request of
// the app, which passes the instance's rate limit like any fill.
func (e *Edge) acquireSourceLocal(ctx context.Context, r *http.Request, up upstream, k assetcache.Key) (*assetcache.Entry, imageSourceResult) {
	st := e.assets.Load()
	// A fill that stored nothing tells those who waited on it only that, so
	// one of them asks the app itself, once, to learn why.
	for range 2 {
		if ent, ok := st.store.Get(k); ok {
			return ent, sourceOK
		}
		leader, wait, done := st.flight.join(k.ID())
		if leader {
			return e.leadSourceFill(r, up, k, done)
		}
		if ent, ok := wait(ctx); ok {
			return ent, sourceOK
		}
	}
	return nil, sourceBusy
}

// leadSourceFill is the fill a source flight's leader owes.
func (e *Edge) leadSourceFill(r *http.Request, up upstream, k assetcache.Key, done func(*assetcache.Entry)) (*assetcache.Entry, imageSourceResult) {
	defer done(nil)
	// Another leader may have stored it between this one's look and its join.
	if ent, ok := e.assets.Load().store.Get(k); ok {
		done(ent)
		return ent, sourceOK
	}
	nobody := headlessWriter{}
	release, ok := e.rateAdmit(nobody, r, up)
	if !ok {
		return nil, sourceBusy
	}
	if release != nil {
		defer release()
	}
	ent, err := runFlightFill(r, release, done, func(ctx context.Context, onHeader func(assetVerdict, http.Header)) (*assetcache.Entry, error) {
		// Nobody is waiting to read it, so the fill's deadline is the end of
		// the client too: the app's request then ends with it, even before
		// its headers, where an asset's goes on for the visitor.
		return e.fillFromApp(ctx, nobody, r.WithContext(ctx), up, k, onHeader)
	}, nil)
	switch {
	case ent != nil:
		return ent, sourceFilled
	case errors.Is(err, errAssetUnstorable):
		return nil, sourceNotCacheable
	}
	return nil, sourceBusy
}

// headlessWriter is the client of a fill nobody is waiting to read. What is
// written to it, a refusal of the rate limit included, goes nowhere.
type headlessWriter http.Header

func (h headlessWriter) Header() http.Header       { return http.Header(h) }
func (headlessWriter) Write(p []byte) (int, error) { return len(p), nil }
func (headlessWriter) WriteHeader(int)             {}
