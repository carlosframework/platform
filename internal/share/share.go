// Package share is the member's half of a public share (spec
// docs/superpowers/specs/2026-11-28-public-share-design.md, #1464):
// `carlos share <port>` dials the hub with the share's credential, publishes
// its one name once the channel is up, and passes every request the channel
// carries to one local address. The root package's CLI and the console's
// integrated test drive the same Run, through the Console interface.
//
// It is a leaf: the standard library and internal/tunnelclient only, so the
// console and edge packages' tests can import it.
package share

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/tunnelclient"
)

// The approved copy this package prints (docs/superpowers/plans/2026-11-28-public-share-copy.md).
const (
	// SH-C11: a request reached a target that did not answer.
	CopySHC11 = "Nothing answered on {target}. Is your server running?"
)

// ErrTarget is ParseTarget's refusal; the CLI prints SH-C9 for it.
var ErrTarget = errors.New("share: not a local port or socket")

// Target is the one local address a share passes requests to.
type Target struct {
	Network string // "tcp" or "unix"
	Address string // host:port on loopback, or a socket path
}

// String is the target as the member named it, normalised.
func (t Target) String() string { return t.Address }

// ParseTarget reads `carlos share`'s argument: a port (127.0.0.1:<port>),
// localhost:<port>, 127.0.0.1:<port>, [::1]:<port>, or a path containing
// "/" (a Unix socket). Anything else is ErrTarget: a share cannot point the
// public at another machine on the member's network (spec §4.2).
func ParseTarget(arg string) (Target, error) {
	arg = strings.TrimSpace(arg)
	if strings.Contains(arg, "/") {
		return Target{Network: "unix", Address: arg}, nil
	}
	host, port := "127.0.0.1", arg
	if strings.Contains(arg, ":") {
		h, p, err := net.SplitHostPort(arg)
		if err != nil {
			return Target{}, ErrTarget
		}
		switch h {
		case "localhost", "127.0.0.1":
			host = "127.0.0.1"
		case "::1":
			host = "::1"
		default:
			return Target{}, ErrTarget
		}
		port = p
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 || strconv.Itoa(n) != port {
		return Target{}, ErrTarget
	}
	return Target{Network: "tcp", Address: net.JoinHostPort(host, port)}, nil
}

// downEvery bounds how often Handler reports a target that did not answer.
const downEvery = time.Minute

// Handler serves a share's channel: a request reaches t only when it
// carries exactly one Carlos-Link-App naming name, which the hub sets and
// strips from every client request (spec §4.2 step 5). Anything else is a
// 404 that never touches t. The header is removed before t sees the
// request; the Host and the forwarded headers the hub set are kept, and
// upgrades are carried (tunnelclient.Loop applies Mark's upgrade shim).
// logf, when not nil, gets SH-C11 at most once a minute while t refuses.
func Handler(name string, t Target, logf func(string, ...any)) http.Handler {
	var mu sync.Mutex
	var lastDown time.Time
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	proxy := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL.Scheme = "http"
			pr.Out.URL.Host = t.Address
			if t.Network == "unix" {
				pr.Out.URL.Host = "share.local"
			}
			pr.Out.Host = pr.In.Host
			for _, h := range []string{"X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto"} {
				if v := pr.In.Header.Values(h); len(v) > 0 {
					pr.Out.Header[h] = append([]string(nil), v...)
				}
			}
			pr.Out.Header.Del(tunnelclient.LinkAppHeader)
			// The hub's cache mark is for a receiving edge; a share has none.
			pr.Out.Header.Del(tunnelclient.CacheBypassHeader)
		},
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return dialer.DialContext(ctx, t.Network, t.Address)
			},
			ResponseHeaderTimeout: 0,
			IdleConnTimeout:       90 * time.Second,
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			mu.Lock()
			report := time.Since(lastDown) >= downEvery
			if report {
				lastDown = time.Now()
			}
			mu.Unlock()
			if report && logf != nil {
				logf("%s", strings.ReplaceAll(CopySHC11, "{target}", t.String()))
			}
			w.WriteHeader(http.StatusBadGateway)
		},
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if v := r.Header.Values(tunnelclient.LinkAppHeader); len(v) != 1 || v[0] != name {
			http.NotFound(w, r)
			return
		}
		proxy.ServeHTTP(w, r)
	})
}

// Grant is what the console's share door answers (spec §4.1).
type Grant struct {
	LinkID    string    `json:"link_id"`
	Token     string    `json:"token"`
	Name      string    `json:"name"`
	Channel   string    `json:"channel"`
	TunnelURL string    `json:"tunnel_url"`
	ExpiresAt time.Time `json:"expires_at"`
}

// ErrStopped is a Console call's answer when the console no longer accepts
// the share's credential (a 401): it was ended elsewhere.
var ErrStopped = errors.New("share: stopped elsewhere")

// StopResult is how the console answered the share's own stop.
type StopResult int

const (
	StopConfirmed   StopResult = iota // 204, or 202: revoked on the console
	StopElsewhere                     // 401: already ended
	StopUnconfirmed                   // anything else, or no answer
)

// Console is the share's view of the console: the share door, then the
// link doors with the share's credential.
type Console interface {
	MintShare(ctx context.Context, name string) (Grant, error)
	PublishShare(ctx context.Context, g Grant) (url string, err error)
	ShareLive(ctx context.Context, g Grant) error // ErrStopped on a 401
	StopShare(ctx context.Context, g Grant) StopResult
}

