package host

import (
	"context"
	"encoding/binary"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/imagehelper"
	"github.com/carlosframework/platform/internal/imagewire"
	"github.com/carlosframework/platform/internal/imagewire/imagewiretest"
	"github.com/carlosframework/platform/internal/registry"
)

func imagesEnv(over ...string) func(string) string {
	m := map[string]string{"CARLOS_ASSET_CACHE": "1", "CARLOS_IMAGE_RESIZE": "1", "CARLOS_IMAGE_SLOTS": "3"}
	for i := 0; i < len(over); i += 2 {
		m[over[i]] = over[i+1]
	}
	return func(k string) string { return m[k] }
}

func noImageUnits(context.Context) (int, error) { return 0, nil }

// helperDir is a directory short enough for a unix socket's path.
func helperDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "ih")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

// scriptedHelper answers its nth connection with the nth reply, and every
// later one with the last: a frame holding that JSON, or, for "", a close
// before anything is read, as systemd does at the socket's MaxConnections.
func scriptedHelper(t *testing.T, replies ...string) (imageHelper, *atomic.Int64) {
	t.Helper()
	sock := filepath.Join(helperDir(t), "img.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	asked, done := &atomic.Int64{}, make(chan struct{})
	go func() {
		defer close(done)
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			reply := replies[min(int(asked.Add(1)), len(replies))-1]
			if reply != "" {
				if _, err := imagewire.ReadRequest(conn); err == nil {
					_, _ = conn.Write(append(binary.BigEndian.AppendUint32(nil, uint32(len(reply))), reply...))
				}
			}
			conn.Close()
		}
	}()
	t.Cleanup(func() { ln.Close(); <-done })
	return imageHelper{sock: sock, units: noImageUnits, every: time.Millisecond, later: time.Millisecond}, asked
}

func TestImageResizeArmedNeedsBothSwitches(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		resize, assets string
		want           bool
	}{
		{"1", "1", true},
		{"1", "", false},
		{"", "1", false},
		{"0", "1", false},
		{"true", "1", false},
		{"", "", false},
	} {
		if got := imageResizeArmed(imagesEnv("CARLOS_IMAGE_RESIZE", tc.resize, "CARLOS_ASSET_CACHE", tc.assets)); got != tc.want {
			t.Errorf("CARLOS_IMAGE_RESIZE=%q CARLOS_ASSET_CACHE=%q: armed %v", tc.resize, tc.assets, got)
		}
	}
}

// A box that does not ask never opens the helper's socket.
func TestArmingAsksTheHelperOnlyWhenAsked(t *testing.T) {
	t.Parallel()
	h, asked := scriptedHelper(t, `{"status":"info","engine":"e-1"}`)
	f := newFakeCacheEdge()
	if armEdgeImageResize(t.Context(), imagesEnv("CARLOS_IMAGE_RESIZE", ""), h, f.EnableImageResize, f.ArmUnlessStopping) || len(f.images) != 0 || asked.Load() != 0 {
		t.Fatalf("%d arming(s), %d question(s) on a box that does not ask", len(f.images), asked.Load())
	}
}

// A box armed before its helper is installed waits for it, and meanwhile an
// image URL goes to the app as any other path does.
func TestArmingWithoutASocketStaysOff(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	paths := make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths <- r.URL.Path
		_, _ = io.WriteString(w, "the app's own")
	}))
	t.Cleanup(srv.Close)
	const host = "shop.example.com"
	e, err := edge.New(openReg(t, registry.Route{Host: host, Kind: "instance", Addr: srv.Listener.Addr().String(), Status: "ready", Account: "abc", App: "shop"}), nil)
	if err != nil {
		t.Fatal(err)
	}
	w := catchingWorld(t)
	p := armAssetPolicy(armedAssetEnv, w.reg, w.auth, w.cache, w.servingBuild)
	target := &imageCountingEdge{heldServing: newFakeCacheEdge(), Edge: e}
	h := imageHelper{sock: filepath.Join(helperDir(t), "none.sock"), units: noImageUnits, every: time.Millisecond, later: time.Millisecond}
	done := armEdgeCaches(ctx, imagesEnv(), t.TempDir(), roomyFS, p, h, target)
	target.heldServing.serve()
	select {
	case <-done:
		t.Fatal("the arming stopped waiting for the helper")
	case <-time.After(50 * time.Millisecond):
	}
	const path = "/.carlos/img/w=80/media/a.jpg"
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://"+host+path, nil))
	if rec.Code != http.StatusOK || rec.Body.String() != "the app's own" {
		t.Fatalf("image URL: %d %q, want the app's answer", rec.Code, rec.Body)
	}
	if got := <-paths; got != path {
		t.Fatalf("the app was asked for %q", got)
	}
	cancel()
	<-done
	if target.enabled != 0 {
		t.Fatal("armed without a helper")
	}
}

