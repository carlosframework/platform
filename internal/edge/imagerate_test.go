package edge

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/carlosframework/platform/internal/imagewire"
)

// The rates one app's images are made at, which a box may set (edge image
// resize spec §9, discussion #2139).

func TestImageRatesFrom(t *testing.T) {
	t.Parallel()
	unsigned, signed := ImageRate{2, 10}, ImageRate{5, 20}
	for _, c := range []struct {
		value string
		want  ImageRate // zero: the setting's default
		bad   bool
	}{
		{value: ""},
		{value: " "},
		{value: "20/60", want: ImageRate{20, 60}},
		{value: " 20/60 ", want: ImageRate{20, 60}},
		{value: "1/1", want: ImageRate{1, 1}},
		{value: "1000/1000", want: ImageRate{1000, 1000}},
		{value: "0/5", bad: true},
		{value: "5/0", bad: true},
		{value: "60/20", bad: true},
		{value: "x", bad: true},
		{value: "20", bad: true},
		{value: "20/", bad: true},
		{value: "20/60/90", bad: true},
		{value: "2.5/60", bad: true},
		{value: "1001/1001", bad: true},
		{value: "20/1001", bad: true},
		{value: "-1/5", bad: true},
		{value: "+20/60", bad: true},
		{value: "20/+60", bad: true},
	} {
		// Each setting is read on its own: the other keeps its default.
		for _, name := range []string{"CARLOS_IMAGE_RATE_UNSIGNED", "CARLOS_IMAGE_RATE_SIGNED"} {
			want := ImageRates{Unsigned: unsigned, Signed: signed}
			set := &want.Unsigned
			if name == "CARLOS_IMAGE_RATE_SIGNED" {
				set = &want.Signed
			}
			if c.want != (ImageRate{}) {
				*set = c.want
			}
			got, bad := ImageRatesFrom(func(k string) string {
				if k == name {
					return c.value
				}
				return ""
			})
			if got != want {
				t.Errorf("%s=%q: %v, want %v", name, c.value, got, want)
			}
			if !c.bad {
				if len(bad) != 0 {
					t.Errorf("%s=%q: complained %q", name, c.value, bad)
				}
				continue
			}
			if len(bad) != 1 || !strings.Contains(bad[0], name) || !strings.Contains(bad[0], "using "+set.String()) {
				t.Errorf("%s=%q: complained %q, want one line naming it and %s", name, c.value, bad, set)
			}
		}
	}
}

func TestRaisedSignedImageRateLeavesUnsignedAlone(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		a, _ := ratedAdmission(t, 1, ImageRates{Signed: ImageRate{20, 60}})
		if n := imgDrainBucket(a, "abc/shop", true); n != 60 {
			t.Errorf("%d signed jobs at once, want the 60 set", n)
		}
		if n := imgDrainBucket(a, "abc/shop", false); n != 10 {
			t.Errorf("%d unsigned jobs at once, want the default 10", n)
		}
		imgPass(time.Second)
		if n := imgDrainBucket(a, "abc/shop", true); n != 20 {
			t.Errorf("%d signed jobs after a second, want the 20 set", n)
		}
		if n := imgDrainBucket(a, "abc/shop", false); n != 2 {
			t.Errorf("%d unsigned jobs after a second, want the default 2", n)
		}
	})
}

// TestImageSweepUsesTheBoxesRates: a bucket is dropped only when it is full under
// the box's own numbers. At 1 a second and a burst of 1000, a minute refills
// 60 of the 1000 taken; under the default numbers it would look full, and
// dropping it would hand the app a new 1000.
func TestImageSweepUsesTheBoxesRates(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		a, _ := ratedAdmission(t, 1, ImageRates{Signed: ImageRate{1, 1000}})
		if n := imgDrainBucket(a, "abc/shop", true); n != 1000 {
			t.Fatalf("%d signed jobs at once, want the 1000 set", n)
		}
		imgPass(time.Minute)
		if n := imgDrainBucket(a, "abc/shop", true); n != 60 {
			t.Errorf("%d signed jobs after the sweep's minute, want 60", n)
		}
		imgPass(1000 * time.Second)
		imgTake(t, a, "abc/blog", true)(true)
		if len(a.buckets) != 1 {
			t.Errorf("%d buckets kept, want only the one in use", len(a.buckets))
		}
	})
}

// TestRaisedImageRateKeepsTheHalfShare: an app let far past the default burst has
// every slot and 30 more requests waiting. The next free slots still go to
// another app that waits, until the first is down to its half.
func TestRaisedImageRateKeepsTheHalfShare(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		a, _ := ratedAdmission(t, 4, ImageRates{Signed: ImageRate{1000, 1000}})
		var held []func(bool)
		for range 4 {
			held = append(held, imgTake(t, a, "abc/busy", true))
		}
		for i := range 30 {
			if w := imgWait(t, context.Background(), a, "abc/busy", true); w.answered() {
				t.Fatalf("the busy app's waiting request %d was answered", i+1)
			}
		}
		for i := range 2 {
			w := imgWait(t, context.Background(), a, "abc/shop", true)
			held[i](true)
			if !w.has() {
				t.Fatalf("the other app's request %d did not get the free slot: %s", i+1, a.state())
			}
		}
		if got := a.state(); got != "4 in use map[abc/busy:2 abc/shop:2], 30 waiting, draining false" {
			t.Error(got)
		}
	})
}

