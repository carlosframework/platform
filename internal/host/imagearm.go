package host

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"runtime"
	"time"

	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/imagewire"
	"github.com/carlosframework/platform/internal/unixdial"
)

const (
	// imageHelperSocket is the image helper's socket (edge image resize spec
	// §8). systemd holds it, and starts one worker for each connection.
	imageHelperSocket = "/run/carlos/image/helper.sock"
	// imageInfoTimeout bounds one question to the helper, from the dial to
	// the answer, and imageInfoExit the worker's exit after it.
	imageInfoTimeout = 2 * time.Second
	imageInfoExit    = time.Second
	// imageInfoTries is how often the helper is asked before the box gives
	// up, imageInfoEvery apart: long enough for the workers a previous agent
	// left, which may hold every connection the socket allows, to run out
	// their job (imagewire.JobTimeout) and exit.
	imageInfoTries = 4
	imageInfoEvery = 5 * time.Second
)

// imageResizeArmed reports whether this box asks to resize images:
// CARLOS_IMAGE_RESIZE=1, on a box with the asset cache, which holds the
// sources and the copies.
func imageResizeArmed(getenv func(string) string) bool {
	return getenv("CARLOS_IMAGE_RESIZE") == "1" && assetCacheArmed(getenv)
}

// imageHelper is the box's image helper as the arming sees it: its socket,
// the count of its workers, and the wait between two questions.
type imageHelper struct {
	sock  string
	units func(context.Context) (int, error)
	every time.Duration
}

// boxImageHelper is the helper the platform's units run.
func boxImageHelper() imageHelper {
	return imageHelper{sock: imageHelperSocket, units: imageWorkerUnits, every: imageInfoEvery}
}

// armEdgeImageResize turns image resizing on (enable, the edge's
// EnableImageResize) when the box asks for it and its helper says which
// engine it runs. The caller has armed the asset cache. Anything that keeps
// it off is logged once, and requests for resized images then go to the app
// as on a box that does not ask; a box whose helper is not installed is one
// of those. It may wait for the helper, until ctx ends, so it runs off the
// serving path. The handoff runs through handoff, the edge's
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
	var engine imagewire.Reply
	for try := 1; ; try++ {
		if !handOff(handoff, func() {}) {
			return false
		}
		if engine, err = askImageHelper(ctx, h.sock, imageInfoTimeout, imageInfoExit); err == nil {
			break
		}
		if try == imageInfoTries || errors.Is(err, fs.ErrNotExist) {
			log.Printf("agent: image resizing off: image helper: %v", err)
			return false
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(h.every):
		}
	}
	slots := imagewire.SlotsFrom(getenv, runtime.NumCPU())
	if !handOff(handoff, func() {
		enable(edge.ImageResizeConfig{Helper: h.sock, Slots: slots, Open: open, Units: h.units, Engine: engine})
	}) {
		return false
	}
	log.Printf("agent: image resizing armed (engine %s, %d at once)", engine.Engine, slots)
	return true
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
