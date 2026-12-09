package console

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// ---- appFrames on its own --------------------------------------------------

// testFrame is a frame with one channel and a two-channel pipeline, so a
// caller has a slice inside a pointer to mutate.
func testFrame(version string) appFrame {
	return appFrame{
		Channels: []frameChannel{{Name: "stable", Pointer: &release.ChannelPointer{
			Version: version, History: []string{"v0"}, HistoryDigests: []string{""},
			Audit: []release.Promotion{{Version: version}},
		}}},
		Production: &release.ProductionFlag{Production: true},
		Pipeline:   &release.Pipeline{Channels: []release.PipelineChannel{{Name: "beta"}, {Name: "stable"}}},
	}
}

// countingLoad returns a load func that answers testFrame(version) and
// counts its calls.
func countingLoad(version string, n *int) func(context.Context) appFrame {
	return func(context.Context) appFrame {
		*n++
		return testFrame(version)
	}
}

// frameWait fails the test unless ch is ready within testWait.
func frameWait[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(testWait):
		t.Fatalf("timed out after %v waiting for %s", testWait, what)
		var zero T
		return zero
	}
}

const testWait = 30 * time.Second

// releaseOnce returns a channel and an idempotent close for it, so a test
// can release a blocked load early and still defer the release.
func releaseOnce() (chan struct{}, func()) {
	ch := make(chan struct{})
	var once sync.Once
	return ch, func() { once.Do(func() { close(ch) }) }
}

// TestAppFrameLoadDuringWriteNotStored: a load that started before a clear
// of its app (or account) and finishes after it must not put its
// (pre-write) frame into the cache. A clear of another app leaves it
// eligible.
func TestAppFrameLoadDuringWriteNotStored(t *testing.T) {
	for _, tc := range []struct {
		name   string
		clear  func(c *appFrames)
		stored bool
	}{
		{"clearApp", func(c *appFrames) { c.clearApp("kass") }, false},
		{"clearAccount", func(c *appFrames) { c.clearAccount("bab") }, false},
		{"clearApp of another app", func(c *appFrames) { c.clearApp("other") }, true},
		{"clearAccount of another account", func(c *appFrames) { c.clearAccount("other") }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var c appFrames
			started := make(chan struct{})
			unblock, release := releaseOnce()
			defer release()
			done := make(chan appFrame, 1)
			go func() {
				done <- c.get(context.Background(), "bab", "kass", func(context.Context) appFrame {
					close(started)
					<-unblock
					return testFrame("old")
				})
			}()
			frameWait(t, started, "the load to start")
			tc.clear(&c)
			release()
			if f := frameWait(t, done, "the in-flight get"); f.Channels[0].Pointer.Version != "old" {
				t.Fatalf("the in-flight get answered %q, want its own load's value", f.Channels[0].Pointer.Version)
			}
			n := 0
			f := c.get(context.Background(), "bab", "kass", countingLoad("new", &n))
			if tc.stored {
				if n != 0 || f.Channels[0].Pointer.Version != "old" {
					t.Fatalf("after an unrelated clear during a load: load calls %d, version %q; want 0 and \"old\" (stored)", n, f.Channels[0].Pointer.Version)
				}
				return
			}
			if n != 1 || f.Channels[0].Pointer.Version != "new" {
				t.Fatalf("after a clear during a load: load calls %d, version %q; want 1 and \"new\"", n, f.Channels[0].Pointer.Version)
			}
		})
	}
}

// TestAppFrameClearOfUnknownNameAllocatesNothing: the hook clears whatever
// a request's path names, before any gate; a name with no slot adds none.
func TestAppFrameClearOfUnknownNameAllocatesNothing(t *testing.T) {
	var c appFrames
	c.get(context.Background(), "bab", "kass", func(context.Context) appFrame { return testFrame("v1") })
	for i := range 1000 {
		c.clearApp(fmt.Sprintf("nobody-%d", i))
		c.clearAccount(fmt.Sprintf("nobody-%d", i))
	}
	c.mu.Lock()
	n := len(c.slots)
	c.mu.Unlock()
	if n != 1 {
		t.Fatalf("slots = %d after clears of unknown names, want 1", n)
	}
	c.clearApp("kass")
	c.mu.Lock()
	n = len(c.slots)
	c.mu.Unlock()
	if n != 0 {
		t.Fatalf("slots = %d after clearing the only app, want 0", n)
	}
}

