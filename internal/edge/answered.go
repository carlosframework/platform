package edge

import (
	"context"
	"net/http"
)

// answeredKey carries the flag the edge attaches so it can tell a 503 the
// activator wrote on the wake path from one the upstream returned. The
// wake failure already reaches the member as a platform log error
// (emitEvent, logsink.go); the edge must not also file it as an edge
// error (spec 2026-09-07 §3.2, "exactly once").
//
// The flag lives HERE, in the edge, rather than in the activator, because
// the import direction between the two is already fixed the other way:
// internal/activator imports internal/edge (backend_exec.go, for
// edge.Cache and edge.ListenControl) while the edge reaches the activator
// only through the Activator interface (activator.go's doc: "internal/edge
// is deliberately not" imported). So the activator calls edge.MarkAnswered
// before each of its four wake-path 503s; putting these two functions in
// the activator instead would be an import cycle.
type answeredKey struct{}

// WithAnswerFlag returns r carrying a fresh flag and the flag itself.
func WithAnswerFlag(r *http.Request) (*http.Request, *bool) {
	f := new(bool)
	return r.WithContext(context.WithValue(r.Context(), answeredKey{}, f)), f
}

// MarkAnswered sets the flag when r carries one; a no-op otherwise — so the
// activator can call it unconditionally, including on the paths (a
// non-hibernating route, a direct unit test) where the edge attached none.
func MarkAnswered(r *http.Request) {
	if f, ok := r.Context().Value(answeredKey{}).(*bool); ok {
		*f = true
	}
}
