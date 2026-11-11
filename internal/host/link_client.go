package host

// The home agent's link loop (linked deployments spec §6.2 home shapes,
// Paul's ruling 3 on the slice 1 plan): a second, registry-driven tunnel
// loop beside the fleet one (tunnelLoop), started and stopped as the home
// link comes and goes.
//
// One box per link. The first home box whose agent sees an unclaimed link
// claims it (registry.ClaimHomeLink, one conditional update), and only the
// claiming box dials. A box that is itself a fleet box of another hub
// (tunnelEnvComplete) never claims and never dials.
//
// The loop follows the registry. It reads the link and the published set
// when it starts, after every edge reload (Edge.OnReload; the edge reloads
// when the registry's fingerprint moves, which covers the link's token,
// claim and conn_gen and the published set), and, while a tunnel runs, on
// its own watch every linkWatchInterval (2 s, the registry watch's poll),
// whatever the reloads do. It runs one tunnelclient.Loop with the link's
// channel name, token and tunnel URL, serving linkHandler, and cancels it
// on unlink, on rotation (a new token), on a new tunnel URL or link, and
// on loss of the claim.
//
// Why its own watch. A reload is the edge's whole route-map publication,
// and it can keep failing for reasons that have nothing to do with the
// link (another table unreadable, a refused row). Revocation must not wait
// on it: an unpublish or an unlink the console committed ends the open
// streams within the watch bound even while every reload fails. The watch
// reads only the home registry (HomeLink, which carries conn_gen, and the
// published set), never the object store.
//
// Connection replacement. Nothing tracks the streams of each published app.
// Every unpublish and every retarget bumps the link's conn_gen in the same
// transaction (registry.DeleteHomeLinkApp, PutHomeLinkApp); when the loop
// sees conn_gen move (or a name it was serving gone or retargeted), it
// cancels the running tunnelclient.Loop, which closes the connection and
// with it every in-flight request and stream (WebSockets, event streams,
// long downloads), and starts a new one. Other published apps are back
// within about a second. An unpublished app's open streams therefore end
// within one watch interval (2 s) plus the cancel, reloads or not; its new
// requests are refused from the next one, by linkHandler's per-request
// read.

import (
	"context"
	"log"
	"maps"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/tunnelclient"
)

// linkRetry is how soon a pass that could not read or claim the link runs
// again without waiting for a reload, when no tunnel runs.
const linkRetry = 5 * time.Second

// linkWatchInterval is the loop's own registry watch while a tunnel runs:
// the bound within which a committed revocation ends the open streams,
// independent of the edge's reloads.
const linkWatchInterval = 2 * time.Second

// linkEdge is what the loop needs of the edge: reload notices and the
// pinned pipeline.
type linkEdge interface {
	OnReload(fn func())
	ServeLinked(w http.ResponseWriter, r *http.Request, want edge.LinkedTarget)
}

// linkLoopDeps is runLinkLoop's wiring. getenv decides whether this is a
// fleet box; onPass, when set, runs after every pass (tests); watch, when
// non-zero, replaces linkWatchInterval (tests).
type linkLoopDeps struct {
	edge   linkEdge
	reg    linkRegistry
	label  string
	getenv func(string) string
	onPass func()
	logf   func(format string, args ...any)
	watch  time.Duration
}

// linkLoop runs the link loop for the life of the agent. label is the box
// label it claims the link under (linkBoxLabel).
func linkLoop(e *edge.Edge, reg linkRegistry, label string) {
	runLinkLoop(context.Background(), linkLoopDeps{edge: e, reg: reg, label: label, getenv: os.Getenv})
}

// linkRun is one running tunnelclient.Loop and what it was started for.
type linkRun struct {
	id, token, url string
	gen            uint64
	apps           map[string]registry.HomeLinkApp
	cancel         context.CancelFunc
	done           chan struct{}
}