// TestAppFrameConcurrentGetsAndClears is the race detector's case: views and
// writes on the same app at once. After the last clear, the next get loads.
func TestAppFrameConcurrentGetsAndClears(t *testing.T) {
	var c appFrames
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			for range 50 {
				f := c.get(context.Background(), "bab", "kass", func(context.Context) appFrame { return testFrame("v1") })
				f.Channels[0].Pointer.History[0] = "mutated"
				f.Pipeline.Channels[0].Name = "mutated"
			}
		}()
		go func() {
			defer wg.Done()
			for range 50 {
				if i%2 == 0 {
					c.clearApp("kass")
				} else {
					c.clearAccount("bab")
				}
			}
		}()
	}
	wg.Wait()
	c.clearApp("kass")
	n := 0
	f := c.get(context.Background(), "bab", "kass", countingLoad("v2", &n))
	if n != 1 || f.Channels[0].Pointer.Version != "v2" {
		t.Fatalf("after the last clear: load calls %d, version %q; want 1 and v2", n, f.Channels[0].Pointer.Version)
	}
}

// TestAppFrameClears: clearApp drops the app in every account, clearAccount
// drops every app in one account, and neither touches anything else.
func TestAppFrameClears(t *testing.T) {
	var c appFrames
	n := 0
	load := countingLoad("v1", &n)
	keys := [][2]string{{"bab", "kass"}, {"bab", "shop"}, {"other", "kass"}, {"other", "shop"}}
	warm := func() {
		for _, k := range keys {
			c.get(context.Background(), k[0], k[1], load)
		}
	}
	warm()
	if n != 4 {
		t.Fatalf("cold loads = %d, want 4", n)
	}
	warm()
	if n != 4 {
		t.Fatalf("warm loads = %d, want still 4", n)
	}
	c.clearApp("kass")
	warm()
	if n != 6 {
		t.Fatalf("loads after clearApp(kass) = %d, want 6 (kass in both accounts)", n)
	}
	c.clearAccount("bab")
	warm()
	if n != 8 {
		t.Fatalf("loads after clearAccount(bab) = %d, want 8 (both of bab's apps)", n)
	}
}

// TestAppFrameCopiesOnRead: what get hands back is the caller's to change.
func TestAppFrameCopiesOnRead(t *testing.T) {
	var c appFrames
	n := 0
	load := countingLoad("v1", &n)
	first := c.get(context.Background(), "bab", "kass", load)
	first.Channels[0].Pointer.History[0] = "mutated"
	first.Channels[0].Pointer.HistoryDigests[0] = "mutated"
	first.Channels[0].Pointer.Audit[0].Version = "mutated"
	first.Channels[0].Name = "mutated"
	first.Production.Production = false
	first.Pipeline.Channels[0].Name = "mutated"

	second := c.get(context.Background(), "bab", "kass", load)
	if n != 1 {
		t.Fatalf("load calls = %d, want 1 (the second get is a hit)", n)
	}
	second.Pipeline.Channels = append(second.Pipeline.Channels, release.PipelineChannel{Name: "extra"})

	third := c.get(context.Background(), "bab", "kass", load)
	want := testFrame("v1")
	if third.Channels[0].Name != want.Channels[0].Name ||
		third.Channels[0].Pointer.History[0] != "v0" ||
		third.Channels[0].Pointer.HistoryDigests[0] != "" ||
		third.Channels[0].Pointer.Audit[0].Version != "v1" ||
		!third.Production.Production ||
		len(third.Pipeline.Channels) != 2 || third.Pipeline.Channels[0].Name != "beta" {
		t.Fatalf("a caller's mutation reached the cache: %+v / %+v / %+v", third.Channels[0], third.Production, third.Pipeline)
	}
}

// TestAppFrameExpires: an entry lives appFrameTTL, then the next get loads.
func TestAppFrameExpires(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	c := appFrames{now: func() time.Time { return now }}
	n := 0
	load := countingLoad("v1", &n)
	c.get(context.Background(), "bab", "kass", load)
	now = now.Add(29 * time.Second)
	c.get(context.Background(), "bab", "kass", load)
	if n != 1 {
		t.Fatalf("loads at 29 s = %d, want 1", n)
	}
	now = now.Add(2 * time.Second)
	c.get(context.Background(), "bab", "kass", load)
	if n != 2 {
		t.Fatalf("loads at 31 s = %d, want 2", n)
	}
}

// TestAppFrameFailedLoadNotStored: a frame carrying any read error is
// answered but never kept.
func TestAppFrameFailedLoadNotStored(t *testing.T) {
	for _, tc := range []struct {
		name string
		fail func(f *appFrame)
	}{
		{"channel listing", func(f *appFrame) { f.ChannelsErr = "boom" }},
		{"one channel", func(f *appFrame) { f.Channels[0].Err = "boom" }},
		{"production", func(f *appFrame) { f.ProductionErr = "boom" }},
		{"pipeline", func(f *appFrame) { f.PipelineErr = "boom" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var c appFrames
			n := 0
			load := func(context.Context) appFrame {
				n++
				f := testFrame("v1")
				tc.fail(&f)
				return f
			}
			c.get(context.Background(), "bab", "kass", load)
			c.get(context.Background(), "bab", "kass", load)
			if n != 2 {
				t.Fatalf("loads = %d, want 2 (a failed frame is not cached)", n)
			}
		})
	}
}