// TestRaisedImageRateLeavesWaitingPlaces: however fast a box lets one app
// ask, it holds half the waiting places and no more, so another app still gets
// a place, and its turn.
func TestRaisedImageRateLeavesWaitingPlaces(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		a, _ := ratedAdmission(t, 2, ImageRates{Signed: ImageRate{20, 60}})
		hold := imgTake(t, a, "abc/busy", true)
		imgTake(t, a, "abc/busy", true)
		if n := imgFlood(t, a, "abc/busy", true, 40); n != 32 { // of its 60 tokens
			t.Fatalf("the busy app has %d waiting, want 32", n)
		}
		w := imgWait(t, context.Background(), a, "abc/shop", true)
		if w.answered() {
			t.Fatal("the other app got no waiting place")
		}
		hold(true)
		if !w.has() {
			t.Fatalf("the other app did not get the free slot: %s", a.state())
		}
		// A place the busy app gives up is its own to take again.
		w.release(true)
		if got := a.state(); got != "2 in use map[abc/busy:2], 31 waiting, draining false" {
			t.Fatal(got)
		}
		if w := imgWait(t, context.Background(), a, "abc/busy", true); w.answered() {
			t.Fatal("the busy app was refused with 31 waiting")
		}
	})
}

// TestImageWaitingPlacesAreSharedByKind: an app's signed and unsigned
// requests share its 32 waiting places. Both its buckets have tokens left
// when the 33rd is refused, whichever kind it is.
func TestImageWaitingPlacesAreSharedByKind(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		a, _ := ratedAdmission(t, 2, ImageRates{Unsigned: ImageRate{20, 60}, Signed: ImageRate{20, 60}})
		for range 2 {
			imgTake(t, a, "abc/busy", true)
		}
		for _, signed := range []bool{true, false} {
			if n := imgFlood(t, a, "abc/busy", signed, 16); n != 16 {
				t.Fatalf("signed %v: %d of 16 wait, want all", signed, n)
			}
		}
		for _, signed := range []bool{true, false} {
			if w := imgWait(t, context.Background(), a, "abc/busy", signed); !w.answered() || w.ok {
				t.Errorf("signed %v: the 33rd was not refused at once: %s", signed, a.state())
			}
		}
		if w := imgWait(t, context.Background(), a, "abc/shop", true); w.answered() {
			t.Error("the other app got no waiting place")
		}
	})
}

// TestDefaultImageRatesQueueOneBurst: at the default rates a burst from one
// app, both buckets of it, waits whole, as the buckets end before its places
// do.
func TestDefaultImageRatesQueueOneBurst(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		a, _ := readyAdmission(t, 2)
		for range 2 {
			imgTake(t, a, "abc/busy", true)
		}
		if n := imgFlood(t, a, "abc/busy", true, 100) + imgFlood(t, a, "abc/busy", false, 100); n != 28 {
			t.Errorf("%d waiting, want 28: the two bursts less the two that run", n)
		}
	})
}

// imgFlood asks n times for app, all at once, and says how many wait.
func imgFlood(t *testing.T, a *imageAdmission, app string, signed bool, n int) (waiting int) {
	t.Helper()
	for range n {
		if w := imgWait(t, context.Background(), a, app, signed); !w.answered() {
			waiting++
		}
	}
	return waiting
}

// TestEnableImageResizeTakesTheRates: the config's rates are the admission's,
// and a config with none has today's.
func TestEnableImageResizeTakesTheRates(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		rates            ImageRates
		signed, unsigned string
	}{
		{ImageRates{}, "5 20", "2 10"},
		{ImageRates{Unsigned: ImageRate{3, 30}, Signed: ImageRate{20, 60}}, "20 60", "3 30"},
	} {
		e := &Edge{}
		e.assets.Store(&assetState{store: openLAStore(t), now: time.Now})
		e.EnableImageResize(ImageResizeConfig{Helper: "/none.sock", Slots: 1, Rates: c.rates, Open: (&imgOpener{}).open,
			Units: (&imgUnits{}).count, Engine: imagewire.Reply{Status: imagewire.StatusInfo, Engine: "stub-1"}})
		a := e.images.Load().admit
		if signed, unsigned := imgLimits(a, true), imgLimits(a, false); signed != c.signed || unsigned != c.unsigned {
			t.Errorf("%+v: signed %s, unsigned %s", c.rates, signed, unsigned)
		}
		waitUntil(t, "the starting drain to end", func() bool { return !a.isDraining() })
	}
}

// imgLimits is a's rate and burst for one kind of request.
func imgLimits(a *imageAdmission, signed bool) string {
	rate, burst := a.rates.limits(signed)
	return fmt.Sprint(rate, burst)
}
