package console

import (
	"bytes"
	"context"
	"errors"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/s3fake"
)

// perfLatency is the far end of a console under a speed test: the S3 fake
// its real release.S3Store talks to, and the app hosts its AppClient
// reaches. Both delays start off (the fixture's own setup is free) and
// Enable turns them on or off together. A fixture built with S3 set
// attaches the fake; AppClient is handed to the fixture separately, as
// consoleFixtureOptions.AppClient.
//
// The console makes no direct box HTTP call on a screen path today, so
// HostDelay is applied to the app-host client alone. A box client added to
// a screen path must be added here.
type perfLatency struct {
	S3Delay, HostDelay time.Duration

	// Wrap, when set, wraps the S3 client's HTTP doer when the fixture
	// builds the store, before any reader holds it: a test sees every
	// request any reader makes, with its context.
	Wrap func(awss3.HTTPClient) awss3.HTTPClient

	on   atomic.Bool
	host atomic.Int64
	fake *s3fake.Server // set by newConsoleFixtureWith
}

// Enable turns both delays on or off.
func (l *perfLatency) Enable(on bool) {
	l.on.Store(on)
	if l.fake != nil {
		if on {
			l.fake.SetDelay(l.S3Delay)
		} else {
			l.fake.SetDelay(0)
		}
	}
}

// Calls is every S3 request the fake has answered and every app-host call
// AppClient has made, since the fixture was built.
func (l *perfLatency) Calls() (s3, host int64) {
	if l.fake != nil {
		s3 = l.fake.Requests()
	}
	return s3, l.host.Load()
}

// Fake is the S3 fake, nil until a fixture attaches it.
func (l *perfLatency) Fake() *s3fake.Server { return l.fake }

// AppClient is an app-host client that never dials: each request counts
// one host call, sleeps HostDelay when enabled, and answers the instances
// contract (INSTANCES.md) with one healthy instance, or 404 for any other
// path.
func (l *perfLatency) AppClient() *http.Client {
	return &http.Client{Transport: &latencyHost{l: l}}
}

type latencyHost struct{ l *perfLatency }