// ---- through the console ----------------------------------------------------

// TestAppFrameWarmViewReadsNothing: the second view of an app tab makes no
// S3 request at all.
func TestAppFrameWarmViewReadsNothing(t *testing.T) {
	fx, lat := newPerfFixture(t)
	c := signInPaul(t, fx)
	if status, _, body := get(t, c, fx.u("/apps/kass/activity")); status != http.StatusOK {
		t.Fatalf("activity = %d:\n%s", status, body)
	}
	before, _ := lat.Calls()
	if status, _, body := get(t, c, fx.u("/apps/kass/activity")); status != http.StatusOK {
		t.Fatalf("activity = %d:\n%s", status, body)
	}
	if after, _ := lat.Calls(); after != before {
		t.Fatalf("warm activity view made %d S3 requests, want 0", after-before)
	}
}

// pipelineKeyRequests counts the S3 requests that name the app's pipeline
// key, and fails them with a 500 while failing is set. (The SDK retries a
// 500, so failing one request alone would not fail the read.)
type pipelineKeyRequests struct {
	mu      sync.Mutex
	n       int
	failing bool
}

func watchPipelineKey(lat *perfLatency, key string) *pipelineKeyRequests {
	p := &pipelineKeyRequests{}
	lat.Fake().OnRequest(func(r *http.Request) (int, <-chan struct{}) {
		if !strings.HasSuffix(r.URL.Path, key) {
			return 0, nil
		}
		p.mu.Lock()
		defer p.mu.Unlock()
		p.n++
		if p.failing {
			return http.StatusInternalServerError, nil
		}
		return 0, nil
	})
	return p
}

func (p *pipelineKeyRequests) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.n
}

func (p *pipelineKeyRequests) fail(on bool) {
	p.mu.Lock()
	p.failing = on
	p.mu.Unlock()
}

// TestOverviewReadsPipelineOnce: with a pending change on the card, a cold
// Overview reads the pipeline once, for the frame and the card together.
func TestOverviewReadsPipelineOnce(t *testing.T) {
	fx, lat := newPerfFixture(t)
	c := signInPaul(t, fx)
	reqs := watchPipelineKey(lat, release.PipelineKey(fx.sqid, "kass"))
	status, _, body := get(t, c, fx.u("/apps/kass"))
	if status != http.StatusOK {
		t.Fatalf("overview = %d:\n%s", status, body)
	}
	// A promote renders as the waiting-for-approval card (#1776), not a
	// line in the Pending changes list.
	if !strings.Contains(body, `class="banner pending-promote"`) || !strings.Contains(body, "<code>v1</code>") {
		t.Fatalf("the seeded pending change is not on the Overview:\n%s", body)
	}
	if got := reqs.count(); got != 1 {
		t.Fatalf("a cold Overview requested the pipeline %d times, want 1", got)
	}
}

// TestAppFrameErrorNotCached: a pipeline read that fails is not cached; the
// next view reads it again and shows it.
func TestAppFrameErrorNotCached(t *testing.T) {
	fx, lat := newPerfFixture(t)
	c := signInPaul(t, fx)
	reqs := watchPipelineKey(lat, release.PipelineKey(fx.sqid, "kass"))
	reqs.fail(true)
	status, _, body := get(t, c, fx.u("/apps/kass/settings/pipeline"))
	if status != http.StatusOK {
		t.Fatalf("pipeline settings = %d:\n%s", status, body)
	}
	if !strings.Contains(body, "Could not read the pipeline") {
		t.Fatalf("the failed pipeline read did not reach the page:\n%s", body)
	}
	reqs.fail(false)
	failed := reqs.count()
	status, _, body = get(t, c, fx.u("/apps/kass/settings/pipeline"))
	if status != http.StatusOK {
		t.Fatalf("pipeline settings = %d:\n%s", status, body)
	}
	if got := reqs.count() - failed; got != 1 {
		t.Fatalf("the view after a failed read requested the pipeline %d times, want 1", got)
	}
	if strings.Contains(body, "Could not read the pipeline") || !strings.Contains(body, `value="beta"`) {
		t.Fatalf("the second view did not show the pipeline:\n%s", body)
	}
}

