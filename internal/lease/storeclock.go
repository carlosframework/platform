package lease

import (
	"errors"
	"sync"
	"time"

	awsmiddleware "github.com/aws/aws-sdk-go-v2/aws/middleware"
	"github.com/aws/smithy-go/middleware"
)

// Storage generations retirement (spec 2026-11-12 §8; Task 11c, 8a3d302
// for Paul) reads no box clock. Every time it compares is the store's:
//
//   - head.json's times (created_by.at, each history entry's created_at and
//     ended_at) and the trim at the switch come from the holder's store
//     clock (storeClock): the Date header of its latest lock write (the
//     acquire's, then each renewal's), plus the local monotonic time since
//     it arrived. A box wall clock that is off moves nothing; only the
//     interval since the store's last answer is measured locally.
//   - retirement's now (the abandoned-age cutoff) is the Date header of the
//     switch's own head.json PUT (Take.SwitchedAt);
//   - the ages it judges are object LastModified, the store's.
//
// head.json cannot hold the Date of the PUT that writes it, so its times
// come from the store clock, a moment before that Date: the trim it
// decides is then never later than the one retirement's now would decide,
// and retirement deletes only what that trim dropped.

// boxNow is this box's wall clock, for what is the box's own business (a
// release marker's At, the acquire table's now). Retirement and the trim
// never read it (TestRetirementReadsNoBoxClock); a test moves it to show
// that a box clock that is off moves nothing there.
var boxNow = time.Now

// ErrNoStoreTime is a storage-generations step that needs the store's time
// and has none: the store sent no usable Date header. It is never replaced
// by the box's clock.
var ErrNoStoreTime = errors.New("lease: the store gave no time (no Date header)")

// storeClock is the store's time as this holder last learned it: a Date
// header and the local monotonic instant it arrived.
type storeClock struct {
	mu   sync.Mutex
	at   time.Time // the store's Date; zero when none was seen
	mono time.Time // time.Now() when it arrived: only its monotonic reading is used
}

// observe records a response's Date, at (the zero time records nothing).
func (c *storeClock) observe(at time.Time) {
	if at.IsZero() {
		return
	}
	mono := time.Now()
	c.mu.Lock()
	c.at, c.mono = at.UTC(), mono
	c.mu.Unlock()
}

// observeMetadata records the Date the SDK parsed from a response
// (awsmiddleware.GetServerTime); none records nothing.
func (c *storeClock) observeMetadata(md middleware.Metadata) {
	if at, ok := awsmiddleware.GetServerTime(md); ok {
		c.observe(at)
	}
}

// adopt takes o's last Date and its arrival instant, unless c already
// holds a later one (a renewal that landed first).
func (c *storeClock) adopt(o *storeClock) {
	o.mu.Lock()
	at, mono := o.at, o.mono
	o.mu.Unlock()
	if at.IsZero() {
		return
	}
	c.mu.Lock()
	if c.at.IsZero() || at.After(c.at) {
		c.at, c.mono = at, mono
	}
	c.mu.Unlock()
}

// now is the store's time now: the last Date plus the monotonic time
// since. ErrNoStoreTime when no Date was ever seen.
func (c *storeClock) now() (time.Time, error) {
	c.mu.Lock()
	at, mono := c.at, c.mono
	c.mu.Unlock()
	if at.IsZero() {
		return time.Time{}, ErrNoStoreTime
	}
	return at.Add(time.Since(mono)).UTC(), nil
}

// last is the Date c last recorded, as it was sent (no local time added):
// the zero time when none was seen.
func (c *storeClock) last() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}