// imageCountingEdge is a real edge whose serving the test starts, counting
// its image armings.
type imageCountingEdge struct {
	*edge.Edge
	heldServing *fakeCacheEdge
	enabled     int
}

func (c *imageCountingEdge) OnServing(fn func()) { c.heldServing.OnServing(fn) }
func (c *imageCountingEdge) EnableImageResize(cfg edge.ImageResizeConfig) {
	c.enabled++
	c.Edge.EnableImageResize(cfg)
}

// The whole arming over the stub helper: after the asset store, with the
// helper's engine, the box's slots, its opener and its count of workers.
func TestArmingWithAStubSocketEnables(t *testing.T) {
	t.Parallel()
	sock, _ := imagewiretest.Serve(t, helperDir(t), nil)
	h := imageHelper{sock: sock, units: func(context.Context) (int, error) { return 7, nil }, every: time.Hour, later: time.Hour}
	w := catchingWorld(t)
	p := armAssetPolicy(armedAssetEnv, w.reg, w.auth, w.cache, w.servingBuild)
	f := newFakeCacheEdge()
	done := armEdgeCaches(t.Context(), imagesEnv(), t.TempDir(), roomyFS, p, h, f)
	if len(f.images) != 0 {
		t.Fatal("armed before the edge served")
	}
	f.serve()
	<-done
	if f.assets.calls != 1 || len(f.images) != 1 {
		t.Fatalf("%d asset arming(s), %d image arming(s), want one each", f.assets.calls, len(f.images))
	}
	c := f.images[0]
	if c.Helper != sock || c.Slots != 3 || c.Engine.Engine != "stub-1" || !c.Engine.AVIF || len(c.Engine.Inputs) != 3 || c.Open == nil {
		t.Fatalf("armed with %+v", c)
	}
	if n, err := c.Units(context.Background()); n != 7 || err != nil {
		t.Fatalf("units: %d, %v", n, err)
	}
}

// A box's own rates reach the edge, and the arming says which are in force.
func TestArmingImageRates(t *testing.T) {
	for _, tc := range []struct {
		name, unsigned, signed string
		want                   edge.ImageRates
		says                   []string
	}{
		{"unset", "", "", edge.ImageRates{Unsigned: edge.ImageRate{PerSecond: 2, Burst: 10}, Signed: edge.ImageRate{PerSecond: 5, Burst: 20}},
			[]string{"image resizing armed (engine e-1, 3 at once, new copies for one app 2/10 unsigned and 5/20 signed)"}},
		{"set", "4/40", "20/60", edge.ImageRates{Unsigned: edge.ImageRate{PerSecond: 4, Burst: 40}, Signed: edge.ImageRate{PerSecond: 20, Burst: 60}},
			[]string{"4/40 unsigned and 20/60 signed)"}},
		// A bad value never keeps the box from arming.
		{"one bad", "4/40", "60/20", edge.ImageRates{Unsigned: edge.ImageRate{PerSecond: 4, Burst: 40}, Signed: edge.ImageRate{PerSecond: 5, Burst: 20}},
			[]string{"4/40 unsigned and 5/20 signed)", "agent: CARLOS_IMAGE_RATE_SIGNED "}},
		{"both bad", "x", "20", edge.ImageRates{Unsigned: edge.ImageRate{PerSecond: 2, Burst: 10}, Signed: edge.ImageRate{PerSecond: 5, Burst: 20}},
			[]string{"2/10 unsigned and 5/20 signed)", "agent: CARLOS_IMAGE_RATE_UNSIGNED ", "agent: CARLOS_IMAGE_RATE_SIGNED "}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// The first question fails, so a line logged with each one would
			// be there twice.
			h, _ := scriptedHelper(t, "", `{"status":"info","engine":"e-1"}`)
			f := newFakeCacheEdge()
			logged := captureLogBuffer(t)
			env := imagesEnv("CARLOS_IMAGE_RATE_UNSIGNED", tc.unsigned, "CARLOS_IMAGE_RATE_SIGNED", tc.signed)
			if !armEdgeImageResize(t.Context(), env, h, f.EnableImageResize, f.ArmUnlessStopping) || len(f.images) != 1 {
				t.Fatalf("armed %d time(s)", len(f.images))
			}
			if f.images[0].Rates != tc.want {
				t.Errorf("armed with %v, want %v", f.images[0].Rates, tc.want)
			}
			for _, s := range tc.says {
				if logged.count(s) != 1 {
					t.Errorf("want %q once in:\n%s", s, logged)
				}
			}
			if n := logged.count("CARLOS_IMAGE_RATE_"); n != len(tc.says)-1 {
				t.Errorf("%d complaints about the rates, want %d:\n%s", n, len(tc.says)-1, logged)
			}
		})
	}
}