// channelsTableVersion is the version the Releases page's Channels table
// shows for channel, "" when the table has no row for it.
func channelsTableVersion(body, channel string) string {
	_, table, ok := strings.Cut(body, "<h2>Channels</h2>")
	if !ok {
		return ""
	}
	m := regexp.MustCompile(`<td>` + regexp.QuoteMeta(channel) + `</td>\s*<td><code>([^<]*)</code></td>`).FindStringSubmatch(table)
	if m == nil {
		return ""
	}
	return m[1]
}

// channelsTableRow is the Channels table's whole row for channel.
func channelsTableRow(body, channel string) string {
	_, table, _ := strings.Cut(body, "<h2>Channels</h2>")
	_, row, ok := strings.Cut(table, "<td>"+channel+"</td>")
	if !ok {
		return ""
	}
	row, _, _ = strings.Cut(row, "</tr>")
	return row
}

// TestAppFrameOwnWriteVisible: a person who changes what the frame holds
// sees the change on the very next view, though that view's frame was warm
// a moment before the write.
func TestAppFrameOwnWriteVisible(t *testing.T) {
	for _, tc := range []struct {
		name string
		// setup runs before the frame is warmed (straight into the bucket).
		setup func(t *testing.T, fx *consoleFixture)
		// page is the view that shows the change.
		page string
		path string
		form url.Values
		// landed checks the write reached the bucket.
		landed func(t *testing.T, fx *consoleFixture)
		// shows reports whether page's body shows the new value.
		shows func(body string) bool
	}{
		{
			name: "promote", page: "/apps/kass/releases", path: "/apps/kass/promote",
			form:   url.Values{"channel": {"stable"}, "version": {"v2"}, "confirmed": {"1"}},
			landed: func(t *testing.T, fx *consoleFixture) { wantChannel(t, fx, "stable", "v2") },
			shows:  func(body string) bool { return channelsTableVersion(body, "stable") == "v2" },
		},
		{
			name: "rollback",
			setup: func(t *testing.T, fx *consoleFixture) {
				seedChannel(t, fx, "kass", "beta", "v1")
				seedChannel(t, fx, "kass", "beta", "v2")
			},
			page: "/apps/kass/releases", path: "/apps/kass/rollback",
			form:   url.Values{"channel": {"beta"}, "confirmed": {"1"}},
			landed: func(t *testing.T, fx *consoleFixture) { wantChannel(t, fx, "beta", "v1") },
			shows:  func(body string) bool { return channelsTableVersion(body, "beta") == "v1" },
		},
		{
			name: "production switch",
			// The safety-delay line is the legacy ladder's: no pipeline.
			setup: func(t *testing.T, fx *consoleFixture) { deleteKey(t, fx, release.PipelineKey(fx.sqid, "kass")) },
			page:  "/apps/kass", path: "/apps/kass/production",
			form: url.Values{"production": {"on"}},
			landed: func(t *testing.T, fx *consoleFixture) {
				if f := productionFlag(t, fx, "kass"); f == nil || !f.Production {
					t.Fatalf("production flag = %+v, want on", f)
				}
			},
			shows: func(body string) bool { return strings.Contains(body, "Safety delay: <strong>on</strong>") },
		},
		{
			name: "fasttrack", page: "/apps/kass/releases", path: "/apps/kass/fasttrack",
			setup: func(t *testing.T, fx *consoleFixture) { deleteKey(t, fx, release.PipelineKey(fx.sqid, "kass")) },
			form:  url.Values{"channel": {"stable"}, "confirmed": {"1"}},
			landed: func(t *testing.T, fx *consoleFixture) {
				if p := fx.channelVersion(t, "kass", "stable"); !p.FastTrack {
					t.Fatalf("stable = %+v, want fast_track set", p)
				}
			},
			shows: func(body string) bool { return strings.Contains(channelsTableRow(body, "stable"), "delay skipped") },
		},
		{
			name: "new canary", page: "/apps/kass/releases", path: "/apps/kass/canary",
			form:   url.Values{"name": {"rc"}, "version": {"v1"}},
			landed: func(t *testing.T, fx *consoleFixture) { wantChannel(t, fx, "canary/rc", "v1") },
			shows:  func(body string) bool { return channelsTableVersion(body, "canary/rc") == "v1" },
		},
		{
			name: "canary retire",
			// The retire waits for an app whose records have been still
			// for channelSettle; the walk's records were just written.
			setup: func(t *testing.T, fx *consoleFixture) { ageAppRecords(t, fx, "kass") },
			page:  "/apps/kass/releases", path: "/apps/kass/canary/retire",
			form: url.Values{"name": {"x"}, "confirmed": {"1"}},
			landed: func(t *testing.T, fx *consoleFixture) {
				if _, err := release.Channel(context.Background(), fx.rel, fx.pub, fx.sqid, "kass", "canary/x"); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("canary/x = %v after the retire, want it gone", err)
				}
			},
			shows: func(body string) bool { return channelsTableRow(body, "canary/x") == "" },
		},
		{
			name: "pipeline settings save", page: "/apps/kass/settings/pipeline", path: "/apps/kass/pipeline",
			form: url.Values{"ch.0.name": {"edge"}, "ch.1.name": {"beta"}, "ch.2.name": {"stable"}},
			landed: func(t *testing.T, fx *consoleFixture) {
				p, err := release.GetPipeline(context.Background(), fx.rel, fx.pub, fx.sqid, "kass")
				if err != nil || p == nil || len(p.Channels) != 3 || p.Channels[0].Name != "edge" {
					t.Fatalf("pipeline = %+v, %v; want edge, beta, stable", p, err)
				}
			},
			shows: func(body string) bool { return strings.Contains(body, `value="edge"`) },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx, lat := newPerfFixture(t)
			c := signInPaul(t, fx)
			if tc.setup != nil {
				tc.setup(t, fx)
			}
			// Warm the frame, and prove it is warm: the second view of
			// the page reads none of the frame's keys.
			stop := func() {}
			for i := range 2 {
				status, _, body := get(t, c, fx.u(tc.page))
				if status != http.StatusOK {
					t.Fatalf("GET %s = %d:\n%s", tc.page, status, body)
				}
				if tc.shows(body) {
					t.Fatalf("GET %s shows the change before the write", tc.page)
				}
				if i == 0 {
					stop = watchFrameKeys(t, lat, fx.sqid, "kass")
				}
			}
			stop()
			form := url.Values{"csrf": {sessionToken(t, fx, c)}}
			for k, v := range tc.form {
				form[k] = v
			}
			status, loc, body := postGated(t, fx, c, fx.u(tc.path), form)
			if status != http.StatusSeeOther {
				t.Fatalf("POST %s = %d -> %q:\n%s", tc.path, status, loc, body)
			}
			tc.landed(t, fx)
			status, _, body = get(t, c, fx.u(tc.page))
			if status != http.StatusOK {
				t.Fatalf("GET %s after the write = %d:\n%s", tc.page, status, body)
			}
			if !tc.shows(body) {
				t.Fatalf("GET %s after the write does not show it:\n%s", tc.page, body)
			}
		})
	}
}

