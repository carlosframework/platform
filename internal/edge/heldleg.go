package edge

import "context"

// HeldLeg is one upstream leg of an edge-held event stream, admitted by the
// activator (edge-held streams spec §3.2). Context is derived from the
// admitting request's context and is cancelled by the activator, under its
// lock, when the instance stops or the generation the leg was admitted on
// stops being current. Done deregisters the leg when it ends; it is safe to
// call more than once.
type HeldLeg interface {
	Context() context.Context
	Done()
}
