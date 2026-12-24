package offlinerun

import (
	"context"
	"encoding/json"
	"fmt"
)

// The console's offline doors over HTTP, as `carlos move offline run`
// reaches them, and the one classifier of what a status read's answer
// means. Nothing in this file waits, retries or prints: a call here is
// exactly one request (TestDoorsAreSingleShot). Every wait, every retry
// and every Ctrl-C belongs to the Runner's loop, so a request sent again
// has been decided again from a fresh view and has passed the dispatch
// gate again.

// Exchange is one HTTP exchange with the console.
type Exchange struct {
	// Status is the answer's status, 0 when none arrived (a network
	// error, or the context ended).
	Status int
	// Body is the answer's body, when all of it was read.
	Body []byte
	// Cut: an answer arrived and its body was cut short on the way.
	Cut bool
}

// Transport makes one request to the offline door (tail "") or a door
// under it ("/seal", "/nudge") and reads its answer. An implementation
// sends exactly one request a call: it never follows a redirect, never
// sends again, never waits. body is nil for a read.
type Transport interface {
	Do(ctx context.Context, method, tail string, body any) Exchange
}

// StatusClass is what a status read's answer means for the run.
type StatusClass int

const (
	// StatusAnswered: a 200 whose body is a status view.
	StatusAnswered StatusClass = iota
	// StatusPasses: asking again may answer.
	StatusPasses
	// StatusLimited: the rate limit answered (a 429). It passes; the run
	// asks again after its back-off.
	StatusLimited
	// StatusRefused: asking again will not answer.
	StatusRefused
)

// ClassifyStatus is the one classifier of a status read's answer, for the
// first read and every later one. Invariant (Astra branch review round 2,
// R2-3; round 3, P2 2): a status failure that won't pass stops run, and
// this function alone says which those are.
//
// What may pass: no answer at all, a 5xx, the rate limit's 429, and a 200
// whose body was cut short on the way. A 200 whose whole body decodes as a
// status view is the answer. Everything else is refused for good: every
// redirect (a console that moved, a proxy sending to /login), every other
// 4xx whether or not its body read, any other 2xx, and a 200 that is not a
// status view (not JSON, JSON whose fields are not a view's, or JSON that
// names no state: every offline view names one, "none" included).
//
// also, when not nil, is a second target the same body must decode into:
// the caller's fuller reading of the view (the CLI's lines need more of it
// than Decide does). A body that does not is not a status view either.
func ClassifyStatus(x Exchange, also any) (StatusClass, View) {
	switch {
	case x.Status == 0:
		return StatusPasses, View{}
	case x.Status == 429:
		return StatusLimited, View{}
	case x.Status >= 500 && x.Status <= 599:
		return StatusPasses, View{}
	case x.Status == 200 && x.Cut:
		return StatusPasses, View{}
	case x.Status == 200:
		var v View
		if json.Unmarshal(x.Body, &v) != nil || v.State == "" {
			break
		}
		if also != nil && json.Unmarshal(x.Body, also) != nil {
			break
		}
		return StatusAnswered, v
	}
	return StatusRefused, View{}
}

// HTTPDoors are Doors over a Transport: the production doors of `carlos
// move offline run`, and the ones the two-box simulation drives.
type HTTPDoors struct {
	Wire Transport
	// Region is the region a stage or start names (--to), until a view of
	// the bound move names its own.
	Region string
	// Interrupts are the run's Ctrl-Cs: one ends a status read on the
	// wire (the Runner then takes it). A POST is never sent on a context
	// a Ctrl-C ends, so one never makes a write's outcome unknown.
	Interrupts *Interrupts
	// Also, when set, makes the second target each status body must
	// decode into (ClassifyStatus's also); Viewed is handed each view that
	// answered, with it.
	Also   func() any
	Viewed func(v View, also any)

	// ServedAgo, when set, is how long ago the run first saw the app
	// answer after the move opened (Runner.ServedAgo), false when it has
	// not: what a finish tells the console, asked as each one is sent.
	ServedAgo servedAgo

	last View // the latest view that answered
}