// TestAppFrameCLIWriteVisible: a promote through the CLI's door shows on the
// person's next browser view.
func TestAppFrameCLIWriteVisible(t *testing.T) {
	fx, lat := newPerfFixture(t)
	token := cliToken(t, fx, "paul@keymail.dev", "code-frame-cli")
	c := signInPaul(t, fx)
	stop := func() {}
	for i := range 2 {
		status, _, body := get(t, c, fx.u("/apps/kass/releases"))
		if status != http.StatusOK || channelsTableVersion(body, "canary/x") != "v2" {
			t.Fatalf("releases = %d, canary/x %q; want 200 and v2:\n%s", status, channelsTableVersion(body, "canary/x"), body)
		}
		if i == 0 {
			stop = watchFrameKeys(t, lat, fx.sqid, "kass")
		}
	}
	stop()
	status, out := postJSON(t, fx.ts.URL+"/api/cli/apps/"+fx.sqid+"/kass/promote",
		map[string]string{"version": "v1", "channel": "canary/x"}, token)
	if status != http.StatusOK {
		t.Fatalf("CLI promote = %d %v", status, out)
	}
	wantChannel(t, fx, "canary/x", "v1")
	_, _, body := get(t, c, fx.u("/apps/kass/releases"))
	if got := channelsTableVersion(body, "canary/x"); got != "v1" {
		t.Fatalf("releases after a CLI promote shows canary/x at %q, want v1:\n%s", got, body)
	}
}

func wantChannel(t *testing.T, fx *consoleFixture, channel, version string) {
	t.Helper()
	if p := fx.channelVersion(t, "kass", channel); p.Version != version {
		t.Fatalf("%s = %s, want %s", channel, p.Version, version)
	}
}

func deleteKey(t *testing.T, fx *consoleFixture, key string) {
	t.Helper()
	if err := fx.rel.Delete(context.Background(), key); err != nil {
		t.Fatal(err)
	}
}

// watchFrameKeys fails the test if any request names one of the frame's
// keys until the returned stop is called: the proof that a view was served
// from a warm frame.
func watchFrameKeys(t *testing.T, lat *perfLatency, acct, app string) (stop func()) {
	t.Helper()
	var mu sync.Mutex
	armed := true
	keys := []string{release.ChannelsPrefix(acct, app), release.ProductionKey(acct, app), release.PipelineKey(acct, app)}
	lat.Fake().OnRequest(func(r *http.Request) (int, <-chan struct{}) {
		mu.Lock()
		defer mu.Unlock()
		if !armed {
			return 0, nil
		}
		where := r.URL.Path + "?" + r.URL.RawQuery
		for _, k := range keys {
			if strings.Contains(where, k) || strings.Contains(where, url.QueryEscape(k)) {
				t.Errorf("a warm view requested %s", where)
			}
		}
		return 0, nil
	})
	return func() {
		mu.Lock()
		armed = false
		mu.Unlock()
	}
}

