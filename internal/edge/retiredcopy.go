package edge

import (
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/tunnelclient"
)

// retiredCopyGrace is #511 R28's grace window. For this long after this
// box drops a replica set's row because its copy is retiring (the copies
// lowered, or the box removed as a member), a request for the host that
// still arrives over the fleet tunnel is refused unprocessed (RST_STREAM
// REFUSED_STREAM) instead of answered 404, and the hub serves it from a
// surviving copy whatever its method (R26). After it, the host gets the
// normal unknown-host answer.
//
// What actually stops the hub sending here is its replica prober, not
// this window: the first refusal ejects the copy (R26), and the box's
// probe for a host it no longer serves fails (replicaprobe.go,
// replica-probe-route), so the copy is out within replicaProbeInterval x
// replicaProbeFail (2 s) and never readmitted. The hub's own reload of
// the set is the backstop: its provision pass rewriting the row (a 2 s
// tick, a 5 s full-pass clamp and the pass's own length, 25 to 50 s
// measured on the flagship) and its 2 s registry poll. None of that is a
// proven bound, so the grace is a conservative 120 s, past two flagship
// passes; a longer grace costs nothing once the hub has dropped the copy.
const retiredCopyGrace = 120 * time.Second

// retiredCopies is the hosts whose replica copy this box retired within
// retiredCopyGrace, each with the time its grace ends. Only Reload writes
// it, from the map it replaces and the one it publishes (note); the
// request path reads it (retiring). The zero value is ready.
type retiredCopies struct {
	mu    sync.Mutex
	until map[string]time.Time
	// now is a test seam, set and read under mu; nil is time.Now.
	now func() time.Time
}

// clock is called with mu held.
func (c *retiredCopies) clock() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

// note records, before Reload publishes next, every name that prev served
// for a replica copy on this box (an instance row of a set with more than
// one copy, ManyCopies, as this box held it) whose row next no longer
// holds: the copy is retiring. Any name next serves leaves the set, so a
// copy raised again is served as usual, and a lapsed grace is dropped.
// It returns the names it added.
//
// The row this box held decides, never the request: a host this box never
// served as a copy, or served as a single copy, or a hub's forward row, is
// never recorded, and keeps today's answer.
func (c *retiredCopies) note(prev, next map[string]upstream) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.clock()
	for host, end := range c.until {
		if _, served := next[host]; served || !now.Before(end) {
			delete(c.until, host)
		}
	}
	var added []string
	for host, up := range prev {
		if _, served := next[host]; served {
			continue
		}
		// A catch-all key ("*.example.com") is never recorded: retiring
		// is asked with a request's exact host, and replica rows are exact
		// hosts (a set's row, and the hub's forward row, name one host).
		if strings.HasPrefix(host, "*") {
			continue
		}
		// The copy itself retired: its own host is gone too. A name
		// dropped while the copy's row stays (an alias detached) is not a
		// retiring copy.
		if _, stays := next[up.route.Host]; stays {
			continue
		}
		if up.route.Kind != "instance" || !ManyCopies(up.route) {
			continue
		}
		if c.until == nil {
			c.until = make(map[string]time.Time)
		}
		c.until[host] = now.Add(retiredCopyGrace)
		added = append(added, host)
	}
	return added
}

// retiring reports whether host's copy retired on this box within the
// grace.
func (c *retiredCopies) retiring(host string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.clock()
	end, ok := c.until[host]
	return ok && now.Before(end)
}

// noteRetiredCopies is Reload's call, right before it publishes next.
func (e *Edge) noteRetiredCopies(prev, next map[string]upstream) {
	for _, host := range e.retired.note(prev, next) {
		log.Printf("edge: %s: this box's replica copy retired; its tunnel requests are refused for %s so the hub serves them from another copy", host, retiredCopyGrace)
	}
}

// refuseRetiredCopy is #511 R28's refusal, for a request whose host this
// box's route table no longer holds. When the host's replica copy retired
// here within the grace, r's fleet tunnel stream is refused unprocessed
// (tunnelclient.Refuse: REFUSED_STREAM, nothing written) and it answers
// true; the caller writes nothing and returns. It answers false, and the
// caller answers the unknown host as before, for any other host, for a
// client that has gone, off a fleet tunnel stream, or once the grace ends.
// No app, activator or proxy has seen the request: the host has no entry.
func (e *Edge) refuseRetiredCopy(r *http.Request, host string) bool {
	if r.Context().Err() != nil || !e.retired.retiring(host) {
		return false
	}
	if !tunnelclient.Refuse(r) {
		return false
	}
	e.logThrottled("retired-copy "+host, fmt.Sprintf("refused a tunnel request for %s: this box's replica copy retired", host))
	return true
}
