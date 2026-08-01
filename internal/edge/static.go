package edge

// The static serving class (routes with Kind=="static"): channel-tracked file
// trees served at the edge. This file is a stub — Task A8 replaces it with
// the real handler (resolves the route's release-channel pointer, extracts
// the sha256-verified site tar into a cache dir, serves with http.FileServer
// semantics). Until then a static route answers 404, so the route can exist
// (and its cert can be minted) before the serving class lands.

import (
	"net/http"

	"github.com/carlosframework/platform/internal/registry"
)

func staticHandler(rt registry.Route) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "static serving not yet implemented", http.StatusNotFound)
	})
}
