package console

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"strings"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/provision"
)

// handleAPIConfigEffective answers what one route's config resolves to and
// where each key comes from (#522, spec §4.4): the default bundle, the
// route's environment and the platform's overlay for its host, each with
// the version of the bytes read, merged by the box's own rules
// (appconfig.LoadHostLayers). This is how an owner sees a key it set in the
// default bundle overridden above it.
//
// The host is resolved only through this app's instance record, the same
// way the instance doors resolve one: a host the app has no record for
// (hand-routed, another app's, or no route at all) is the gate's own
// byte-identical 404, so this door cannot be used to learn which hosts
// exist elsewhere. The environment comes from that record, never from the
// caller.
//
// It is registered on a plain cliRoute, so a team credential never reaches
// it: a team reads its owned environment through the GET door and never
// sees the default bundle or an overlay, not even their versions (§4.8).
//
// It shows the stored layers only. What a box adds on top at run time (an
// exec instance's own env file, agent-owned control variables) is not in
// the bucket and so not here.
func (s *Server) handleAPIConfigEffective(w http.ResponseWriter, r *http.Request) {
	_, acct, app, ok := s.apiAccountApp(w, r)
	if !ok {
		return
	}
	host := strings.TrimSpace(r.URL.Query().Get("host"))
	if host == "" {
		jsonError(w, http.StatusBadRequest, "host is required")
		return
	}
	// Shape-checked before the key builder, for the instance GET's reason;
	// a host no record could carry is simply not one of this app's.
	if !provision.ValidHostShape(host) {
		http.NotFound(w, r)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), configStoreTimeout)
	defer cancel()
	rec, _, err := s.readRecord(ctx, acct.Sqid, app, host)
	if errors.Is(err, os.ErrNotExist) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		log.Printf("console: api config effective %s/%s: record: %v", acct.Sqid, app, err)
		jsonError(w, http.StatusBadGateway, "could not read the config — try again")
		return
	}
	hl, err := appconfig.LoadHostLayers(ctx, s.cfg.Releases, acct.Sqid, app, rec.Environment, host)
	if err != nil {
		log.Printf("console: api config effective %s/%s (%s): %v", acct.Sqid, app, configBundleName(rec.Environment), err)
		jsonError(w, http.StatusBadGateway, "could not read the config — try again")
		return
	}
	writeJSON(w, http.StatusOK, effectiveView(host, hl))
}

// effectiveView is the wire form of hl (spec §4.4). A layer that is no part
// of the merge has no entry at all rather than an empty one: the default
// for an owned environment, which never folds it in, and the environment
// for a route bound to none. An absent layer that IS part of the merge
// reads as version "none".
//
// Rows follow the GET door's rule for secrets: no envelope field exists to
// fill. A value appears only where LoadHostLayers set one (a plain var from
// the default or environment layer), so an overlay's plain value shows as
// its digest alone.
func effectiveView(host string, hl *appconfig.HostLayers) map[string]any {
	layers := map[string]any{
		"overlay": map[string]any{"version": hl.Overlay.Version},
	}
	if !hl.Owned {
		layers["default"] = map[string]any{"version": hl.Default.Version}
	}
	if hl.EnvName != "" {
		layers["environment"] = map[string]any{"name": hl.EnvName, "version": hl.Environment.Version}
	}
	vars := make([]map[string]any, 0, len(hl.Vars))
	for _, v := range hl.Vars {
		row := map[string]any{"key": v.Key, "kind": v.Kind, "digest": v.Digest, "from": v.From, "shadows": v.Shadows}
		if v.Kind == "env" && v.From != appconfig.FromOverlay {
			row["value"] = v.Value
		}
		vars = append(vars, row)
	}
	return map[string]any{
		"host":        host,
		"environment": hl.EnvName,
		"owned":       hl.Owned,
		"layers":      layers,
		"vars":        vars,
	}
}
