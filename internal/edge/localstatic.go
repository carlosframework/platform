package edge

// Devbox mode serves a static route from a directory on this machine instead
// of the release store (devbox mode design, #474). Nothing here fetches,
// verifies or extracts: a registrar, in another process, writes each snapshot
// into <root>/<app>/<unix-nanos>/ and then points <root>/<app>/current at it
// by renaming a fresh symlink over the old one, deleting the previous tree
// afterwards. So the handler resolves "current" on every request and holds no
// file handle past the request that opened it: the link can move between two
// requests, and the tree it used to name can vanish under a slow one (which
// then answers a 404 for the file it lost, as any deleted file would).

import (
	"net/http"
	"path/filepath"
	"strings"
	"sync"

	"github.com/carlosframework/platform/internal/registry"
)

// localStaticChannel is the channel name a local tree reports in log lines:
// there is no release channel, only the workstation it serves from.
const localStaticChannel = "devbox"

// WithLocalStatic makes the edge serve every static route from the tree at
// <root>/<app>/current rather than from the release store. A symlink
// <root>/<app>/current names the tree; see the layout above. Without it
// static routes behave exactly as before.
func WithLocalStatic(root string) RunOption {
	return func(e *Edge) { e.localStaticRoot = root }
}

// localStatic serves one app's current local tree.
type localStatic struct {
	site *staticSite // carries app and channel for serveTree's log lines only
	link string      // <root>/<app>/current

	// The parsed _headers and _redirects of the most recent target. One entry
	// is enough (a request needs only the tree "current" names now) and keeps
	// a long run of swaps from growing the cache: each swap replaces it.
	mu   sync.Mutex
	tree servedTree
	// target is the resolved directory tree was parsed from; "" before the
	// first request.
	target string
}

// newLocalStaticHandler builds the handler for one static route in devbox
// mode. An app name that is not a single path element could point the link
// outside the root, so it serves nothing.
func newLocalStaticHandler(rt registry.Route, root string) http.Handler {
	if rt.App == "" || rt.App == "." || rt.App == ".." || strings.ContainsAny(rt.App, `/\`) {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "static serving not configured", http.StatusNotFound)
		})
	}
	return &localStatic{
		site: &staticSite{app: rt.App, channel: localStaticChannel},
		link: filepath.Join(root, rt.App, "current"),
	}
}

func (l *localStatic) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// EvalSymlinks fails on a missing or dangling link, which is the state of
	// an app nothing has been published for yet, or one caught between
	// removal and the next publish.
	target, err := filepath.EvalSymlinks(l.link)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	l.site.serveTree(l.treeFor(target), w, r)
}

// treeFor returns the served tree for a resolved target, parsing its rule
// files only when the target is not the one parsed last.
func (l *localStatic) treeFor(target string) servedTree {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.target != target {
		// The snapshot directory is named for the moment it was taken, so it
		// doubles as the version the response header reports.
		version := filepath.Base(target)
		l.tree = servedTree{
			dir:       target,
			version:   version,
			redirects: l.site.loadRedirects(target, version),
			headers:   l.site.loadHeaders(target, version),
		}
		l.target = target
	}
	return l.tree
}
