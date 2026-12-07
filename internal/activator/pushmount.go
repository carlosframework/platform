package activator

import (
	"net/http"

	"github.com/carlosframework/platform/internal/pushsubmit"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// mountPush adds POST /v1/push to a control socket's mux when the backend
// has a pusher forwarder (platform push submission design, decision 1).
// controlMount calls it for both bind sites, beside the mail verb.
func (b *ExecBackend) mountPush(mux *http.ServeMux, rt registry.Route, tokenReader func() (string, error)) {
	if b.Push == nil {
		return
	}
	stamp := pushsubmit.Stamp{Account: release.RouteAccount(rt), App: rt.App, Host: rt.Host}
	pushsubmit.Mount(mux, stamp, tokenReader, b.Push, b.PushPaused)
}

// pushVar sets CARLOS_PUSH=submit when the control socket bound and the
// verb is mounted, and removes it otherwise, a tenant-supplied copy
// included (design decision 10). It follows the bind, not the pusher's
// health or the app's grant, which the agent cannot read: an instance of
// an ungranted app is told it may submit and is answered 403
// TOPIC_NOT_ALLOWED, a loud refusal rather than a silent drop.
func (b *ExecBackend) pushVar(childVars map[string]string, haveControl bool) map[string]string {
	if haveControl && b.Push != nil {
		return withVar(childVars, "CARLOS_PUSH", "submit")
	}
	return withoutVars(childVars, "CARLOS_PUSH")
}