// With no asset store there is nowhere to keep a copy, so the helper is not
// asked.
func TestArmingNeedsTheAssetStore(t *testing.T) {
	t.Parallel()
	h, asked := scriptedHelper(t, `{"status":"info","engine":"e-1"}`)
	w := catchingWorld(t)
	p := armAssetPolicy(armedAssetEnv, w.reg, w.auth, w.cache, w.servingBuild)
	f := newFakeCacheEdge()
	done := armEdgeCaches(t.Context(), imagesEnv(), t.TempDir(), spaceFS{err: os.ErrPermission}, p, h, f)
	f.serve()
	<-done
	if f.assets.calls != 0 || len(f.images) != 0 || asked.Load() != 0 {
		t.Fatalf("%d asset arming(s), %d image arming(s), %d question(s)", f.assets.calls, len(f.images), asked.Load())
	}
}

func TestArmingRefusesABadEngineString(t *testing.T) {
	t.Parallel()
	for name, reply := range map[string]string{
		"a path":         `{"status":"info","engine":"../x"}`,
		"none":           `{"status":"info"}`,
		"too long":       `{"status":"info","engine":"` + strings.Repeat("a", 65) + `"}`,
		"another answer": `{"status":"invalid"}`,
		"not a reply":    `hello`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h, asked := scriptedHelper(t, reply)
			if armed, f := armUntilAsked(t, h, asked, imageInfoTries+2); armed || len(f.images) != 0 {
				t.Fatalf("armed with %+v", f.images)
			}
		})
	}
}

// armUntilAsked arms in the background over h until the helper has been
// asked n times, then ends the agent and reports what the arming did.
func armUntilAsked(t *testing.T, h imageHelper, asked *atomic.Int64, n int64) (bool, *fakeCacheEdge) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	f := newFakeCacheEdge()
	armed := make(chan bool, 1)
	go func() { armed <- armEdgeImageResize(ctx, imagesEnv(), h, f.EnableImageResize, f.ArmUnlessStopping) }()
	waitFor(t, "the questions", func() bool { return asked.Load() >= n })
	cancel()
	return <-armed, f
}

// The helper may come minutes after the agent: carlos-image-ensure fetches
// it while the agent starts. The arming keeps asking past its first few
// questions, and arms when it answers.
func TestArmingKeepsAskingForALateHelper(t *testing.T) {
	t.Parallel()
	replies := make([]string, 0, imageInfoTries+4)
	for range imageInfoTries + 3 {
		replies = append(replies, "")
	}
	h, asked := scriptedHelper(t, append(replies, `{"status":"info","engine":"e-1"}`)...)
	f := newFakeCacheEdge()
	if !armEdgeImageResize(t.Context(), imagesEnv(), h, f.EnableImageResize, f.ArmUnlessStopping) || len(f.images) != 1 {
		t.Fatalf("armed %d time(s) after %d question(s)", len(f.images), asked.Load())
	}
	if n := asked.Load(); n != imageInfoTries+4 {
		t.Fatalf("asked %d times, want %d", n, imageInfoTries+4)
	}
}

