package console

import "context"

// The restore origin (instance restore #658, spec §4 stage 2 item 3). An
// allocation carries restore_origin when the create that began it was a
// plain create through the instance door (handleAPIInstanceCreate, with no
// `from` and no import) and, at its own mark step, lifetimes were on, the
// history's mode read active, and the mark was fresh: this create wrote it.
// A restore checks for that row before it will bring the hostname back.
//
// Only the instance door's plain create sets the flag below, on the context
// it hands the lifetime create core, and only for that one call. Every other
// caller of the core (the seed and import doors, the attach door, the demo
// writers, the sibling-label undo) and recovery never set it, so their
// allocations never carry an origin, whatever their record looks like.

type originEligibleKey struct{}

// withOriginEligible marks ctx as the instance door's plain create, the one
// create that may record a restore origin.
func withOriginEligible(ctx context.Context) context.Context {
	return context.WithValue(ctx, originEligibleKey{}, true)
}

// originEligible reports whether ctx came through withOriginEligible.
func originEligible(ctx context.Context) bool {
	v, _ := ctx.Value(originEligibleKey{}).(bool)
	return v
}
