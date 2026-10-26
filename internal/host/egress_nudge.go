package host

import (
	"context"
	"log"
	"time"

	"github.com/carlosframework/platform/internal/registry"
)

// egressNudgeLoop tells root about an egress allow change as soon as the
// registry holds it (#328): every edgesFileWatchInterval it reads the
// registry's SnapshotFingerprint and, when that moved, lists the rows and
// sends POST /egress?host= for each host whose egress_allow or
// policy_expires_at changed.
//
// It watches SnapshotFingerprint, not Fingerprint: the policy columns
// (egress_allow, policy_expires_at) are kept out of Fingerprint, so a grant
// or a revoke alone would never move it.
//
// This is promptness only. Root re-asserts every populated slice on its
// own 30 s loop and on every start path, so a nudge that fails, or an agent
// that crashes before sending one, delays a change and loses nothing. It
// reads the local registry and talks to root's socket: no store request.
func egressNudgeLoop(ctx context.Context, reg *registry.Registry, c interface {
	Egress(context.Context, string) error
}) {
	n := newEgressNudger(c)
	log.Printf("agent: egress nudge armed (%s after a registry change)", edgesFileWatchInterval)
	tick := time.NewTicker(edgesFileWatchInterval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			n.tick(ctx, reg)
		}
	}
}

// egressNudgeRegistry is what the loop's step reads; *registry.Registry
// satisfies it.
type egressNudgeRegistry interface {
	SnapshotFingerprint() (string, error)
	List() ([]registry.Route, error)
}

// egressNudger is the loop's state. One goroutine owns it.
type egressNudger struct {
	c interface {
		Egress(context.Context, string) error
	}
	logf func(format string, args ...any)

	// nudged is each host's policy columns as root last heard of them
	// (or, for a host first seen with no allow, as first seen). failing
	// holds the hosts whose last call failed: each is sent again on the
	// next pass, whatever its columns hold by then.
	nudged  map[string]egressNudgeKey
	failing map[string]bool
	fp      string
	haveFP  bool
	// Failure counts, throttled the way edgesFileLoop counts its own.
	regErrs, callErrs int
}

func newEgressNudger(c interface {
	Egress(context.Context, string) error
}) *egressNudger {
	return &egressNudger{c: c, logf: log.Printf, nudged: map[string]egressNudgeKey{}, failing: map[string]bool{}}
}

// tick is one beat of the loop: a pass when the snapshot fingerprint moved
// since the last listed one (the first read always counts).
func (n *egressNudger) tick(ctx context.Context, reg egressNudgeRegistry) {
	fp, err := reg.SnapshotFingerprint()
	if err != nil {
		n.regErr("registry poll", err)
		return
	}
	if n.haveFP && fp == n.fp {
		return
	}
	rows, err := reg.List()
	if err != nil {
		n.regErr("registry list", err)
		return
	}
	n.regErrs = 0
	// The fingerprint read before the list: a write between the two moves
	// it again, and the next tick lists once more.
	n.fp, n.haveFP = fp, true
	n.pass(ctx, rows)
}

// egressNudgeKey is what a nudge is keyed on: the allow, and its expiry,
// so a re-sign that re-opens a host root closed as expired lands at once.
type egressNudgeKey struct{ allow, expires string }

// pass sends POST /egress for each row whose egress_allow or
// policy_expires_at differs from what root last heard. A host first seen
// with an allow counts as changed; one first seen with none does not, and
// nor does an expiry change with no allow before or after (root's desired
// list is empty either way). A failed call is logged (throttled) and sent
// again on the next pass. Hosts no longer listed are forgotten.
func (n *egressNudger) pass(ctx context.Context, rows []registry.Route) {
	listed := make(map[string]bool, len(rows))
	failed := false
	for _, rt := range rows {
		if ctx.Err() != nil {
			return
		}
		if listed[rt.Host] {
			continue
		}
		listed[rt.Host] = true
		cur := egressNudgeKey{rt.EgressAllow, rt.PolicyExpiresAt}
		prev, known := n.nudged[rt.Host]
		switch {
		case n.failing[rt.Host]:
		case known && prev == cur:
			continue
		case cur.allow == "" && (!known || prev.allow == ""):
			n.nudged[rt.Host] = cur
			continue
		}
		if err := n.c.Egress(ctx, rt.Host); err != nil {
			failed = true
			n.failing[rt.Host] = true
			n.callErrs++
			if n.callErrs == 1 || n.callErrs%30 == 0 {
				n.logf("agent: egress nudge for %s failed (#%d): %v", rt.Host, n.callErrs, err)
			}
			continue
		}
		delete(n.failing, rt.Host)
		n.nudged[rt.Host] = cur
	}
	for h := range n.nudged {
		if !listed[h] {
			delete(n.nudged, h)
		}
	}
	for h := range n.failing {
		if !listed[h] {
			delete(n.failing, h)
		}
	}
	if !failed {
		n.callErrs = 0
	}
}

func (n *egressNudger) regErr(what string, err error) {
	n.regErrs++
	if n.regErrs == 1 || n.regErrs%300 == 0 {
		n.logf("agent: egress nudge %s error (#%d): %v", what, n.regErrs, err)
	}
}