// ageAppRecords backdates the app's instance and sidecar record files past
// channelSettle.
func ageAppRecords(t *testing.T, fx *consoleFixture, app string) {
	t.Helper()
	old := time.Now().Add(-2 * channelSettle)
	for _, prefix := range []string{provision.RecordsPrefix(fx.sqid, app), provision.SidecarsPrefix(fx.sqid, app)} {
		dir := filepath.Join(fx.rel.(*deletableStore).root, filepath.FromSlash(prefix))
		err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			return os.Chtimes(path, old, old)
		})
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			t.Fatal(err)
		}
	}
}

// TestAppFrameGetDuringWrite: a view whose frame load began before a
// promote, and whose reads come back after it, must not leave the old
// frame in the cache. The view's read of the stable pointer is held at the
// fake until the promote has returned.
func TestAppFrameGetDuringWrite(t *testing.T) {
	fx, lat := newPerfFixture(t)
	c := signInPaul(t, fx)
	csrf := sessionToken(t, fx, c)
	stableKey := release.ChannelsPrefix(fx.sqid, "kass") + "stable.json"
	var mu sync.Mutex
	armed := true
	reached := make(chan struct{})
	hold, release := releaseOnce()
	// Released however the test ends, so neither the held view nor the
	// fake's handler outlives it.
	defer release()
	lat.Fake().OnRequest(func(r *http.Request) (int, <-chan struct{}) {
		mu.Lock()
		defer mu.Unlock()
		if armed && r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, stableKey) {
			armed = false
			close(reached)
			return 0, hold
		}
		return 0, nil
	})
	viewed := make(chan string, 1)
	go func() {
		res, err := c.Get(fx.u("/apps/kass/releases"))
		if err != nil {
			viewed <- "error: " + err.Error()
			return
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		viewed <- string(b)
	}()
	frameWait(t, reached, "the view's read of the stable pointer")
	status, loc, body := postForm(t, c, fx.u("/apps/kass/promote"),
		url.Values{"csrf": {csrf}, "channel": {"stable"}, "version": {"v2"}, "confirmed": {"1"}})
	if status != http.StatusSeeOther {
		t.Fatalf("promote = %d -> %q:\n%s", status, loc, body)
	}
	wantChannel(t, fx, "stable", "v2")
	release()
	if got := channelsTableVersion(frameWait(t, viewed, "the held view"), "stable"); got != "v1" {
		t.Fatalf("the view that began before the promote shows stable at %q, want v1 (its own reads)", got)
	}
	_, _, body = get(t, c, fx.u("/apps/kass/releases"))
	if got := channelsTableVersion(body, "stable"); got != "v2" {
		t.Fatalf("the next view shows stable at %q, want v2: the in-flight view stored its old frame", got)
	}
}

// cached reports whether acct/app has a stored frame, fresh or not.
func (c *appFrames) cached(acct, app string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	sl := c.slots[frameKey{acct, app}]
	return sl != nil && sl.has
}

// forgetAll empties the cache: perfColdReset's cold console.
func (c *appFrames) forgetAll() {
	c.clearWhere(func(frameKey) bool { return true })
}

