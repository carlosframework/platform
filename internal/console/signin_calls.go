package console

import (
	"context"
	"errors"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// Every bucket call made while a sign-in gate is turned on goes through one
// wrapper (Paul's ruling R16, 2026-12-15): set's checks, its touch and
// evidence, the floor, channel, box, cap and claim reads, the hold's re-read
// and the lifetime judge's own extra reads. Each call gets signinCallWithin
// of its own, inside whatever deadline its caller set (step 2's 20 s, the
// hold's 8 s), whichever ends first. So one slow or hung call fails alone
// and on time, and a slow but healthy fleet is limited only by the whole
// deadline, never by a budget shared among unrelated reads.
//
// TestSigninSetCallsGoThroughTheWrapper holds the code reachable from set to
// it, and TestSigninSetCallsAreMarked checks at run time that every call set
// makes carries the wrapper's mark.

// signinCallWithin is one bucket call's limit.
var signinCallWithin = 5 * time.Second

// signinCallKey marks a context made by the wrapper (signinCallCtx). Its
// value is the call's deadline, which nothing the call does may outlive.
type signinCallKey struct{}

// signinCallCtx is ctx for one call: its own limit, and the mark. A write's
// automatic change-index bump (release.WithBoundedChangeIndexBump) ends with
// it too, so no part of a call outlasts its deadline or the lock its caller
// holds.
func signinCallCtx(ctx context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(ctx, signinCallWithin)
	deadline, _ := ctx.Deadline()
	return release.WithBoundedChangeIndexBump(context.WithValue(ctx, signinCallKey{}, deadline)), cancel
}

// signinCalls is the deployment store with each call limited.
type signinCalls struct{ inner release.Store }

// signinModCalls is signinCalls for a store that can list with modification
// times, which the claim cache and the status reports use when they can.
type signinModCalls struct {
	signinCalls
	mod release.ModLister
}

// signinReads is the deployment store as set reads and writes it: the one
// way to it from the code that turns a gate on. A console with no bucket
// gets nil, which every caller has refused before.
func (s *Server) signinReads() release.Store {
	if s.cfg.Releases == nil {
		return nil
	}
	c := signinCalls{inner: s.cfg.Releases}
	if m, ok := s.cfg.Releases.(release.ModLister); ok {
		return signinModCalls{c, m}
	}
	return c
}

func (c signinCalls) Get(ctx context.Context, key string) ([]byte, string, error) {
	ctx, cancel := signinCallCtx(ctx)
	defer cancel()
	return c.inner.Get(ctx, key)
}

func (c signinCalls) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	ctx, cancel := signinCallCtx(ctx)
	defer cancel()
	return c.inner.Put(ctx, key, body, ifMatch)
}

func (c signinCalls) List(ctx context.Context, prefix string) ([]string, error) {
	ctx, cancel := signinCallCtx(ctx)
	defer cancel()
	return c.inner.List(ctx, prefix)
}

func (c signinCalls) ListDirs(ctx context.Context, prefix string) ([]string, error) {
	ctx, cancel := signinCallCtx(ctx)
	defer cancel()
	return c.inner.ListDirs(ctx, prefix)
}

// Delete refuses: turning a gate on deletes nothing, so a delete through
// here is a mistake, never a record gone.
func (c signinCalls) Delete(ctx context.Context, key string) error {
	return errSigninCallsDelete
}

var errSigninCallsDelete = errors.New("console: sign-in set deletes nothing")

func (c signinModCalls) ListMod(ctx context.Context, prefix string) ([]release.KeyMod, error) {
	ctx, cancel := signinCallCtx(ctx)
	defer cancel()
	return c.mod.ListMod(ctx, prefix)
}