// After its first imageInfoTries questions the arming asks at the slower
// pace, so a box whose helper never comes asks once a minute, not every 5 s.
func TestArmingSlowsDownAfterItsFirstQuestions(t *testing.T) {
	t.Parallel()
	h, asked := scriptedHelper(t, "")
	h.later = time.Hour
	var waits []time.Duration
	h.pause = func(_ context.Context, d time.Duration) bool {
		waits = append(waits, d)
		return len(waits) <= imageInfoTries
	}
	f := newFakeCacheEdge()
	if armEdgeImageResize(t.Context(), imagesEnv(), h, f.EnableImageResize, f.ArmUnlessStopping) {
		t.Fatal("armed without an answer")
	}
	want := slices.Repeat([]time.Duration{h.every}, imageInfoTries-1)
	want = append(want, h.later, h.later)
	if !slices.Equal(waits, want) || asked.Load() != int64(len(want)) {
		t.Fatalf("waited %v over %d questions, want %v", waits, asked.Load(), want)
	}
}

// An engine other than the pinned one is no answer: just after an update the
// old helper may still be installed, and its pictures must not be stored
// under the new engine's name.
func TestArmingWaitsForThePinnedEngine(t *testing.T) {
	t.Parallel()
	h, asked := scriptedHelper(t, `{"status":"info","engine":"e-1"}`, `{"status":"info","engine":"e-1"}`, `{"status":"info","engine":"e-2"}`)
	h.engine = "e-2"
	f := newFakeCacheEdge()
	if !armEdgeImageResize(t.Context(), imagesEnv(), h, f.EnableImageResize, f.ArmUnlessStopping) || len(f.images) != 1 || f.images[0].Engine.Engine != "e-2" {
		t.Fatalf("armed with %+v after %d question(s)", f.images, asked.Load())
	}
	if n := asked.Load(); n != 3 {
		t.Fatalf("asked %d times, want 3", n)
	}
	old, oldAsked := scriptedHelper(t, `{"status":"info","engine":"e-1"}`)
	old.engine = "e-2"
	if armed, f := armUntilAsked(t, old, oldAsked, imageInfoTries+2); armed || len(f.images) != 0 {
		t.Fatalf("armed on the old engine: %+v", f.images)
	}
}

// A build that pins no helper arms nothing, and never asks.
func TestArmingWithoutAPublishedHelperStaysOff(t *testing.T) {
	t.Parallel()
	h, asked := scriptedHelper(t, `{"status":"info","engine":"e-1"}`)
	h.unpublished = "no helper"
	f := newFakeCacheEdge()
	if armEdgeImageResize(t.Context(), imagesEnv(), h, f.EnableImageResize, f.ArmUnlessStopping) || len(f.images) != 0 || asked.Load() != 0 {
		t.Fatalf("%d arming(s), %d question(s)", len(f.images), asked.Load())
	}
}

// The box's helper wants exactly the pinned engine, and none when this build
// pins none.
func TestBoxImageHelperWantsThePin(t *testing.T) {
	t.Parallel()
	h := boxImageHelper()
	pin, ok := imagehelper.For(runtime.GOOS + "-" + runtime.GOARCH)
	switch {
	case ok && (h.engine != pin.Engine() || h.unpublished != ""):
		t.Fatalf("pinned %s; the box wants %q (unpublished %q)", pin.Engine(), h.engine, h.unpublished)
	case !ok && (h.engine != "" || h.unpublished == ""):
		t.Fatalf("nothing pinned; the box wants %q (unpublished %q)", h.engine, h.unpublished)
	}
	if h.sock != imageHelperSocket || h.every != imageInfoEvery || h.later != imageInfoLater {
		t.Fatalf("box helper %+v", h)
	}
}

// A helper whose connections are all taken, by the workers a previous agent
// left, is asked again.
func TestArmingAsksARefusingHelperAgain(t *testing.T) {
	t.Parallel()
	h, asked := scriptedHelper(t, "", "", `{"status":"info","engine":"e-1"}`)
	f := newFakeCacheEdge()
	if !armEdgeImageResize(t.Context(), imagesEnv(), h, f.EnableImageResize, f.ArmUnlessStopping) || len(f.images) != 1 || f.images[0].Engine.Engine != "e-1" {
		t.Fatalf("armed with %+v after %d question(s)", f.images, asked.Load())
	}
}

// A secrets key that does not parse would open no image key: images stay off
// rather than refuse every signed URL.
func TestArmingRefusesABadSecretsKey(t *testing.T) {
	t.Parallel()
	h, asked := scriptedHelper(t, `{"status":"info","engine":"e-1"}`)
	f := newFakeCacheEdge()
	if armEdgeImageResize(t.Context(), imagesEnv("CARLOS_SECRETS_KEY", "not a key"), h, f.EnableImageResize, f.ArmUnlessStopping) || len(f.images) != 0 || asked.Load() != 0 {
		t.Fatalf("%d arming(s), %d question(s)", len(f.images), asked.Load())
	}
}

