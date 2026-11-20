package console

// The platform-host door (platform accounts spec §6.3, plan D3):
// POST /api/cli/apps/{account}/{app}/platform-host gives a static app its
// first host, <app>.<sqid>.<apps-domain>, for a Publish credential. A person
// gets that host from `carlos deploy --kind static` through the
// instances-manifest door and then the create door; the manifest door stays
// person-only (policyDoors pins it), so a service credential's deploy comes
// here instead.
//
// The door performs no write of its own (Astra r1-4). It hands the
// instance-create handler a body it builds itself (the host, kind static,
// and the caller's channel and message: nothing else is the caller's to
// choose) and, when the app has no instances manifest, a default manifest
// in memory through the request's context. Every write is then the create
// handler's, after its own refusals (the service control-plane refusal,
// lifetimes, the host suffix, the caps) and under its own locks: a refused
// request leaves the manifest, the audit trail and control/serial as they
// were. No manifest is written at all: reconcile serves a record whose app
// has none ("the manifest only governs the API door", provision/reconcile.go),
// as it always has for the domains door's static first route.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// defaultManifestKey carries the platform-host door's in-memory manifest to
// instanceManifest, its only reader (TestDefaultManifestKeyIsReadOnlyByInstanceManifest).
type defaultManifestKey struct{}

// defaultManifest is the value under defaultManifestKey: the manifest, and
// the app incarnation the door's own gate admitted before it read the row
// that manifest binds (haManifestBinding: a born-HA app's pool and region).
type defaultManifest struct {
	m        *provision.Manifest
	admitted copiesAdmission
}

// withDefaultManifest is ctx carrying m as the manifest instanceManifest
// answers when the app has none in the bucket, bound to the incarnation in
// admitted. handleAPIPlatformHost is its only caller.
func withDefaultManifest(ctx context.Context, m *provision.Manifest, admitted copiesAdmission) context.Context {
	return context.WithValue(ctx, defaultManifestKey{}, defaultManifest{m: m, admitted: admitted})
}

// admitDefaultManifest is instanceManifest's answer for the door's default
// manifest (Astra r1 on Task 12): d.m only when the app under the name is
// still the incarnation the door read it from. That means the create
// handler's own admission (captured by its gate, and the one its locks check
// later) and the live row now must both be that incarnation. An app trashed,
// purged and recreated under the same name since the door's read is another
// app, and the binding read from the old row is not its policy: the stdlib
// 404, the family's answer for an app that is not there, with nothing
// written. A row that cannot be read is the manifest read's own 502. It
// writes the refusal itself; ok=false means it did.
func (s *Server) admitDefaultManifest(ctx context.Context, w http.ResponseWriter, acct *Account, app string, d defaultManifest) (*provision.Manifest, bool) {
	create, present := ctx.Value(copiesAdmissionKey{}).(copiesAdmission)
	inc, live, err := s.store.AppIncarnationContext(ctx, acct.ID, app)
	if err != nil {
		log.Printf("console: platform host %s/%s: read the app's incarnation: %v", acct.Sqid, app, err)
		jsonError(w, http.StatusBadGateway, "could not read instance settings")
		return nil, false
	}
	read := d.admitted
	same := func(a copiesAdmission) bool {
		return a.valid && a.captureErr == nil && a.account == acct.ID && a.app == app && a.incarnation == read.incarnation
	}
	if !present || !same(read) || !same(create) || !live || inc != read.incarnation {
		http.NotFound(w, nil) // it reads nothing from the request
		return nil, false
	}
	return d.m, true
}

// platformHostRequest is the door's whole body: unknown fields are refused,
// so a caller cannot name a host, a kind or anything else.
type platformHostRequest struct {
	Channel string `json:"channel"`
	Message string `json:"message"`
}

// handleAPIPlatformHost answers POST .../platform-host with exactly the
// create door's answer. In order: the account and app (the family's
// byte-identical 404), the body (strict; the channel is required and
// checked as the enable door checks it), the channel's head (a head that is
// not a static site is refused, and one that cannot be read refuses too),
// the platform domain (instancesDomain) and the app's manifest
// (readEnableManifest, read-only: an absent one is the default, with a
// born-HA app's pool and regions bound in memory), then the create handler.
func (s *Server) handleAPIPlatformHost(w http.ResponseWriter, r *http.Request) {
	_, acct, app, ok := s.apiAccountApp(w, r)
	if !ok {
		return
	}
	var req platformHostRequest
	if !readJSONStrictLimit(w, r, &req, 8<<10) {
		return
	}
	if !release.ValidChannel(req.Channel) {
		jsonError(w, http.StatusBadRequest, "invalid channel name")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), instanceStoreTimeout)
	defer cancel()
	if ref := s.platformHostHeadRefusal(ctx, acct, app, req.Channel); ref != nil {
		jsonError(w, ref.Status, ref.Msg)
		return
	}
	domain, ref := s.instancesDomain(acct)
	if ref != nil {
		jsonError(w, ref.Status, ref.Msg)
		return
	}
	m, _, absent, ref := s.readEnableManifest(ctx, acct, app, domain)
	if ref != nil {
		writeHARefusal(w, ref)
		return
	}
	// A map of strings always marshals.
	body, _ := json.Marshal(map[string]string{
		"host": app + "." + m.Domain, "kind": "static", "channel": req.Channel, "message": req.Message,
	})
	createCtx := r.Context()
	if absent {
		// apiAccountApp captured the app's incarnation into r before the
		// manifest and row reads above; the default is bound to it.
		admitted, _ := r.Context().Value(copiesAdmissionKey{}).(copiesAdmission)
		createCtx = withDefaultManifest(createCtx, m, admitted)
	}
	if s.platformHostBeforeCreate != nil {
		s.platformHostBeforeCreate()
	}
	create := r.Clone(createCtx)
	create.Body = io.NopCloser(bytes.NewReader(body))
	create.ContentLength = int64(len(body))
	// apiAccountApp above already wrote this request's plan warnings; the
	// create handler's own gate would add each one a second time.
	create.Header.Del(planWarningsAccept)
	s.handleAPIInstanceCreate(w, create)
}

// platformHostHeadRefusal refuses a channel whose head is a release that is
// not a static site: the edge serves a static route only from a static
// release (internal/edge/static.go), so the host would be minted serving
// nothing. The create handler asks the reverse question only
// (staticHeadRefusal: an instance on a static head). A channel with nothing
// on it yet passes: a first deploy mints the host before it ships. A head
// that cannot be read refuses, at 502.
func (s *Server) platformHostHeadRefusal(ctx context.Context, acct *Account, app, channel string) *doorRefusal {
	head, err := s.readChannelHeadChecked(ctx, acct.Sqid, app, channel)
	switch {
	case err != nil:
		log.Printf("console: platform host %s/%s: read channel %s: %v", acct.Sqid, app, channel, err)
		return &doorRefusal{Status: http.StatusBadGateway, Msg: rootfsReleasesUnreadableMsg}
	case head != nil && head.Manifest.Kind != "static":
		return &doorRefusal{Status: http.StatusUnprocessableEntity,
			Msg: fmt.Sprintf(platformCopy["host.not_static"], channel, head.Version)}
	}
	return nil
}
