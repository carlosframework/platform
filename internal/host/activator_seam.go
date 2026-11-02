package host

import (
	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/edge"
)

// The activator is the edge's hibernation seam, including the held-leg
// methods; this fails to compile if the two drift apart.
var _ edge.Activator = (*activator.Service)(nil)