func (h *latencyHost) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Body != nil {
		r.Body.Close()
	}
	h.l.host.Add(1)
	if h.l.on.Load() && h.l.HostDelay > 0 {
		// A request already cancelled fails before any timer exists, and
		// cancellation wins when it and the delay are both ready, so the
		// answer never depends on which a select happened to pick.
		ctx := r.Context()
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		t := time.NewTimer(h.l.HostDelay)
		select {
		case <-t.C:
		case <-ctx.Done():
			t.Stop()
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	status, body := http.StatusNotFound, "404 page not found\n"
	if r.URL.Path == InstancesPath {
		status, body = http.StatusOK, `[{"slug":"web-1","status":"ok"}]`
	}
	return &http.Response{
		Status:        http.StatusText(status),
		StatusCode:    status,
		Proto:         "HTTP/1.1",
		ProtoMajor:    1,
		ProtoMinor:    1,
		Header:        http.Header{"Content-Type": {"application/json"}},
		Body:          io.NopCloser(strings.NewReader(body)),
		ContentLength: int64(len(body)),
		Request:       r,
	}, nil
}

func TestLatencyAppClientAnswersTheContract(t *testing.T) {
	l := &perfLatency{S3Delay: 25 * time.Millisecond, HostDelay: 40 * time.Millisecond}
	l.Enable(true)
	start := time.Now()
	resp, err := l.AppClient().Get("http://shop.example.com/.carlos/instances")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if took := time.Since(start); took < 40*time.Millisecond {
		t.Errorf("an enabled host call took %v, want at least 40ms", took)
	}
	if resp.StatusCode != http.StatusOK || string(body) != `[{"slug":"web-1","status":"ok"}]` {
		t.Errorf("instances = %d %q, want 200 and one instance", resp.StatusCode, body)
	}
	if s3, host := l.Calls(); s3 != 0 || host != 1 {
		t.Errorf("Calls() = (%d, %d), want (0, 1)", s3, host)
	}

	// Whether the delay is armed is read off a cancelled request, not off
	// a clock: an armed transport waits on the request's context and so
	// fails at once, a disarmed one answers.
	probe := func() (*http.Response, error) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://shop.example.com/elsewhere", nil)
		if err != nil {
			t.Fatal(err)
		}
		return l.AppClient().Transport.RoundTrip(req)
	}
	if _, err := probe(); !errors.Is(err, context.Canceled) {
		t.Errorf("an enabled host call on a cancelled request = %v, want it to wait on the context", err)
	}
	l.Enable(false)
	resp, err = probe()
	if err != nil {
		t.Fatalf("a disabled host call waited on the context: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("another path = %d, want 404", resp.StatusCode)
	}
	if _, host := l.Calls(); host != 3 {
		t.Errorf("host calls = %d after three requests, want 3", host)
	}
}

// The fixture over the S3 fake serves a real screen, and the perf sample
// for each view counts exactly the S3 requests the fake answered for it:
// the cold view's edge-fold refresh included, the delayed one's with the
// delays on.
//
// The delayed views start from an empty app-frame cache. Warm, the frame
// cache answers an app page from memory in far less than the budget, so
// whether the over-budget warning fired would depend on how fast the
// page is; reading the frame afresh through the delayed fake makes the
// view's S3 round trips the cost, whatever the cache saves. Such a view
// is cold (it made S3 requests before its first byte), so its budget is
// perf.ColdBudget, 500 ms. The frame's reads run at once
// (console-perf-hot-routes), so the delay is 200 ms here, not the walk's
// 25: the cold page's few rounds of them still cross that budget.
func TestFixtureOverTheS3FakeServesAppPage(t *testing.T) {
	lat := &perfLatency{S3Delay: 200 * time.Millisecond, HostDelay: 40 * time.Millisecond}
	fx := newConsoleFixtureWith(t, consoleFixtureOptions{WithKey: true, S3: lat, AppClient: lat.AppClient()})
	c := signInPaul(t, fx)
	const screen = "GET /a/{sqid}/apps/{app}"
	pageCalls := func() int64 {
		if g := findGroup(fx.srv.PerfGroups(), screen); g != nil {
			return int64(g.Calls["s3"])
		}
		return 0
	}
	pageRequests := func() (n int) {
		for _, g := range fx.srv.PerfGroups() {
			if g.Screen == screen && g.Method == "GET" {
				n += g.Requests
			}
		}
		return n
	}
	coldFrames := func() { fx.srv.frames.clearWhere(func(frameKey) bool { return true }) }
	view := func() (fake, sample, background, host int64) {
		t.Helper()
		s0, h0 := lat.Calls()
		p0, b0 := pageCalls(), fx.srv.PerfBackground()["s3"]
		r0 := pageRequests()
		resp, body := perfGet(t, c, fx.u("/apps/kass"))
		waitPerfRequests(t, fx.srv, screen, "GET", r0+1)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET app page over the S3 fake = %d:\n%s", resp.StatusCode, body)
		}
		if !strings.Contains(body, "kass") {
			t.Errorf("app page does not name the app:\n%s", body)
		}
		s1, h1 := lat.Calls()
		return s1 - s0, pageCalls() - p0, fx.srv.PerfBackground()["s3"] - b0, h1 - h0
	}

	// With the delays on the views go over budget, and the console says
	// so in its log: capture the lines rather than let them reach the
	// test's output, and hold them to the screens. Captured from the cold
	// view on: under -race even that one can go over, and the warning is
	// once a minute per route, so whichever view crossed first logged it.
	logs := &syncBuffer{}
	prev := log.Writer()
	log.SetOutput(logs)
	t.Cleanup(func() { log.SetOutput(prev) })

	fake, sample, background, host := view()
	if fake <= 0 {
		t.Fatalf("the app page made %d S3 requests, want some (is the server on the fake?)", fake)
	}
	if sample != fake || background != 0 {
		t.Errorf("cold view: sample Calls[s3] = %d (background %d), the fake answered %d; want them equal", sample, background, fake)
	}
	if host != 0 {
		t.Errorf("the app page made %d app-host calls, want none", host)
	}

	lat.Enable(true)
	coldFrames()
	start := time.Now()
	fake, sample, background, _ = view()
	if fake <= 0 || sample != fake || background != 0 {
		t.Errorf("delayed view: sample Calls[s3] = %d (background %d), the fake answered %d; want them equal", sample, background, fake)
	}
	// Some reads overlap, so the view waits at least one delay, not one per
	// request.
	if took := time.Since(start); took < lat.S3Delay {
		t.Errorf("delayed view with S3 delays on took %v, under one request at %v", took, lat.S3Delay)
	}
	if g := findGroup(fx.srv.PerfGroups(), screen); g == nil || g.Requests != 2 {
		t.Errorf("app page group = %+v, want two requests", g)
	}

	// The Running tab's instance report goes through Config.AppClient.
	coldFrames()
	_, h0 := lat.Calls()
	if resp, body := perfGet(t, c, fx.u("/apps/kass/instances")); resp.StatusCode != http.StatusOK {
		t.Fatalf("GET instances tab over the S3 fake = %d:\n%s", resp.StatusCode, body)
	}
	if _, h1 := lat.Calls(); h1-h0 != 1 {
		t.Errorf("the instances tab made %d app-host calls, want 1", h1-h0)
	}

	for _, want := range []string{`screen="GET /a/{sqid}/apps/{app}"`, `screen="GET /a/{sqid}/apps/{app}/instances"`} {
		if !logs.waitFor(want, 2*time.Second) {
			t.Errorf("no over-budget warning for %s; log:\n%s", want, logs.String())
		} else if n := strings.Count(logs.String(), want+" "); n != 1 {
			t.Errorf("over-budget warnings for %s = %d, want 1 (once a minute per route); log:\n%s", want, n, logs.String())
		} else if !strings.Contains(logs.String(), want+" method=GET status=200 class=cold") {
			t.Errorf("the over-budget warning for %s does not say the view was cold; log:\n%s", want, logs.String())
		}
	}
}

// syncBuffer is a log destination a test can read while the server writes.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

// waitFor reports whether s reaches the buffer within d: the sample, and
// its warning, are recorded as the handler returns, which can be just
// after the client has read the whole body.
func (b *syncBuffer) waitFor(s string, d time.Duration) bool {
	for deadline := time.Now().Add(d); ; time.Sleep(5 * time.Millisecond) {
		if strings.Contains(b.String(), s) {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
	}
}
