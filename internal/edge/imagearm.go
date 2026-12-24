package edge

import (
	"context"
	"log"
	"time"

	"github.com/carlosframework/platform/internal/imagewire"
)

// ImageResizeConfig is what a box needs to resize images (edge image resize
// spec §8, §9). Every field but Rates is required.
type ImageResizeConfig struct {
	// Helper is the image helper's socket.
	Helper string
	// Slots is how many helper jobs run at once (imagewire.SlotsFrom).
	Slots int
	// Rates is how fast one app may start jobs (ImageRatesFrom). Zero is the
	// defaults.
	Rates ImageRates
	// Open opens an app's sealed image key.
	Open ImageKeyOpener
	// Units counts the helper's workers (newImageAdmission).
	Units func(context.Context) (int, error)
	// Engine is the helper's answer to imagewire.OpInfo.
	Engine imagewire.Reply
}

// imageState is a box's armed image resizing. Nil on Edge means unarmed.
type imageState struct {
	admit  *imageAdmission
	keys   *imageKeyCache
	helper imageHelper
	engine imagewire.Reply
	flight flight[imageOutcome]
}

// EnableImageResize arms image resizing, on an edge whose asset cache is
// armed (variants live in its store); a config that lacks something leaves
// it off. Only the first call that arms counts: there is one admission for
// the life of the process, because two would each admit jobs to the box's
// slots (imageAdmission). A changed slot count, rate or helper takes a restart.
func (e *Edge) EnableImageResize(c ImageResizeConfig) {
	if c.Helper == "" || c.Slots < 1 || c.Open == nil || c.Units == nil || !imagewire.ValidEngine(c.Engine.Engine) || e.assets.Load() == nil {
		log.Printf("edge: image resizing stays off: it needs the asset cache, a helper, a slot and a way to open keys and count workers")
		return
	}
	first := false
	e.imagesOnce.Do(func() {
		first = true
		e.images.Store(&imageState{
			admit:  newImageAdmission(c.Slots, c.Rates, time.Now, c.Units),
			keys:   newImageKeyCache(c.Open),
			helper: unixHelper(c.Helper),
			engine: c.Engine,
		})
	})
	if !first {
		log.Printf("edge: image resizing is already on; a new setting takes a restart")
	}
}

// retainImageKeys drops the opened image keys no route row holds any more. A
// routes read that fails drops nothing.
func (e *Edge) retainImageKeys() {
	st := e.images.Load()
	if st == nil {
		return
	}
	routes, err := e.reg.List()
	if err != nil {
		e.logThrottled("image-keys-retain", "edge: image keys: reading the routes: "+err.Error())
		return
	}
	st.keys.retain(liveImageKeyIDs(routes))
}