// Outcome is how Run ended.
type Outcome int

const (
	EndedHere      Outcome = iota // Ctrl-C or the caller's context; Result says what the console said
	EndedElsewhere                // a status check got ErrStopped
	NeverConnected                // no connection within the dial window; the share was stopped
)

// Events are Run's reports, for the CLI to print. Each may be nil.
type Events struct {
	Ready        func(url string, g Grant) // published and serving
	Reconnecting func()                    // the channel went down
	Connected    func()                    // the channel came back
	Logf         func(format string, args ...any)
}

// Options are Run's knobs; zero values are production's.
type Options struct {
	DialWindow time.Duration // 30 s
	CheckEvery time.Duration // 1 min
	// Loop is tunnelclient.Loop; tests stand in for it.
	Loop func(context.Context, tunnelclient.Config)
	// Tick, when set, replaces the status-check ticker's channel.
	Tick <-chan time.Time
	Now  func() time.Time
	// URL, when set, replaces the grant's tunnel URL (tests dial a local hub).
	URL string
}

// Result is Run's answer: how it ended, and for EndedHere and
// NeverConnected what the console said to the share's own stop.
type Result struct {
	Outcome Outcome
	Stop    StopResult
}

// Run mints a share named name ("" lets the console pick), dials the hub,
// publishes once the channel is up, serves t, and ends (spec §4.2): when
// ctx ends it stops the loop first, so nothing serves t any longer, then
// asks the console to end the share. A status check runs once a CheckEvery,
// and at once when the channel goes down but never more often than once a
// CheckEvery however often the loop redials (R2-4). Its ErrStopped ends Run
// with EndedElsewhere; any other failure waits for the next check.
func Run(ctx context.Context, c Console, t Target, name string, ev Events, o Options) (Result, error) {
	if o.DialWindow == 0 {
		o.DialWindow = 30 * time.Second
	}
	if o.CheckEvery == 0 {
		o.CheckEvery = time.Minute
	}
	if o.Loop == nil {
		o.Loop = tunnelclient.Loop
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	g, err := c.MintShare(ctx, name)
	if err != nil {
		return Result{}, err
	}
	// The stop and the checks outlive ctx: Ctrl-C ends ctx, and the stop
	// still has to reach the console.
	bg := context.WithoutCancel(ctx)

	states := make(chan string, 1)
	var mu sync.Mutex
	latest := ""
	onState := func(s string) {
		mu.Lock()
		latest = s
		mu.Unlock()
		select {
		case states <- s:
		default:
		}
	}
	current := func() string {
		mu.Lock()
		defer mu.Unlock()
		return latest
	}
	tunnelURL := g.TunnelURL
	if o.URL != "" {
		tunnelURL = o.URL
	}
	loopCtx, cancelLoop := context.WithCancel(bg)
	loopDone := make(chan struct{})
	go func() {
		defer close(loopDone)
		o.Loop(loopCtx, tunnelclient.Config{URL: tunnelURL, Name: g.Channel, Token: g.Token,
			Handler: Handler(g.Name, t, ev.Logf), OnState: onState, Logf: ev.Logf})
	}()
	stopLoop := func() {
		cancelLoop()
		<-loopDone
	}
	end := func(out Outcome) (Result, error) {
		stopLoop()
		return Result{Outcome: out, Stop: c.StopShare(bg, g)}, nil
	}

	window := time.NewTimer(o.DialWindow)
	defer window.Stop()
	for current() != tunnelclient.StateConnected {
		select {
		case <-ctx.Done():
			return end(EndedHere)
		case <-window.C:
			return end(NeverConnected)
		case <-states:
		}
	}
	url, err := c.PublishShare(bg, g)
	if err != nil {
		stopLoop()
		c.StopShare(bg, g)
		return Result{}, fmt.Errorf("publish: %w", err)
	}
	if ev.Ready != nil {
		ev.Ready(url, g)
	}

	// One guard for every trigger (branch review R1-5): a check runs only
	// when CheckEvery has passed since the last, whether the ticker or a
	// redial asks, and a check resets the ticker so it next fires a whole
	// CheckEvery later.
	tick := o.Tick
	var tk *time.Ticker
	if tick == nil {
		tk = time.NewTicker(o.CheckEvery)
		defer tk.Stop()
		tick = tk.C
	}
	lastCheck := o.Now()
	up := true
	check := func(bool) bool {
		if o.Now().Sub(lastCheck) < o.CheckEvery {
			return false
		}
		lastCheck = o.Now()
		if tk != nil {
			tk.Reset(o.CheckEvery)
		}
		return errors.Is(c.ShareLive(bg, g), ErrStopped)
	}
	for {
		select {
		case <-ctx.Done():
			return end(EndedHere)
		case <-tick:
			if check(true) {
				stopLoop()
				return Result{Outcome: EndedElsewhere}, nil
			}
		case <-states:
			switch s := current(); {
			case s == tunnelclient.StateReconnecting && up:
				up = false
				if ev.Reconnecting != nil {
					ev.Reconnecting()
				}
				if check(false) {
					stopLoop()
					return Result{Outcome: EndedElsewhere}, nil
				}
			case s == tunnelclient.StateReconnecting:
				if check(false) {
					stopLoop()
					return Result{Outcome: EndedElsewhere}, nil
				}
			case s == tunnelclient.StateConnected && !up:
				up = true
				if ev.Connected != nil {
					ev.Connected()
				}
			}
		}
	}
}