// TestAppFrameWriteHookClears: registerRoute's hook clears the app (or the
// account) a write door names before the first byte of its response, leaves
// GET and HEAD alone, and is a no-op for a pattern that names neither.
func TestAppFrameWriteHookClears(t *testing.T) {
	warm := func(s *Server) {
		for _, k := range [][2]string{{"bab", "kass"}, {"bab", "shop"}, {"other", "kass"}} {
			s.frames.get(context.Background(), k[0], k[1], func(context.Context) appFrame { return testFrame("v1") })
		}
	}
	for _, tc := range []struct {
		pattern, method, path string
		gone, kept            [][2]string
	}{
		{"POST /a/{sqid}/apps/{app}/promote", "POST", "/a/bab/apps/kass/promote",
			[][2]string{{"bab", "kass"}, {"other", "kass"}}, [][2]string{{"bab", "shop"}}},
		{"POST /api/cli/apps/{account}/{app}/promote", "POST", "/api/cli/apps/bab/kass/promote",
			[][2]string{{"bab", "kass"}, {"other", "kass"}}, [][2]string{{"bab", "shop"}}},
		{"POST /a/{sqid}/trash/restore", "POST", "/a/bab/trash/restore",
			[][2]string{{"bab", "kass"}, {"bab", "shop"}}, [][2]string{{"other", "kass"}}},
		{"POST /api/cli/apps/{account}/new", "POST", "/api/cli/apps/bab/new",
			[][2]string{{"bab", "kass"}, {"bab", "shop"}}, [][2]string{{"other", "kass"}}},
		{"POST /auth/signout", "POST", "/auth/signout",
			nil, [][2]string{{"bab", "kass"}, {"bab", "shop"}, {"other", "kass"}}},
		{"GET /a/{sqid}/apps/{app}", "GET", "/a/bab/apps/kass",
			nil, [][2]string{{"bab", "kass"}, {"bab", "shop"}, {"other", "kass"}}},
		{"GET /a/{sqid}/apps/{app}", "HEAD", "/a/bab/apps/kass",
			nil, [][2]string{{"bab", "kass"}, {"bab", "shop"}, {"other", "kass"}}},
		{"/a/{sqid}/apps/{app}/anything", "GET", "/a/bab/apps/kass/anything",
			nil, [][2]string{{"bab", "kass"}, {"bab", "shop"}, {"other", "kass"}}},
		{"/a/{sqid}/apps/{app}/anything", "POST", "/a/bab/apps/kass/anything",
			[][2]string{{"bab", "kass"}, {"other", "kass"}}, [][2]string{{"bab", "shop"}}},
	} {
		t.Run(tc.method+" "+tc.pattern, func(t *testing.T) {
			s := &Server{}
			warm(s)
			mux := http.NewServeMux()
			var beforeWrite, bypass bool
			mux.HandleFunc(tc.pattern, s.withFrameClear(tc.pattern, func(w http.ResponseWriter, r *http.Request) {
				beforeWrite = s.frames.cached("bab", "kass")
				bypass = r.Context().Value(frameBypassKey{}) != nil
				w.WriteHeader(http.StatusSeeOther)
				for _, k := range tc.gone {
					if s.frames.cached(k[0], k[1]) {
						t.Errorf("%s/%s still cached once the response started", k[0], k[1])
					}
				}
			}))
			mux.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(tc.method, tc.path, nil))
			if !beforeWrite {
				t.Error("the clear ran before the handler wrote anything; it belongs at the first write")
			}
			if want := !readOnlyMethod(tc.method); bypass != want {
				t.Errorf("the request bypasses the cache: %v, want %v (a write door never reads it)", bypass, want)
			}
			for _, k := range tc.kept {
				if !s.frames.cached(k[0], k[1]) {
					t.Errorf("%s/%s was cleared, want it kept", k[0], k[1])
				}
			}
		})
	}
}

// TestAppFrameRenameClearsNewName: a rename clears the frame under the new
// name too (the hook clears the old one).
func TestAppFrameRenameClearsNewName(t *testing.T) {
	fx, _ := newPerfFixture(t)
	freshApp(t, fx, "sprout")
	c := signInPaul(t, fx)
	for _, app := range []string{"sprout", "sapling"} {
		fx.srv.frames.get(context.Background(), fx.sqid, app, func(context.Context) appFrame { return testFrame("stale") })
	}
	status, loc, body := postForm(t, c, fx.u("/apps/sprout/rename"),
		url.Values{"csrf": {sessionToken(t, fx, c)}, "to": {"sapling"}, "confirmed": {"1"}})
	if status != http.StatusSeeOther || loc != fx.path("/apps/sapling/settings") {
		t.Fatalf("rename = %d -> %q:\n%s", status, loc, body)
	}
	for _, app := range []string{"sprout", "sapling"} {
		if fx.srv.frames.cached(fx.sqid, app) {
			t.Errorf("%s's frame survived the rename", app)
		}
	}
}