// The edge's jobs refuse a socket reached by another name than its listener's,
// so the arming does too, whatever the helper behind it would answer.
func TestArmingRefusesASocketJobsWouldRefuse(t *testing.T) {
	t.Parallel()
	h, asked := scriptedHelper(t, `{"status":"info","engine":"e-1"}`)
	link := filepath.Join(helperDir(t), "link.sock")
	if err := os.Symlink(h.sock, link); err != nil {
		t.Fatal(err)
	}
	h.sock = link
	f := newFakeCacheEdge()
	// The arming waits for a socket it can use for as long as the agent
	// runs; this agent runs for a moment, many questions' worth.
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	// The dial connects before it compares the listener's path, so the
	// helper counts each attempt; none of them may arm.
	if armEdgeImageResize(ctx, imagesEnv(), h, f.EnableImageResize, f.ArmUnlessStopping) || len(f.images) != 0 {
		t.Fatalf("armed on a socket no job can use, after %d question(s)", asked.Load())
	}
}

// A shutdown ends the arming: before the first question, and between two.
func TestArmingStopsWithTheEdge(t *testing.T) {
	t.Parallel()
	h, asked := scriptedHelper(t, "", `{"status":"info","engine":"e-1"}`)
	f := newFakeCacheEdge()
	f.stop()
	if armEdgeImageResize(t.Context(), imagesEnv(), h, f.EnableImageResize, f.ArmUnlessStopping) || asked.Load() != 0 {
		t.Fatalf("%d question(s) after the shutdown began", asked.Load())
	}
	f = newFakeCacheEdge()
	stopAfterOne := func(fn func()) bool {
		if asked.Load() == 1 {
			f.stop()
		}
		return f.ArmUnlessStopping(fn)
	}
	if armEdgeImageResize(t.Context(), imagesEnv(), h, f.EnableImageResize, stopAfterOne) || asked.Load() != 1 || len(f.images) != 0 {
		t.Fatalf("%d question(s), %d arming(s) with the shutdown between two", asked.Load(), len(f.images))
	}
}

// The agent's end ends the wait between two questions.
func TestArmingStopsWithTheAgent(t *testing.T) {
	t.Parallel()
	h, asked := scriptedHelper(t, "")
	h.every = time.Hour
	ctx, cancel := context.WithCancel(t.Context())
	armed := make(chan bool, 1)
	go func() {
		f := newFakeCacheEdge()
		armed <- armEdgeImageResize(ctx, imagesEnv(), h, f.EnableImageResize, f.ArmUnlessStopping)
	}()
	waitFor(t, "the first question", func() bool { return asked.Load() == 1 })
	cancel()
	if <-armed {
		t.Fatal("armed after the agent's end")
	}
}

// A worker that answers and is slow to exit does not keep the box from
// arming, and does not hold the arming past its bound.
func TestAskImageHelperTakesASlowExit(t *testing.T) {
	t.Parallel()
	sock := filepath.Join(helperDir(t), "img.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		_, _ = imagewire.ReadRequest(conn)
		_ = imagewire.WriteReply(conn, imagewire.Reply{Status: imagewire.StatusInfo, Engine: "e-1"}, nil)
		<-stop
	}()
	t.Cleanup(func() { close(stop); ln.Close(); <-done })
	rep, err := askImageHelper(t.Context(), sock, time.Minute, 50*time.Millisecond)
	if err != nil || rep.Engine != "e-1" {
		t.Fatalf("%+v, %v", rep, err)
	}
}

func TestCountLiveUnitsTakesOnlyItsOwn(t *testing.T) {
	t.Parallel()
	out := strings.Join([]string{
		"carlos-image@0-1234-999.service loaded active running carlos image worker",
		"carlos-image@1-1235-999.service loaded deactivating stop-sigterm carlos image worker",
		"carlos-image@2-1236-999.service loaded failed failed carlos image worker",
		"carlos-dbread@3-1237-999.service loaded active running carlos db-read worker",
		"",
	}, "\n")
	if n := countLiveUnits(out, "carlos-image@"); n != 2 {
		t.Fatalf("counted %d image workers, want 2", n)
	}
}