// runLinkLoop is linkLoop until ctx ends; it stops its tunnel before it
// returns.
func runLinkLoop(ctx context.Context, d linkLoopDeps) {
	if d.logf == nil {
		d.logf = log.Printf
	}
	if d.watch <= 0 {
		d.watch = linkWatchInterval
	}
	kick := make(chan struct{}, 1)
	d.edge.OnReload(func() {
		select {
		case kick <- struct{}{}:
		default:
		}
	})
	l := &linkLoopState{d: d, ctx: ctx}
	defer func() {
		if c := l.stop("the agent is stopping", linkStopIdle); c != nil {
			select {
			case <-c.done:
			case <-time.After(tunnelclient.HandshakeTimeout + time.Second):
			}
		}
	}()
	for {
		retry := l.pass()
		if d.onPass != nil {
			d.onPass()
		}
		// The next pass comes with the next reload, or sooner: on the
		// watch while a tunnel runs (a revocation must not wait on a
		// reload that may keep failing), after linkRetry when a read or a
		// claim failed. cur is written only on this goroutine.
		var again <-chan time.Time
		var timer *time.Timer
		switch {
		case l.cur != nil:
			timer = time.NewTimer(d.watch)
		case retry:
			timer = time.NewTimer(linkRetry)
		}
		if timer != nil {
			again = timer.C
		}
		select {
		case <-ctx.Done():
		case <-kick:
		case <-again:
		}
		if timer != nil {
			timer.Stop()
		}
		if ctx.Err() != nil {
			return
		}
	}
}

type linkLoopState struct {
	d   linkLoopDeps
	ctx context.Context
	// mu orders a run's state reports against the loop replacing or
	// stopping that run (reportState, stop, start). cur is written only by
	// the loop's goroutine, always under mu.
	mu  sync.Mutex
	cur *linkRun
}

// What stop records as the link's state.
type linkStopKind int

const (
	// linkStopReplace: a new run follows at once (or as soon as the
	// published set reads again): "reconnecting".
	linkStopReplace linkStopKind = iota
	// linkStopIdle: no run follows on this box (unlinked, a fleet box, the
	// agent stopping): "".
	linkStopIdle
	// linkStopLost: another box holds the link and owns its state: nothing.
	linkStopLost
)

// pass brings the running tunnel in line with the registry. It reports
// whether to run again soon without a reload (a read or claim failed); a
// running tunnel is checked again on the watch in any case.
func (l *linkLoopState) pass() (retry bool) {
	d := l.d
	if tunnelEnvComplete(d.getenv) {
		// A fleet box of another hub: never claims, never dials.
		l.stop("this box is a fleet box", linkStopIdle)
		return false
	}
	link, err := d.reg.HomeLink()
	if err != nil {
		d.logf("agent: link: reading the link: %v", err)
		return true
	}
	if link == nil {
		l.stop("the deployment is not linked", linkStopIdle)
		return false
	}
	// What the link row alone says is obsolete is closed before anything
	// else is attempted (a claim, a re-read, the published set): a
	// revocation must not wait on them.
	l.dropObsolete(link)
	if link.BoxLabel == "" {
		if _, err := d.reg.ClaimHomeLink(d.label); err != nil {
			d.logf("agent: link %s: claiming as box %s: %v", link.ID, d.label, err)
			return true
		}
		// Whoever won, the row now says.
		if link, err = d.reg.HomeLink(); err != nil {
			d.logf("agent: link: reading the link: %v", err)
			return true
		}
		if link == nil {
			l.stop("the deployment is not linked", linkStopIdle)
			return false
		}
		l.dropObsolete(link)
		if link.BoxLabel == d.label {
			d.logf("agent: link %s: claimed as box %s", link.ID, d.label)
		}
	}
	if link.BoxLabel != d.label {
		l.stop("box "+link.BoxLabel+" holds the link", linkStopLost)
		return false
	}
	apps, err := d.reg.HomeLinkApps()
	if err != nil {
		d.logf("agent: link %s: reading the published set: %v", link.ID, err)
		return true
	}
	set := make(map[string]registry.HomeLinkApp, len(apps))
	for _, a := range apps {
		set[a.Name] = a
	}
	if c := l.cur; c != nil {
		if !linkSetNarrowed(c.apps, set) {
			// New names need nothing: the handler reads the set per request.
			c.apps = set
			return false
		}
		// conn_gen is bumped with every unpublish and retarget, so this is
		// the same fact read from the set itself.
		l.stop("an app was unpublished or retargeted", linkStopReplace)
	}
	l.start(link, set)
	return false
}

