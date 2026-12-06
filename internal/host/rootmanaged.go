package host

import (
	"sync"

	"github.com/carlosframework/platform/internal/managedboot"
)

// loadRootManagedIdentity is a root process's read of this box's managed
// identity: managedboot.LoadIdentity from "/" down, every component opened
// without following a symlink and owned by uid 0 alone, so the service uid
// cannot create, replace or link what it reads. A var so a test can point
// it at a fake root; production always expects uid 0.
var loadRootManagedIdentity = func() (managedboot.Identity, bool, error) { return managedboot.LoadIdentity("/") }

type rootManagedAnswer struct {
	once    sync.Once
	managed bool
}

var rootManagedOnce = new(rootManagedAnswer)

// rootManagedBox reports whether this box is a managed box, read once per
// process. Only a present identity that passes every check says managed:
// ignoring a group marker is a relaxation, so it needs positive evidence.
// An identity that is there but fails its ownership or decode checks says
// not managed here (the marker keeps requiring an operator permit); the
// agent already refuses workloads on such a box.
func rootManagedBox() bool {
	a := rootManagedOnce
	a.once.Do(func() {
		_, present, err := loadRootManagedIdentity()
		a.managed = present && err == nil
	})
	return a.managed
}

// liveBoxManaged is the managed/BYO answer for the live /etc's group
// marker: an agent process's own entry decision when it made one,
// otherwise root's identity read, taken by any non-agent process whatever
// its uid: bootstrap, system apply, channel install, the maintenance verbs,
// adopt. The walk demands uid 0 ownership regardless of the caller.
func liveBoxManaged() bool {
	if s := armedAgentStartup.Load(); s != nil {
		return s.join != nil
	}
	return rootManagedBox()
}
