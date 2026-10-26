package console

import (
	"context"
	"log"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/regionlabel"
	"github.com/carlosframework/platform/internal/release"
)

// The region name map (region labels spec §3.2, §7). It is rebuilt from one
// edges read when the change index shows control/edges at a new generation,
// at most once per regionNamesFloor, else on the backstop. It never polls
// the change index itself: it reads the generation the record view's own
// polls observed (release.ChangeWatch.Gen). Nothing reads edges files while
// rendering.
const (
	regionNamesFloor = 10 * time.Minute
	regionNamesTick  = time.Minute
	regionNamesScope = "control/edges"
)

// scopeGens is the one thing the map asks of the change index.
type scopeGens interface {
	Gen(scope string) (uint64, bool)
}

// regionNamesState is Server.labelNames.
type regionNamesState struct {
	mu       sync.Mutex
	names    regionlabel.Names
	read     bool          // a rebuild has produced names
	lastOK   bool          // the last try succeeded (a complete read)
	readAt   time.Time     // the last rebuild that produced names
	tryAt    time.Time     // the last try, whatever its outcome
	gen      uint64        // control/edges' generation when names were last read
	genKnown bool          // ... and whether the watch could vouch for it
	backstop time.Duration // this cycle's jittered backstop
}

// due says whether a rebuild should be tried at now, given the scope's
// generation (genOK false: the watch cannot vouch, so only the backstop
// counts). A failed or incomplete try is retried at the floor.
func (st *regionNamesState) due(now time.Time, gen uint64, genOK bool) bool {
	st.mu.Lock()
	defer st.mu.Unlock()
	switch {
	case st.tryAt.IsZero():
		return true
	case !st.lastOK:
		return now.Sub(st.tryAt) >= regionNamesFloor
	case genOK && (!st.genKnown || gen != st.gen):
		return now.Sub(st.tryAt) >= regionNamesFloor
	}
	return now.Sub(st.readAt) >= st.backstop
}

// regionNamesBackstop is release.ChangeIndexBackstop jittered by up to 10%
// either way, drawn once per cycle.
func regionNamesBackstop() time.Duration {
	b := release.ChangeIndexBackstop
	return b - b/10 + rand.N(b/5)
}

// regionNames is the last good map; the zero Names (every label its code)
// before one.
func (s *Server) regionNames() regionlabel.Names {
	s.labelNames.mu.Lock()
	defer s.labelNames.mu.Unlock()
	return s.labelNames.names
}

// regionHome is the home's name every label folds "" into: claims-aware,
// as homeRegionOut is.
func (s *Server) regionHome() string { return s.homeRegionOut("") }

// refreshRegionNames tries one rebuild when it is due, and reports whether
// it tried. A failed listing, and a read that is not complete (a file that
// would not read or parse), is a failed rebuild (spec §3.2): the old map
// stays, before the first success every label is its code, and the next
// try is at the floor. A partial read is never folded: a missing file can
// change which AWS region wins a code's vote.
func (s *Server) refreshRegionNames(ctx context.Context, gens scopeGens, now time.Time) bool {
	if s.cfg.Releases == nil {
		return false
	}
	var gen uint64
	var genOK bool
	if gens != nil {
		gen, genOK = gens.Gen(regionNamesScope)
	}
	st := &s.labelNames
	if !st.due(now, gen, genOK) {
		return false
	}
	snap, err := edgesfile.ReadSnapshot(ctx, s.cfg.Releases)
	st.mu.Lock()
	defer st.mu.Unlock()
	st.tryAt = now
	switch {
	case err != nil:
		log.Printf("console: region names: listing %s: %v; labels keep the names read %s", edgesfile.Prefix, err, readWhen(st))
		st.lastOK = false
		return true
	case !snap.Complete:
		log.Printf("console: region names: an edges file under %s would not read or parse; labels keep the names read %s", edgesfile.Prefix, readWhen(st))
		st.lastOK = false
		return true
	}
	st.names = regionlabel.NamesFrom(snap, s.regionHome())
	st.read, st.lastOK = true, true
	st.readAt, st.gen, st.genKnown = now, gen, genOK
	st.backstop = regionNamesBackstop()
	return true
}

// readWhen says when the held names were read, for the two log lines.
func readWhen(st *regionNamesState) string {
	if !st.read {
		return "never (labels are codes until a read succeeds)"
	}
	return "at " + st.readAt.UTC().Format(time.RFC3339)
}

// RunRegionNames keeps the map: a try at start, then a due check every
// minute (no request unless due). watch is the record view's change watch,
// nil when the index is not armed (the backstop alone).
func (s *Server) RunRegionNames(ctx context.Context, watch *release.ChangeWatch) {
	var gens scopeGens
	if watch != nil {
		gens = watch
	}
	for {
		rctx, cancel := context.WithTimeout(ctx, instanceStoreTimeout)
		s.refreshRegionNames(rctx, gens, time.Now())
		cancel()
		select {
		case <-ctx.Done():
			return
		case <-time.After(regionNamesTick):
		}
	}
}

// LoadRegionNames is one refresh now, for callers outside this package that
// need the map before they serve (the CLI's end-to-end tests). It reads
// only when a read is due.
func (s *Server) LoadRegionNames(ctx context.Context) bool {
	return s.refreshRegionNames(ctx, nil, time.Now())
}
