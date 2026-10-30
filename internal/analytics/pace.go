package analytics

import "time"

// The pace check: a crawler whose user agent looks like a browser's still
// reads pages faster than a person does (paulca.com, 2026-10-28: one visitor
// walked /posts/1.html to /posts/40.html, each counted as a page view). Per
// box and per app, the meter counts each visitor's page views in a window of
// paceWindow; from the paceLimit-th view on, that visitor's views are counted
// as a bot (BotByPace) until paceHold after their last view. The first
// paceLimit-1 views still count as page views: the check cannot know a
// reader is a crawler before it has read too fast.
//
// A visitor is the day's visitor hash (VisitorHash): salted, never stored,
// held only in this map. With no salt (DaySalt failing) there is no hash
// and no check. The map holds at most paceMaxVisitors entries; past that,
// entries idle for paceHold are dropped, and if it is still full a new
// visitor goes unchecked rather than growing it. Drain prunes it too.
const (
	paceWindow      = time.Minute
	paceLimit       = 20
	paceHold        = 30 * time.Minute
	paceMaxVisitors = 50_000
)

type paceKey struct {
	app     AppKey
	visitor uint64
}

type paceState struct {
	start   time.Time // the current window's first view
	n       int       // views in the current window
	last    time.Time // the latest view
	flagged bool      // read too fast; held until last+paceHold
}

// tooFast records one page view by visitor at when and reports whether the
// view, and so the visitor, is now counted as a crawler. Called with m.mu
// held.
func (m *Meter) tooFast(app AppKey, visitor uint64, when time.Time) bool {
	if m.paces == nil {
		m.paces = map[paceKey]*paceState{}
	}
	k := paceKey{app, visitor}
	p := m.paces[k]
	if p == nil {
		if len(m.paces) >= paceMaxVisitors {
			m.prunePaces(when)
			if len(m.paces) >= paceMaxVisitors {
				return false
			}
		}
		p = &paceState{start: when}
		m.paces[k] = p
	}
	if p.flagged && when.After(p.last) && when.Sub(p.last) > paceHold {
		p.flagged = false
	}
	if when.Sub(p.start) >= paceWindow || when.Before(p.start) {
		p.start, p.n = when, 0
	}
	p.n++
	// The hold runs from the latest view, so a request stamped earlier
	// (another box's clock, a slow writer) cannot shorten it.
	if when.After(p.last) {
		p.last = when
	}
	if p.n >= paceLimit {
		p.flagged = true
	}
	return p.flagged
}

// prunePaces drops visitors idle for longer than paceHold at now. Called
// with m.mu held.
func (m *Meter) prunePaces(now time.Time) {
	for k, p := range m.paces {
		if now.Sub(p.last) > paceHold {
			delete(m.paces, k)
		}
	}
}
