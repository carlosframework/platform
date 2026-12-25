package edge

// Held requests during a planned handover, the edge's half (region HA spec
// §25.3 H1, §25.5, §25.15). While this box, draining, moves a host it holds
// to a successor, every request for that host is classified by one
// activator decision, MoveState, made in moveGate. moveGate is called from
// exactly two places, and an HA request reaches exactly one of them
// (ruling 2026-11-08, option A):
//
//   - routeHAIngress, just before frontForwardHAIngress, on the primary
//     route that metadata and alias authority chose;
//   - ServeHTTP, just before frontForwardHA, on the accepted route, after
//     the regional gate, HA ingress and alias authority.
//
// Both are before admission's later checks, the door scope, the import and
// plan gates, recording, the guards, the password gate, rate limits,
// compression, the cache, the held-stream branch and the activator. A login
// POST is classified by its front route, as frontForwardHA forwards it; the
// gate answers every login POST itself, so none reaches an app or begin.
//
// Every handover exit is written by handoverExit, one bounded, full-duplex,
// connection-closing response path (R3.3).

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/boxchoice"
	"github.com/carlosframework/platform/internal/registry"
)

// HandoverHeader is A's answer to a replayable first-attempt hop for a host
// it has moved: "not delivered, send it there". Value: FormatHandover. Only
// the platform sets it, only on an answer to a verified hop; an app's is
// removed at the tenant response boundary (stripPlatformAnswers). Task 3's first
// box honours it only on its first attempt (H3).
const HandoverHeader = "X-Carlos-Handover"

// ReplayableHeader marks a hop whose sender holds a whole copy of the body
// and may send it once more (H2). The first box sets it, and only on its
// first attempt: A reads its presence as "replayable first attempt". It is
// removed from every inbound request at the front door (ServeHTTP) once
// read, so no client can set it and no app ever sees it.
const ReplayableHeader = "X-Carlos-Replayable"

// FormatHandover is HandoverHeader's value: "holder=<ref>; gen=<n>", where
// gen is the lock generation the holder was confirmed at.
func FormatHandover(holder string, gen int64) string {
	return fmt.Sprintf("holder=%s; gen=%d", holder, gen)
}

// ParseHandover reads FormatHandover's value. ok is false for anything
// else, an empty holder included.
func ParseHandover(v string) (holder string, gen int64, ok bool) {
	parts := strings.Split(v, ";")
	if len(parts) != 2 {
		return "", 0, false
	}
	h, okH := strings.CutPrefix(strings.TrimSpace(parts[0]), "holder=")
	g, okG := strings.CutPrefix(strings.TrimSpace(parts[1]), "gen=")
	if !okH || !okG || h == "" || strings.ContainsAny(h, " \t,=") {
		return "", 0, false
	}
	n, err := strconv.ParseInt(g, 10, 64)
	if err != nil || n < 0 {
		return "", 0, false
	}
	return h, n, true
}

// MovePhase is MoveState's answer for one request.
type MovePhase uint8

const (
	// MoveNone: the host is not moving here. The request goes on as today.
	MoveNone MovePhase = iota
	// MoveLost: the host's lease is lost (the loss latch, F-A).
	MoveLost
	// MoveHolding: the request is held; call Wait.
	MoveHolding
	// MoveTaken: the host has moved to Holder, confirmed at lock Gen.
	MoveTaken
	// MoveRefused: today's answer at once: a hop that is not replayable, a
	// request that cannot be forwarded, a bound hit or a failed move.
	MoveRefused
)

// MoveAsk is what MoveState needs to know about the request.
type MoveAsk struct {
	// Hop: the request arrived as a verified hop.
	Hop bool
	// Replayable: a hop marked ReplayableHeader (its sender's first
	// attempt, with a whole copy of the body).
	Replayable bool
	// Forwardable: a client request this box may front-forward (not a door
	// call, a tunnel delivery or a regional name).
	Forwardable bool
}

// MoveDecision is MoveState's answer.
type MoveDecision struct {
	Phase  MovePhase
	Holder string
	Gen    int64
	// ForwardGen is the holder cache's token for a forward to Holder
	// (ForwardDecision.Gen).
	ForwardGen uint64
	// Done ends an admission ticket (MoveNone, for a host this box holds):
	// the request finished, was committed to a forward or was counted by
	// begin. nil when there is none. An implementation must make it
	// idempotent: a second call ends nothing.
	Done func()
	// Wait (MoveHolding only) waits until the host leaves holding or
	// releasing, the hold's bound passes, or ctx ends, and answers again;
	// never MoveHolding. It gives the hold's slot back.
	Wait func(ctx context.Context) MoveDecision
}

