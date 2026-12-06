package host

import (
	"time"

	"github.com/carlosframework/platform/internal/edge"
)

// beginAgent is RunAgent's first step. It takes the public listeners
// systemd passed from carlos-edge.service's file-descriptor store (hub HA
// S4) before anything else: they arrive as descriptors 3 and on without
// close-on-exec, so a child that startup work started first would keep
// the public sockets, and closing the agent's copies later would not take
// them back. Taken, they are close-on-exec copies, which runAgent hands to
// the edge (edge.WithInheritedListeners). Then it marks the instant every
// startup timing line is measured from (markAgentStart).
func beginAgent(now time.Time) *edge.InheritedListeners {
	l := edge.TakeInheritedListeners()
	markAgentStart(now)
	return l
}
