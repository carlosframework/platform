// The CLI's read-only console API: GET routes under /api/cli/ that let a
// terminal list its own accounts/apps and read a channel ladder by talking
// to the console over HTTP, rather than opening the deployment bucket
// directly. Auth and account/app resolution are ONE helper (apiAccountApp)
// for every route below that names an account and an app, because
// resolution and membership proof are deliberately the same lookup: an
// unknown account and an account you don't belong to must be the identical
// 404, or a token holder learns something by probing names.
package console

import (
	"context"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// apiAccountApp resolves and authorizes one CLI API request. The account
// segment accepts a sqid or a name, resolved against the caller's OWN
// memberships — resolution and membership proof are deliberately the same
// lookup, so an unknown account and someone else's account are the same 404.
func (s *Server) apiAccountApp(w http.ResponseWriter, r *http.Request) (string, *Account, string, bool) {
	addr, ok := s.cliUser(w, r)
	if !ok {
		return "", nil, "", false
	}
	seg := r.PathValue("account")
	app := r.PathValue("app")
	accts, err := s.store.AccountsFor(addr)
	if err != nil {
		jsonError(w, http.StatusInternalServerError, "could not load accounts")
		return "", nil, "", false
	}
	var acct *Account
	for i := range accts {
		if accts[i].Sqid == seg || accts[i].Name == seg {
			acct = &accts[i]
			break
		}
	}
	if acct == nil {
		http.NotFound(w, r)
		return "", nil, "", false
	}
	if has, err := s.store.HasAppIn(acct.ID, app); err != nil || !has {
		http.NotFound(w, r)
		return "", nil, "", false
	}
	return addr, acct, app, true
}

// handleAPIApps answers `carlos apps`: every account the token's holder
// belongs to, and the app names each one has claimed. Scoped to the caller's
// OWN memberships — there is no "list every account" verb here, on the same
// principle apiAccountApp enforces one call at a time.
func (s *Server) handleAPIApps(w http.ResponseWriter, r *http.Request) {
	addr, ok := s.cliUser(w, r)
	if !ok {
		return
	}
	accts, err := s.store.AccountsFor(addr)
	if err != nil {
		log.Printf("console: api apps for %s: %v", addr, err)
		jsonError(w, http.StatusInternalServerError, "could not load accounts")
		return
	}
	out := make([]map[string]any, 0, len(accts))
	for _, a := range accts {
		apps, err := s.store.AppsIn(a.ID)
		if err != nil {
			log.Printf("console: api apps in %s: %v", a.Sqid, err)
			jsonError(w, http.StatusInternalServerError, "could not load apps")
			return
		}
		if apps == nil {
			apps = []string{}
		}
		out = append(out, map[string]any{
			"sqid": a.Sqid, "name": a.Name, "role": a.Role, "apps": apps,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"accounts": out})
}

// handleAPIChannels answers `carlos channels`: every channel pointer under
// one app, verified the same way the CLI verifies them itself. A pointer
// that fails verification becomes one erroring ROW rather than a failed
// response — mirroring runChannels' per-row ERROR behaviour (cli.go), since
// one bad pointer must not hide every other channel's answer from the
// caller.
func (s *Server) handleAPIChannels(w http.ResponseWriter, r *http.Request) {
	_, acct, app, ok := s.apiAccountApp(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	prefix := release.ChannelsPrefix(acct.Sqid, app)
	keys, err := s.cfg.Releases.List(ctx, prefix)
	if err != nil {
		log.Printf("console: api channels list %s/%s: %v", acct.Sqid, app, err)
		jsonError(w, http.StatusBadGateway, "could not list channels")
		return
	}
	out := make([]map[string]any, 0, len(keys))
	for _, k := range keys {
		name := strings.TrimSuffix(strings.TrimPrefix(k, prefix), ".json")
		cp, err := release.Channel(ctx, s.cfg.Releases, s.cfg.ReleasePub, acct.Sqid, app, name)
		if err != nil {
			out = append(out, map[string]any{"channel": name, "error": err.Error()})
			continue
		}
		entry := map[string]any{
			"channel":     name,
			"version":     cp.Version,
			"promoted_at": cp.PromotedAt.UTC().Format(time.RFC3339),
		}
		if rung, ok := release.Rung(name); ok {
			entry["rung"] = rung
		}
		out = append(out, entry)
	}
	writeJSON(w, http.StatusOK, map[string]any{"channels": out})
}
