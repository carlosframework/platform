package host

// The agent's half of the edge's sign-in revocation mirror (#852, plan
// Task 7; spec docs/superpowers/specs/2026-12-07-signin-gate-design.md
// §6.3). The edge builds and runs the mirror (edge.EnableStatic); the
// agent hands it every serial its fast tick reads, so a removal's serial
// bump reaches the mirror within one tick, and the mirror reads the serial
// itself only while the tick is busy.

import (
	"sync/atomic"

	"github.com/carlosframework/platform/internal/edge"
)

// armedSigninMirror is the in-process edge's sign-in mirror, stored by
// runAgent's edge ready hook; nil until then, and on an edge without
// static serving.
var armedSigninMirror atomic.Pointer[edge.SigninMirror]

// observeSigninSerial hands the mirror the tick's serial when read says the
// tick read it and the read succeeded: a held or failed read is not an
// observation. Called on every tick, before the full-pass clamp and
// runFull, as the managed-ready leg is.
func (d *fastDeps) observeSigninSerial(serial int64, read bool) {
	if !read || d.signinMirror == nil {
		return
	}
	d.signinMirror().ObserveSerial(serial) // nil-safe: no mirror, no-op
}