// dropObsolete stops the running tunnel when link, as just read, is not the
// link it was started for: another link ID, a rotated token, another
// tunnel URL, or a moved conn_gen (an unpublish or retarget). It records
// "reconnecting" only when this box holds link; otherwise the state is not
// this box's to write.
func (l *linkLoopState) dropObsolete(link *registry.HomeLink) {
	c := l.cur
	if c == nil {
		return
	}
	kind := linkStopLost
	if link.BoxLabel == l.d.label {
		kind = linkStopReplace
	}
	switch {
	case c.id != link.ID:
		l.stop("the link was replaced", kind)
	case c.token != link.Token:
		l.stop("the link's key was rotated", kind)
	case c.url != link.TunnelURL:
		l.stop("the link's tunnel address changed", kind)
	case c.gen != link.ConnGen:
		l.stop("an app was unpublished or retargeted", kind)
	}
}

// linkSetNarrowed reports whether a name in was is gone from now or names
// another home app, account or host there.
func linkSetNarrowed(was, now map[string]registry.HomeLinkApp) bool {
	for name, a := range was {
		if b, ok := now[name]; !ok || a != b {
			return true
		}
	}
	return false
}

func (l *linkLoopState) start(link *registry.HomeLink, set map[string]registry.HomeLinkApp) {
	d := l.d
	ctx, cancel := context.WithCancel(l.ctx)
	run := &linkRun{id: link.ID, token: link.Token, url: link.TunnelURL, gen: link.ConnGen,
		apps: maps.Clone(set), cancel: cancel, done: make(chan struct{})}
	name := registry.LinkChannelName(link.ID)
	d.logf("agent: link %s: dialing %s as box %s (%d app(s) published)", link.ID, link.TunnelURL, d.label, len(set))
	l.mu.Lock()
	l.cur = run
	l.mu.Unlock()
	go func() {
		defer close(run.done)
		tunnelclient.Loop(ctx, tunnelclient.Config{
			URL:     link.TunnelURL,
			Name:    name,
			Token:   link.Token,
			Handler: linkHandler{reg: d.reg, linkID: link.ID, serve: d.edge.ServeLinked},
			// Only the run the loop holds reports (reportState): a replaced
			// or stopped one must not write over its successor's state, or
			// another box's.
			OnState: func(s string) { l.reportState(run, s) },
			Logf:    func(format string, args ...any) { d.logf("agent: link: "+format, args...) },
		})
	}()
}

// reportState records s as the link's state if run is still the loop's
// current run. It holds mu across the write, so a stop or a replacement
// either comes before it (and the report is dropped) or after it (and its
// own state is written last).
func (l *linkLoopState) reportState(run *linkRun, s string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.cur != run {
		return
	}
	if err := l.d.reg.SetHomeLinkState(s); err != nil {
		l.d.logf("agent: link %s: recording state %s: %v", run.id, s, err)
	}
}

// stop cancels the running tunnel, if any, then records the state kind
// says, and returns the stopped run (nil when none ran). Cancelling closes
// the run's connection and every stream on it, and comes first, before
// the lock or the registry: a revocation never waits on a state write
// (which may sit behind another SQLite writer). The caller waits on the
// run's done only when it must (the agent stopping): a replacement starts
// at once.
func (l *linkLoopState) stop(why string, kind linkStopKind) *linkRun {
	// cur is written only on this goroutine, so it is read here unlocked.
	c := l.cur
	if c == nil {
		return nil
	}
	c.cancel()
	l.d.logf("agent: link %s: closing the connection: %s", c.id, why)
	// The bookkeeping, serialized with the run's own reports: once cur is
	// cleared under mu, a late report from c is dropped, and this write is
	// the last one c's run makes.
	l.mu.Lock()
	defer l.mu.Unlock()
	l.cur = nil
	var state string
	switch kind {
	case linkStopReplace:
		state = registry.HomeLinkReconnecting
	case linkStopIdle:
		state = ""
	case linkStopLost:
		return c
	}
	if err := l.d.reg.SetHomeLinkState(state); err != nil {
		l.d.logf("agent: link %s: recording state %q: %v", c.id, state, err)
	}
	return c
}

// linkBoxLabel is the label this box claims a link under: the agent's box
// label when it has one (a group reference, a fleet identity, or the label
// derived from the machine ID, which every other box-scoped record here is
// published under), else the hostname.
func linkBoxLabel(getenv func(string) string, machineID string, hostname func() (string, error)) string {
	if machineID == "" && !groupReferenced(getenv) {
		if _, err := resolveFleetIdentity(getenv); err != nil {
			if h, err := hostname(); err == nil && h != "" {
				return h
			}
		}
	}
	return metricsBoxLabel(getenv, machineID)
}
