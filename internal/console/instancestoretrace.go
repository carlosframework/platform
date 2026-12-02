package console

// The timing line of a private-storage create (#1653 Step 0,
// docs/superpowers/specs/2026-12-02-async-private-store-design.md §2): one
// objstore.Trace on the create's context, timed at the door's own steps and
// the walk's, and logged once when the handler ends, success or failure. It
// names steps and counts only: no bucket, ARN, key id or error text.

import (
	"context"
	"log"
	"net/http"
	"time"

	"github.com/carlosframework/platform/internal/objstore"
	"github.com/carlosframework/platform/internal/perf"
	"github.com/carlosframework/platform/internal/provision"
)

// traceInstanceCreate puts a store timing trace on r's context and returns
// the request carrying it and the func that logs it, for the create door to
// defer. Only a create that reached the private-storage path logs: that is
// where privateStoreCeiling arms the trace.
func (s *Server) traceInstanceCreate(r *http.Request) (*http.Request, func()) {
	t := objstore.NewTrace(time.Now())
	r = r.WithContext(objstore.WithTrace(r.Context(), t))
	return r, func() {
		if label := t.Label(); label != "" {
			log.Printf("console: instance store timing %s: %s", label, t.Line(time.Now()))
		}
	}
}

// privateStoreCeiling is storeCeiling for a create whose app gives every
// instance its own store, timed as the trace's first step; nil when the app
// does not. It arms the create's trace, naming the store it is for and
// hanging each step on the request's perf spans as "store-<step>", so an
// over-budget warning names them too.
func (s *Server) privateStoreCeiling(ctx context.Context, m *provision.Manifest, acct *Account, app, env string) *doorRefusal {
	if !m.PrivateStorage {
		return nil
	}
	t := objstore.TraceFrom(ctx)
	t.Arm(acct.Sqid+"/"+app+"/"+env, func(name string) func() { return perf.SpanContext(ctx, "store-"+name) })
	defer t.Step("ceiling")()
	return s.storeCeiling(ctx, acct, app, env)
}

// lockAccountTimed is lockAccount, its wait timed on ctx's trace.
func (s *Server) lockAccountTimed(ctx context.Context, sqid string) func() {
	end := objstore.TraceFrom(ctx).Step("lockwait")
	unlock := s.lockAccount(sqid)
	end()
	return unlock
}

// lockStoreWalkTimed is the store walk lock, its wait timed on ctx's trace.
func (s *Server) lockStoreWalkTimed(ctx context.Context, sqid, app, env string) func() {
	end := objstore.TraceFrom(ctx).Step("walklock")
	unlock := s.storeWalks.lock(sqid, app, env)
	end()
	return unlock
}

// bumpCreateSerial is the create door's serial bump, its last step: timed,
// and the create's trace marked done.
func (s *Server) bumpCreateSerial(ctx context.Context) {
	t := objstore.TraceFrom(ctx)
	end := t.Step("serial")
	s.bumpSerial(ctx)
	end()
	t.Done()
}
