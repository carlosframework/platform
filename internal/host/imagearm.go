package host

import (
	"context"
	"fmt"
	"io"
	"log"
	"runtime"
	"time"

	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/imagehelper"
	"github.com/carlosframework/platform/internal/imagewire"
	"github.com/carlosframework/platform/internal/unixdial"
)

const (
	// imageHelperSocket is the image helper's socket (edge image resize spec
	// §8). systemd holds it, and starts one worker for each connection.
	imageHelperSocket = "/run/carlos-image/helper.sock"
	// imageInfoTimeout bounds one question to the helper, from the dial to
	// the answer, and imageInfoExit the worker's exit after it.
	imageInfoTimeout = 2 * time.Second
	imageInfoExit    = time.Second
	// imageInfoTries is how often the helper is asked imageInfoEvery apart,
	// long enough for the workers a previous agent left, which may hold every
	// connection the socket allows, to run out their job
	// (imagewire.JobTimeout) and exit. After that it is asked every
	// imageInfoLater for as long as the agent runs: carlos-image-ensure
	// fetches the helper while the agent starts, so on a box that asks the
	// file may come minutes after it (plan 2, Task 6).
	imageInfoTries = 4
	imageInfoEvery = 5 * time.Second
	imageInfoLater = time.Minute
)

// imageResizeArmed reports whether this box asks to resize images:
// CARLOS_IMAGE_RESIZE=1, on a box with the asset cache, which holds the
// sources and the copies.
func imageResizeArmed(getenv func(string) string) bool {
	return getenv("CARLOS_IMAGE_RESIZE") == "1" && assetCacheArmed(getenv)
}

// imageHelper is the box's image helper as the arming sees it: its socket,
// the count of its workers, the waits between two questions (every for the
// first imageInfoTries, later after them), and the engine it must answer
// with. An empty engine takes any valid one; only tests leave it empty.
type imageHelper struct {
	sock         string
	units        func(context.Context) (int, error)
	every, later time.Duration
	// pause waits between two questions; nil is a timer. A seam for tests.
	pause  func(ctx context.Context, d time.Duration) bool
	engine string
	// unpublished is why no helper is expected: this build pins none for
	// the box's platform. A box that asks then arms nothing, and says so.
	unpublished string
}

// boxImageHelper is the helper the platform's units run: the pinned one,
// as carlos-image-ensure installs it.
func boxImageHelper() imageHelper {
	h := imageHelper{sock: imageHelperSocket, units: imageWorkerUnits, every: imageInfoEvery, later: imageInfoLater}
	platform := runtime.GOOS + "-" + runtime.GOARCH
	if pin, ok := imagehelper.For(platform); ok {
		h.engine = pin.Engine()
	} else {
		h.unpublished = "this build pins no image helper for " + platform
	}
	return h
}

// armEdgeImageResize turns image resizing on (enable, the edge's
// EnableImageResize) when the box asks for it and its helper answers with
// the pinned engine. The caller has armed the asset cache. Until then
// requests for resized images go to the app, as on a box that does not ask.
// A helper that is missing, refuses, or answers with another engine (just
// after an update the old file may still be in place, and its pictures must
// not be stored under the new engine's name) is asked again: every h.every
// for imageInfoTries questions, then every h.later, until it answers or ctx
// ends. The first failure and the arming are logged, nothing in between. It
// runs off the serving path. The handoff runs through handoff, the edge's
// ArmUnlessStopping.
func armEdgeImageResize(ctx context.Context, getenv func(string) string, h imageHelper, enable func(edge.ImageResizeConfig), handoff func(func()) bool) bool {
	if !imageResizeArmed(getenv) {
		return false
	}
	open, err := newImageKeyOpener(getenv)
	if err != nil {
		log.Printf("agent: image resizing off: the box's secrets keys: %v", err)
		return false
	}
	if h.unpublished != "" {
		log.Printf("agent: image resizing off: %s", h.unpublished)
		return false
	}
	var engine imagewire.Reply
	for try := 1; ; try++ {
		if !handOff(handoff, func() {}) {
			return false
		}
		engine, err = askImageHelper(ctx, h.sock, imageInfoTimeout, imageInfoExit)
		if err == nil && h.engine != "" && engine.Engine != h.engine {
			err = fmt.Errorf("it runs engine %s, and this build pins %s", engine.Engine, h.engine)
		}
		if err == nil {
			break
		}
		if try == 1 {
			log.Printf("agent: image resizing waits for its helper: %v", err)
		}
		wait := h.every
		if try >= imageInfoTries {
			wait = h.later
		}
		if !h.wait(ctx, wait) {
			return false
		}
	}
	slots := imagewire.SlotsFrom(getenv, runtime.NumCPU())
	rates, badRates := edge.ImageRatesFrom(getenv)
	if !handOff(handoff, func() {
		enable(edge.ImageResizeConfig{Helper: h.sock, Slots: slots, Rates: rates, Open: open, Units: h.units, Engine: engine})
	}) {
		return false
	}
	for _, bad := range badRates {
		log.Printf("agent: %s", bad)
	}
	log.Printf("agent: image resizing armed (engine %s, %d at once, new copies for one app %s unsigned and %s signed)", engine.Engine, slots, rates.Unsigned, rates.Signed)
	return true
}

// wait waits d between two questions, and reports false if ctx ends first.
func (h imageHelper) wait(ctx context.Context, d time.Duration) bool {
	if h.pause != nil {
		return h.pause(ctx, d)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// askImageHelper asks the helper on sock what it is. It waits for the worker
// to exit, as imagewire asks of the edge, but takes the answer of one that is
// slow to: the edge starts by waiting for every worker to be gone. It dials
// as the edge's jobs do, so a socket they would refuse does not arm the box.
func askImageHelper(ctx context.Context, sock string, timeout, exit time.Duration) (imagewire.Reply, error) {
	deadline := time.Now().Add(timeout)
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	conn, err := unixdial.Checked(ctx, nil, sock)
	if err != nil {
		return imagewire.Reply{}, err
	}
	defer conn.Close()
	if err := conn.SetDeadline(deadline); err != nil {
		return imagewire.Reply{}, err
	}
	if err := imagewire.WriteRequest(conn, imagewire.Request{V: imagewire.Version, Op: imagewire.OpInfo}, nil); err != nil {
		return imagewire.Reply{}, err
	}
	rep, err := imagewire.ReadReply(conn) // checks the engine's name
	if err != nil {
		return imagewire.Reply{}, err
	}
	if rep.Status != imagewire.StatusInfo {
		return imagewire.Reply{}, fmt.Errorf("answered %q when asked what it is", rep.Status)
	}
	if conn.SetReadDeadline(time.Now().Add(exit)) == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(conn, 1))
	}
	return rep, nil
}
