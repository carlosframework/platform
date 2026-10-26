package lease

import (
	"fmt"
	"os"
	"sync/atomic"

	"github.com/carlosframework/platform/internal/hafresh"
)

// self is the box this process acquires leases for, nil until SetSelf.
var self atomic.Pointer[hafresh.Self]

// SetSelf names the box every lock this process writes from now on
// belongs to. The agent calls it once at startup (agentEntry), and again
// when an instance id it could not read then arrives. Safe to call at any
// time from any goroutine; a lease already held keeps the owner it was
// acquired with.
func SetSelf(s hafresh.Self) { self.Store(&s) }

// CurrentSelf is the box SetSelf last named, the zero Self before it: the
// identity the keep decision compares a release marker with, the same one
// every lock this process writes from now on names.
func CurrentSelf() hafresh.Self {
	if s := self.Load(); s != nil {
		return *s
	}
	return hafresh.Self{}
}

// currentOwner is the owner a lock written now carries: the box format
// (hafresh.OwnerFor) once SetSelf has named the box. Before that, and in
// any process other than the agent (the console, a CLI), a legacy lock
// keeps litestream's own host:pid owner, since only the agent knows the
// box's reference. An HA owner is always the box format.
func currentOwner(ha bool) string {
	s := self.Load()
	if s == nil {
		if !ha {
			return legacyOwner()
		}
		s = &hafresh.Self{}
	}
	return hafresh.OwnerFor(*s, os.Getpid(), ha)
}

// legacyOwner is what litestream's NewLeaser names a lease's owner.
func legacyOwner() string {
	if h, _ := os.Hostname(); h != "" {
		return fmt.Sprintf("%s:%d", h, os.Getpid())
	}
	return fmt.Sprintf("pid-%d", os.Getpid())
}
