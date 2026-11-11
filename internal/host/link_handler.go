package host

// The home side of a linked deployment's channel (linked deployments spec
// §6.3, anti-goal 1): the handler the link loop serves over the link's
// tunnel. It is the guard that keeps Carloku from reaching anything at home
// but a published app.
//
// It enforces by published app, never by host. The hub names the
// publication in tunnelclient.LinkAppHeader, which it sets on every request
// down a link channel and strips from every client's. This handler looks
// that name up in the home's own published set, in the registry, on every
// request and under the link its connection was dialed for, so an
// unpublish (or the link's replacement) is refused from the very next
// request without waiting for a reload. A name that is missing, repeated or not published is
// refused here, before the edge sees the request. A published one is handed
// to the edge's pinned pipeline (edge.ServeLinked) with the home account,
// app and host from the registry row: the request's own Host is never used
// to choose what it reaches.

import (
	"log"
	"net/http"
	"regexp"
	"strings"

	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/tunnelclient"
)

// The handler's words: the approved copy deck
// (docs/drafts/linked-deployments-copy/deck.md), verbatim, one per ID.
const (
	// The 404 for a request naming no currently published app.
	copyLD50 = "This app is not published from here."
)

// Linked deployments' strings NOT in the approved deck: drafts awaiting
// review, listed in the Task 8 report's copy addendum.
const (
	// The 503 when the published set could not be read for a request.
	copyLinkSetUnreadable = "This app can't be reached just now. Try again in a minute."
)

// linkRegistry is what the link loop and its handler read and write in the
// home registry (registry.Registry's home link methods, Task 7). The loop
// reads conn_gen from the HomeLink row itself (HomeLink.ConnGen), so the
// token, the claim and conn_gen it acts on come from one read.
type linkRegistry interface {
	HomeLink() (*registry.HomeLink, error)
	HomeLinkApps() ([]registry.HomeLinkApp, error)
	HomeLinkAppByName(linkID, name string) (*registry.HomeLinkApp, error)
	ClaimHomeLink(label string) (bool, error)
	SetHomeLinkState(state string) error
}

// linkHandler serves one link channel: the connection the loop dialed for
// link linkID. Every request is looked up under that link ID as well as its
// name (HomeLinkAppByName), in one read, so a connection the loop has not
// closed yet after the link was replaced can never reach the replacement's
// publications: publication authority belongs to a link, not to whatever
// link the registry holds now. serve is the edge's pinned pipeline
// (edge.ServeLinked) in production.
type linkHandler struct {
	reg    linkRegistry
	linkID string
	serve  func(w http.ResponseWriter, r *http.Request, want edge.LinkedTarget)
}

// linkPublicHostRE is the shape a public host may take: a lowercase
// hostname, with a port at most.
var linkPublicHostRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]{0,251}[a-z0-9])?(:[0-9]{1,5})?$`)

func (h linkHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	names := r.Header.Values(tunnelclient.LinkAppHeader)
	// The publication header is the hub's word to this handler, never the
	// app's: gone before anything else reads the request.
	r.Header.Del(tunnelclient.LinkAppHeader)
	if len(names) != 1 || names[0] == "" {
		linkNotPublished(w)
		return
	}
	app, err := h.reg.HomeLinkAppByName(h.linkID, names[0])
	if err != nil {
		log.Printf("agent: link: reading the published set: %v", err)
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Retry-After", "10")
		http.Error(w, copyLinkSetUnreadable, http.StatusServiceUnavailable)
		return
	}
	if app == nil || app.HomeHost == "" || app.HomeAccount == "" || app.HomeApp == "" {
		linkNotPublished(w)
		return
	}
	// The public host is the hub's X-Forwarded-Host (it sets one value, the
	// Host the visitor sent). It decides only what the app is told its host
	// is, never what the request reaches.
	public := strings.ToLower(r.Header.Get("X-Forwarded-Host"))
	if len(r.Header.Values("X-Forwarded-Host")) != 1 || !linkPublicHostRE.MatchString(public) {
		http.Error(w, http.StatusText(http.StatusBadRequest), http.StatusBadRequest)
		return
	}
	h.serve(w, r, edge.LinkedTarget{Host: app.HomeHost, Account: app.HomeAccount, App: app.HomeApp, PublicHost: public})
}

// linkNotPublished is the 404 for a request that names no published app.
func linkNotPublished(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	http.Error(w, copyLD50, http.StatusNotFound)
}