// HAMover is the activator's half of held requests. The edge finds it on its
// Activator with a type assertion; without it nothing is ever held.
type HAMover interface {
	// MoveState is memory-only: the loss latch first, then holding,
	// releasing, taken, or none.
	MoveState(rt registry.Route, ask MoveAsk) MoveDecision
	// ConfirmMoveHolder checks a taken host's lock, coalesced to at most
	// one read per host per 5 s, before a hop is answered from it. It
	// answers MoveTaken naming the current owner, or this box's placement
	// choice when the lock is a release marker, and MoveRefused otherwise.
	ConfirmMoveHolder(ctx context.Context, rt registry.Route, snapshot func() boxchoice.WakeSnapshot) MoveDecision
}

// moveDecisionHook is called once per moveGate decision, with the host.
// Tests count with it; nil in production.
var moveDecisionHook func(host string)

// movePauseHook is a test seam at the pause points: "none" right after
// MoveState returns none, "local" right after frontForwardHA chose to
// serve here. nil in production.
var movePauseHook func(point, host string)

type moveTicketKey struct{}

type moveTicket struct {
	once sync.Once
	done func()
}

func (t *moveTicket) end() { t.once.Do(t.done) }

// WithMoveTicket is r carrying the admission ticket done
// (MoveDecision.Done), as moveGate carries it: ReleaseMoveTicket ends it,
// once.
func WithMoveTicket(r *http.Request, done func()) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), moveTicketKey{}, &moveTicket{done: done}))
}

// ReleaseMoveTicket ends r's admission ticket, if it has one: the
// activator calls it once begin has counted the request in flight.
func ReleaseMoveTicket(r *http.Request) {
	if r == nil {
		return
	}
	if t, ok := r.Context().Value(moveTicketKey{}).(*moveTicket); ok {
		t.end()
	}
}

type replayableKey struct{}

// arrivedReplayable is whether r arrived as a verified hop marked
// ReplayableHeader (read at the front door, before the header is removed).
func arrivedReplayable(r *http.Request) bool {
	v, _ := r.Context().Value(replayableKey{}).(bool)
	return v
}

// moveSnapshot is the wake snapshot for rt, as frontForwardHA builds it.
func (e *Edge) moveSnapshot(rt registry.Route) func() boxchoice.WakeSnapshot {
	return func() boxchoice.WakeSnapshot {
		m := e.homes.Load()
		if m == nil {
			return boxchoice.WakeSnapshot{}
		}
		return m.wakeSnapshot(rt, time.Now())
	}
}

// moveGate is the front-door handover decision for rt, the request's
// primary route. It reports whether it answered; otherwise it returns the
// request to go on with (carrying its admission ticket, if any). local
// says whether this call site may serve the request here; when it may not,
// a ticket is ended at once. forwardable says whether a client request may
// be front-forwarded.
func (e *Edge) moveGate(w http.ResponseWriter, r *http.Request, host string, rt registry.Route, local, forwardable bool) (*http.Request, bool) {
	mv, ok := e.act.(HAMover)
	if !ok || !rt.HA {
		return r, false
	}
	if moveDecisionHook != nil {
		moveDecisionHook(rt.Host)
	}
	hop := hopVerified(r.Context())
	d := mv.MoveState(rt, MoveAsk{Hop: hop, Replayable: hop && arrivedReplayable(r), Forwardable: forwardable && !hop})
	if d.Phase == MoveHolding {
		d = d.Wait(r.Context())
	}
	switch d.Phase {
	case MoveNone:
		if d.Done != nil {
			if !local {
				d.Done()
			} else {
				r = WithMoveTicket(r, d.Done)
			}
		}
		if movePauseHook != nil {
			movePauseHook("none", rt.Host)
		}
		return r, false
	case MoveLost:
		handoverExit(w, r, HAUnavailableResponse)
	case MoveTaken:
		if hop {
			c := mv.ConfirmMoveHolder(r.Context(), rt, e.moveSnapshot(rt))
			if c.Phase != MoveTaken || c.Holder == "" {
				handoverExit(w, r, answerHolderUnreachable)
				return r, true
			}
			handoverExit(w, r, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set(HandoverHeader, FormatHandover(c.Holder, c.Gen))
				w.Header().Set(holderHeader, c.Holder)
				answerHolderUnreachable(w, r)
			})
			return r, true
		}
		// A client's request: the ordinary front forward to the confirmed
		// holder. Its first attempt; the holder runs the gate, accounting
		// and recording once, and the unread body streams as today. The
		// whole forward runs inside the bounded exit, so its relayed answer
		// and every failure (the hop's admission cap, an unreachable
		// holder, a holder out of view) end the same way.
		fw, ok := e.act.(HAForwarder)
		if !ok || d.Holder == "" {
			handoverExit(w, r, answerHolderUnreachable)
			return r, true
		}
		handoverExit(w, r, func(w http.ResponseWriter, r *http.Request) {
			res := e.forwardHAStreaming(w, r, host, rt, fw, ForwardDecision{Ref: d.Holder, Kind: Holder, Gen: d.ForwardGen})
			if res.Outcome == ForwardNotInView {
				answerHolderUnreachable(w, r)
			}
		})
	default:
		// MoveRefused, and anything unexpected: today's answer.
		handoverExit(w, r, answerHolderUnreachable)
	}
	return r, true
}

