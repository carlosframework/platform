package instancectl

import (
	"fmt"
	"sync"
	"time"
)

// edgePeer decides whether a connecting peer is the edge's main process
// (design §5.4): uid carlos AND the MainPID systemd reports for
// carlos-edge.service. It is productionPeerOK's decision, apart from the
// socket and from systemctl, so it can be tested on any platform.
//
// mainPID asks systemd. Its answer, a pid or a failure, is cached for
// edgePIDCache: while the edge has no MainPID (a restart window) every
// refused connect would otherwise re-exec systemctl, and the accept loop
// waits on each check.
//
// A cached answer can predate an agent restart (#433): the old agent's
// last calls cache its pid, and the new agent's first call, the startup
// sweep, arrives within the second and was refused against it. So a peer
// the cache refuses is checked once more against a fresh read before it is
// refused, and accepted only if systemd names it now. That widens nothing:
// the peer must still be the main pid systemd reports. Forced reads are
// at most one per edgePIDForceEvery, so a refused peer connecting in a
// loop cannot make every connect exec systemctl.
type edgePeer struct {
	carlosUID int
	mainPID   func() (int, error)
	now       func() time.Time

	mu      sync.Mutex
	pid     int
	lastErr error
	at      time.Time
	forced  time.Time // the last forced read
}

// edgePIDCache is how long one systemd answer is reused.
const edgePIDCache = time.Second

// edgePIDForceEvery is the least time between two forced reads.
const edgePIDForceEvery = 100 * time.Millisecond

// cached is the edge's main pid, from the cache while it is fresh; read is
// whether systemd was asked for it.
func (p *edgePeer) cached() (pid int, read bool, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.now().Sub(p.at) < edgePIDCache {
		if p.pid > 0 {
			return p.pid, false, nil
		}
		if p.lastErr != nil {
			return 0, false, p.lastErr
		}
	}
	pid, err = p.readLocked()
	return pid, true, err
}

// fresh asks systemd again, past the cache, unless a forced read ran less
// than edgePIDForceEvery ago; then it is the cached answer. read is
// whether systemd was asked.
func (p *edgePeer) fresh() (pid int, read bool, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.now()
	if !p.forced.IsZero() && now.Sub(p.forced) < edgePIDForceEvery {
		return p.pid, false, p.lastErr
	}
	p.forced = now
	pid, err = p.readLocked()
	return pid, true, err
}

// readLocked asks systemd and caches the answer. p.mu is held.
func (p *edgePeer) readLocked() (int, error) {
	pid, err := p.mainPID()
	if err == nil && pid <= 0 {
		err = fmt.Errorf("carlos-edge.service has no MainPID")
	}
	if err != nil {
		p.pid, p.lastErr, p.at = 0, err, p.now()
		return 0, err
	}
	p.pid, p.lastErr, p.at = pid, nil, p.now()
	return pid, nil
}

// check accepts the peer only when uid is carlos and pid is the edge's
// main pid.
func (p *edgePeer) check(uid uint32, pid int32) error {
	if int(uid) != p.carlosUID {
		return fmt.Errorf("peer uid %d is not carlos", uid)
	}
	main, read, err := p.cached()
	if err == nil && int(pid) == main {
		return nil
	}
	// A cached answer refuses: ask systemd now (#433), once. An answer
	// cached() has just read is already fresh.
	if !read {
		if fmain, asked, ferr := p.fresh(); asked {
			main, err = fmain, ferr
		}
	}
	if err != nil {
		return err
	}
	if int(pid) != main {
		return fmt.Errorf("peer pid %d is not the edge's main pid %d", pid, main)
	}
	return nil
}