// Status is one status read: one GET, classified by ClassifyStatus. The
// error says which class did not answer: ErrStatusRefused, ErrStatusLimited
// or (anything else that may pass) ErrNoStatus; ErrInterrupted when a
// Ctrl-C ended the read before any answer.
func (d *HTTPDoors) Status(ctx context.Context) (View, error) {
	rctx, release := d.Interrupts.Bind(ctx)
	x := d.Wire.Do(rctx, "GET", "", nil)
	interrupted := x.Status == 0 && rctx.Err() != nil && ctx.Err() == nil
	release()
	if interrupted {
		return View{}, fmt.Errorf("%w", ErrInterrupted)
	}
	var also any
	if d.Also != nil {
		also = d.Also()
	}
	class, v := ClassifyStatus(x, also)
	switch class {
	case StatusRefused:
		return View{}, fmt.Errorf("%w: %d", ErrStatusRefused, x.Status)
	case StatusLimited:
		return View{}, fmt.Errorf("%w: %d", ErrStatusLimited, x.Status)
	case StatusPasses:
		return View{}, fmt.Errorf("%w: %d", ErrNoStatus, x.Status)
	}
	d.last = v
	if d.Viewed != nil {
		d.Viewed(v, also)
	}
	return v, nil
}

// body is a door's request: the move's id once bound, and the region for
// stage and start (the bound move's own, once a view of it named one). The
// first stage, sent before anything is bound, is create-only ("new"): the
// door refuses it if the host already has a move, rather than restaging
// someone else's (Astra branch round 1, finding 1). A finish says how long ago
// the app first answered, once it has.
func (d *HTTPDoors) body(verb, id string) map[string]any {
	b := map[string]any{}
	if id != "" {
		b["id"] = id
	}
	if verb == VerbStage && id == "" {
		b["new"] = true
	}
	if verb == VerbStage || verb == VerbStart {
		region := d.Region
		if v := d.last; id != "" && v.ID == id && v.To != "" {
			region = v.To
		}
		b["region"] = region
	}
	if verb == VerbFinish && d.ServedAgo != nil {
		if ago, ok := d.ServedAgo(); ok {
			b["served_ago_ms"] = ago.Milliseconds()
		}
	}
	return b
}

// Post is one POST of a door. It is sent once, whatever answers: a rate
// limit's 429 comes back as Answer.Limited, and the Runner's loop, not
// this, decides what is sent next (Astra branch review round 3, P1).
func (d *HTTPDoors) Post(ctx context.Context, verb, id string) Answer {
	tail := "/" + verb
	if verb == VerbStart {
		tail = "" // start is the offline door itself
	}
	b := d.body(verb, id)
	return answerOf(d.Wire.Do(ctx, "POST", tail, b), b["new"] == true)
}

// Nudge is one POST of the nudge door, sent once as Post is.
func (d *HTTPDoors) Nudge(ctx context.Context, id string) Answer {
	return answerOf(d.Wire.Do(ctx, "POST", "/nudge", d.body("nudge", id)), false)
}

// answerOf reads a POST's answer. The rate limit's 429 comes before any
// door, so nothing was written (Limited). A 2xx whose body is a view (it
// names a state) is accepted; a 4xx is a refusal (the doors write nothing
// before they answer one); anything else (no answer, a redirect, a body cut
// short or not a view, a 5xx) says nothing about the write, and the next
// status read decides. A create-only stage's answer names the move only
// when it says this request created it ("new"), so the run is never bound
// to a move it did not make.
func answerOf(x Exchange, createOnly bool) Answer {
	switch {
	case x.Status == 429:
		return Answer{Limited: true}
	case x.Status == 0 || x.Cut:
		return Answer{}
	case x.Status >= 200 && x.Status <= 299:
		var v struct {
			View
			New bool `json:"new"`
		}
		if json.Unmarshal(x.Body, &v) != nil || v.State == "" {
			return Answer{}
		}
		if createOnly && !v.New {
			return Answer{Accepted: true}
		}
		return Answer{Accepted: true, ID: v.ID}
	case x.Status >= 400 && x.Status <= 499:
		return Answer{Refused: true}
	}
	return Answer{}
}
