package main

import (
	"context"
	"os"
	"os/signal"
	"sync"
)

// shipStop is one carlos ship --rootfs's stop lifecycle, from before the
// check's probe is prepared to the end of the ship, so a stop signal at any
// point is handled the same way: the context is cancelled, which stops the
// runtime child (exec.CommandContext) and the probe fetch; the handler waits
// for every outside writer in flight (a runtime child being killed, an
// atomic cache write finishing or removing its temp file) to let go; then it
// removes the scratch paths registered with it and exits 130. Left to the
// runtime, a signal ends the process without running its defers, and the
// scratch (a spool plus a 2 GiB image), a half-written archive or a
// .carlos-check-probe-* temp file would stay behind; left to a cancelled
// context alone, the build (WriteSquashfs, the layer walk) would run on,
// because it watches none.
//
// The check (runRootfsCheck) ends itself on the cancelled context, removing
// its containers, volumes and image before it returns, so the build hands
// the ending over to the caller with disarm() before the check starts: the
// context stays cancellable, the handler exits nothing, and the caller
// removes the scratch and exits 130 when the context is done.
type shipStop struct {
	ctx    context.Context
	cancel context.CancelFunc
	exit   func(int) // os.Exit; a test's seam

	mu       sync.Mutex
	cond     *sync.Cond
	held     int      // outside writers in flight
	stopping bool     // the handler has seen the signal: no new writer starts
	paths    []string // removed on a stop, in order
	done     chan struct{}
	once     sync.Once
}

// newShipStop installs the stop signals' handling and starts the handler.
func newShipStop(parent context.Context) *shipStop {
	ctx, cancel := signal.NotifyContext(parent, shipRootfsStopSignals...)
	s := &shipStop{ctx: ctx, cancel: cancel, exit: os.Exit, done: make(chan struct{})}
	s.cond = sync.NewCond(&s.mu)
	s.ctx = context.WithValue(ctx, shipStopKey{}, s)
	go s.handle()
	return s
}

func (s *shipStop) handle() {
	select {
	case <-s.done:
		return
	case <-s.ctx.Done():
		// close disarms and then cancels, so both can be ready at once:
		// a disarmed handler acts on neither.
		select {
		case <-s.done:
			return
		default:
		}
	}
	s.mu.Lock()
	s.stopping = true
	for s.held > 0 {
		s.cond.Wait()
	}
	paths := s.paths
	s.mu.Unlock()
	for _, p := range paths {
		os.RemoveAll(p)
	}
	s.exit(130)
}

// remove registers path for removal on a stop.
func (s *shipStop) remove(path string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.paths = append(s.paths, path)
}

// hold marks an outside writer in flight until the returned release is
// called; a stop waits for it. Once a stop has begun it answers false, and
// the writer must not start.
func (s *shipStop) hold() (release func(), ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopping {
		return nil, false
	}
	s.held++
	var once sync.Once
	return func() {
		once.Do(func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.held--
			s.cond.Broadcast()
		})
	}, true
}

// disarm hands the ending over to the caller: the handler exits nothing
// from here on, and the context is still cancelled by a stop signal.
func (s *shipStop) disarm() {
	s.once.Do(func() { close(s.done) })
}

// close ends the lifecycle at the end of a ship: the handler is disarmed
// first, so the cancel that follows is not taken for a stop.
func (s *shipStop) close() {
	s.disarm()
	s.cancel()
}

// shipStopKey carries the lifecycle in the context, so the runtime runner
// and the probe cache's writer, which have no other way to it, can hold it.
type shipStopKey struct{}

// shipStopFrom is the lifecycle ctx carries, or nil (a test, or a caller
// outside a rootfs ship).
func shipStopFrom(ctx context.Context) *shipStop {
	s, _ := ctx.Value(shipStopKey{}).(*shipStop)
	return s
}

// holdShipStop marks an outside writer in flight for the lifecycle ctx
// carries, if any. It answers ctx.Err() when a stop has begun, so the writer
// does not start, else the release to defer.
func holdShipStop(ctx context.Context) (release func(), err error) {
	s := shipStopFrom(ctx)
	if s == nil {
		return func() {}, nil
	}
	release, ok := s.hold()
	if !ok {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return nil, context.Canceled
	}
	return release, nil
}
