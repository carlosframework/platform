package provision

import (
	"context"
	"log"
	"slices"
	"strings"
	"sync"

	"github.com/carlosframework/platform/internal/release"
)

// listDoorApps is listAppSubtree over the fleet door (#1682): one
// ListDirs("apps/"), which the door answers with its account's app
// directories, then one small List of apps/<acct>/<app>/<sub> per app. ok
// false means the answer was not in the door's shape and nothing was
// listed: the caller lists the old way, whole.
//
// Why: a fleet box reads through the door, and listed whole, the account's
// apps/ is mostly logs. On Tito's fleet (2026-12-03) it was 315,087 keys,
// 308,617 of them logs, for 103 instance records: about 316 S3 list pages
// per walk, ~25 s, and reconcile and the moves pass each walked once per
// pass. That is what held `carlos console` sessions back by a minute or more.
//
// The shape is checked, not assumed. Every directory must be
// apps/<acct>/<app>/ with both segments non-empty, and there must be at least
// one. Anything else (an empty answer, an account directory, a deeper one) is
// listed the old way, so a door that answers differently can never make the
// records look absent, which reconcile would read as every route retired.
// An app directory of an account not in known is skipped: the parsers refuse
// its records in the flat listing too.
//
// Failure has the same two sizes as the bucket walk. ListDirs("apps/")
// failing is an error, as the flat List failing was. One app's listing
// failing is partial.
func listDoorApps(ctx context.Context, s release.Store, known map[string]bool, sub string) (keys []string, partial, ok bool, err error) {
	dirs, err := s.ListDirs(ctx, "apps/")
	if err != nil {
		return nil, false, true, err
	}
	if len(dirs) == 0 {
		return nil, false, false, nil
	}
	var prefixes []string
	for _, d := range dirs {
		acct, isApp := doorAppDir(d)
		if !isApp {
			log.Printf("provision: the store's ListDirs(apps/) answered %q, not an app directory; listing apps/ whole", d)
			return nil, false, false, nil
		}
		if known[acct] {
			prefixes = append(prefixes, d+sub)
		}
	}
	var (
		mu  sync.Mutex
		out []string
	)
	forEach(prefixes, func(p string) {
		got, err := s.List(ctx, p)
		mu.Lock()
		defer mu.Unlock()
		if err != nil {
			log.Printf("provision: listing %s: %v — its records are unseen this pass", p, err)
			partial = true
			return
		}
		out = append(out, got...)
	})
	slices.Sort(out)
	return out, partial, true, nil
}

// doorAppDir reports whether d is an app directory, apps/<acct>/<app>/ with
// both segments non-empty and nothing below, and returns its account.
func doorAppDir(d string) (acct string, ok bool) {
	rest, ok := strings.CutPrefix(d, "apps/")
	if !ok {
		return "", false
	}
	rest, ok = strings.CutSuffix(rest, "/")
	if !ok {
		return "", false
	}
	acct, app, ok := strings.Cut(rest, "/")
	if !ok || acct == "" || app == "" || strings.Contains(app, "/") {
		return "", false
	}
	return acct, true
}