// exitLingerBound is how long a handover exit's connection lingers after
// the answer, reading what the sender is still writing (handoverExit).
const exitLingerBound = time.Second

// handoverExit is the one response path of every handover exit (R3.3): a
// release to the confirmed holder, a handover answer, a refusal, a cap, a
// timeout, a lost lease and a failed move. It enables full duplex before
// answer writes anything, so net/http never drains an unread body before
// the answer and a streaming upload can still be read while it is
// relayed; asks for the connection to close after it (HTTP/1); then
// flushes. The answer is on the wire before anything waits for a body.
//
// The connection then lingers, after the answer and never before it: the
// read deadline is put exitLingerBound ahead, and the handler returns.
// net/http then writes the response's final framing and flushes it, reads
// and discards what is left of the unread body (up to its own post-handler
// limit) until the body ends or the deadline passes, half-closes and waits
// when more is left than that limit, and only then closes. A sender still
// writing its body therefore reads the whole answer, the handover answer or
// today's 503 with Retry-After, instead of meeting the reset of a
// connection closed with its bytes unread (a lost answer, seen on loopback
// at 64 KiB). The linger is bounded in time and holds no handler: a slow
// or stalled body only delays the close.
//
// The one exception is decided by what happened, never by what the
// request claimed: a connection that answer actually hijacked (the proxy's
// 101 for an upgrade the holder accepted) is the upgraded stream and is
// left alone, and the exit's own Connection: close is withdrawn at that
// hijack. Every other answer to an upgrade request, a refusal or a failed
// forward among them, gets the full cleanup.
func handoverExit(w http.ResponseWriter, r *http.Request, answer func(http.ResponseWriter, *http.Request)) {
	rc := http.NewResponseController(w)
	_ = rc.EnableFullDuplex()
	x := &exitWriter{ResponseWriter: w}
	if r.ProtoMajor == 1 {
		w.Header().Set("Connection", "close")
		x.closeSet = true
	}
	answer(x, r)
	if x.hijacked {
		return
	}
	_ = rc.Flush()
	_ = rc.SetReadDeadline(time.Now().Add(exitLingerBound))
}

// exitWriter is handoverExit's view of the response: it records a
// successful hijack, and withdraws the exit's own Connection: close just
// before one. Flush and Unwrap pass through, so the proxy streams as it
// does on the bare writer.
type exitWriter struct {
	http.ResponseWriter
	closeSet, hijacked bool
}

func (x *exitWriter) Unwrap() http.ResponseWriter { return x.ResponseWriter }

func (x *exitWriter) FlushError() error { return http.NewResponseController(x.ResponseWriter).Flush() }

func (x *exitWriter) Flush() { _ = x.FlushError() }

func (x *exitWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if x.closeSet {
		x.Header().Del("Connection")
		x.closeSet = false
	}
	conn, brw, err := http.NewResponseController(x.ResponseWriter).Hijack()
	if err == nil {
		x.hijacked = true
	}
	return conn, brw, err
}