// TestAppFrameNamedAccountWriteClears: an account-wide write door addressed
// by the account's NAME (the browser and the CLI both accept it) clears the
// account's frames and bumps their generations just as the sqid does. The
// create is held after inserting the app's row and before writing its
// default pipeline; a view in that gap caches a frame with no pipeline, and the
// first view after the create must show the pipeline.
func TestAppFrameNamedAccountWriteClears(t *testing.T) {
	for _, tc := range []struct {
		name   string
		create func(t *testing.T, fx *consoleFixture, c *http.Client, token, acctName, app string) int
	}{
		{"CLI POST /api/cli/apps/{account}/new", func(t *testing.T, fx *consoleFixture, c *http.Client, token, acctName, app string) int {
			status, out := postJSON(t, fx.ts.URL+"/api/cli/apps/"+acctName+"/new", map[string]string{"name": app}, token)
			if status != http.StatusCreated && status != http.StatusOK {
				t.Errorf("CLI create = %d %v", status, out)
			}
			return status
		}},
		{"browser POST /a/{sqid}/apps/new", func(t *testing.T, fx *consoleFixture, c *http.Client, token, acctName, app string) int {
			status, loc, body := postForm(t, c, fx.ts.URL+"/a/"+acctName+"/apps/new",
				url.Values{"csrf": {sessionToken(t, fx, c)}, "name": {app}})
			if status != http.StatusSeeOther || strings.Contains(loc, "/apps/new") {
				t.Errorf("browser create = %d -> %q:\n%s", status, loc, body)
			}
			return status
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx, lat := newPerfFixture(t)
			// The seeded plan allows no fourth app; the cap is not under test.
			fx.srv.cfg.PlanCatalog = nil
			token := cliToken(t, fx, "paul@keymail.dev", "code-frame-named")
			c := signInPaul(t, fx)
			accts, err := fx.st.AccountsFor("paul@keymail.dev")
			if err != nil {
				t.Fatal(err)
			}
			var acctName string
			for _, a := range accts {
				if a.Sqid == fx.sqid {
					acctName = a.Name
				}
			}
			if acctName == "" || acctName == fx.sqid {
				t.Fatalf("the fixture account has no name distinct from its sqid: %q", acctName)
			}
			const app = "sprout"
			pipeKey := release.PipelineKey(fx.sqid, app)
			var mu sync.Mutex
			armed := true
			reached := make(chan struct{})
			hold, releaseHold := releaseOnce()
			defer releaseHold()
			lat.Fake().OnRequest(func(r *http.Request) (int, <-chan struct{}) {
				mu.Lock()
				defer mu.Unlock()
				// The fake runs a held request's operation and holds only its
				// response, so hold the create's first look at the pipeline
				// key (SetPipeline reads it before it writes): the write is
				// still to come.
				if armed && strings.HasSuffix(r.URL.Path, pipeKey) {
					armed = false
					close(reached)
					return 0, hold
				}
				return 0, nil
			})
			created := make(chan int, 1)
			go func() { created <- tc.create(t, fx, c, token, acctName, app) }()
			frameWait(t, reached, "the create's first read of the pipeline key")
			// The row exists and the pipeline does not: this view caches
			// the incomplete frame.
			if status, _, body := get(t, c, fx.u("/")); status != http.StatusOK || !strings.Contains(body, app) {
				t.Fatalf("account home during the create = %d, want 200 listing %s:\n%s", status, app, body)
			}
			if !fx.srv.frames.cached(fx.sqid, app) {
				t.Fatal("the view during the create did not cache a frame; the test is not exercising the race")
			}
			if f := fx.srv.appFrame(context.Background(), fx.sqid, acctName, app); f.Pipeline != nil {
				t.Fatalf("the frame cached during the create already has a pipeline: %+v", f.Pipeline)
			}
			releaseHold()
			frameWait(t, created, "the create's response")
			if fx.srv.frames.cached(fx.sqid, app) {
				t.Error("the incomplete frame survived the create's response")
			}
			if status, _, body := get(t, c, fx.u("/apps/"+app)); status != http.StatusOK {
				t.Fatalf("app page after the create = %d:\n%s", status, body)
			}
			if f := fx.srv.appFrame(context.Background(), fx.sqid, acctName, app); f.Pipeline == nil {
				t.Fatal("the first view after the create has no pipeline: the name-addressed write missed the account-wide clear")
			}
		})
	}
}

// TestAppFrameClearAccountByName: clearAccount matches a slot's account
// sqid or the account name its last view gave, ignoring case, and a name no
// slot knows allocates nothing.
func TestAppFrameClearAccountByName(t *testing.T) {
	var c appFrames
	ctx := context.Background()
	load := func(context.Context) appFrame { return testFrame("v1") }
	c.getAs(ctx, "bab", "Ops", "kass", load)
	c.getAs(ctx, "bab", "Ops", "shop", load)
	c.getAs(ctx, "other", "elsewhere", "kass", load)
	c.get(ctx, "unnamed", "kass", load)
	c.clearAccount("ops")
	if c.cached("bab", "kass") || c.cached("bab", "shop") {
		t.Error("clearAccount(name) left the named account's frames")
	}
	if !c.cached("other", "kass") || !c.cached("unnamed", "kass") {
		t.Error("clearAccount(name) cleared another account")
	}
	c.clearAccount("unnamed")
	if c.cached("unnamed", "kass") {
		t.Error("clearAccount(sqid) left a frame whose view gave no name")
	}
	c.clearAccount("nobody")
	if n := len(c.slots); n != 1 {
		t.Errorf("%d slots after clearing an unknown name, want the 1 that was cached", n)
	}
}
