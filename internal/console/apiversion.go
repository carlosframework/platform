// The CLI's version-target, tags and releases API (release versioning spec,
// 2026-08-08): `carlos version target`, `carlos tags`, and the releases list
// behind `carlos releases`. Every handler opens with s.apiAccountApp — the
// SAME account/app 404 apicli.go's other doors give, so a non-member cannot
// tell an app they don't belong to apart from one that does not exist by
// probing any of these five routes either.
package console

import (
	"context"
	"errors"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// handleAPIVersionTargetGet answers `carlos version target` with no argument:
// the app's current target, or an empty one when none has ever been set —
// unset is a state, not an error, matching release.GetTarget's own contract.
func (s *Server) handleAPIVersionTargetGet(w http.ResponseWriter, r *http.Request) {
	_, acct, app, ok := s.apiAccountApp(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	vt, _, err := release.GetTarget(ctx, s.cfg.Releases, acct.Sqid, app)
	if err != nil {
		jsonError(w, http.StatusBadGateway, "could not read the version target")
		return
	}
	if vt == nil {
		writeJSON(w, http.StatusOK, map[string]string{"target": ""})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"target": vt.Target, "set_by": vt.SetBy, "set_at": vt.SetAt})
}

// handleAPIVersionTargetSet answers `carlos version target <version>`: the
// one write door in this file, gated the same way handleAPIPromote's write
// is — apiAccountApp's 404 first, then the shared write budget, keyed on the
// caller's address like every other mutation here.
//
// release.SetTarget carries its own two refusals — not a bare semver, and
// not above every existing tag — and this handler surfaces both rather than
// re-deriving them: a 400 for the shape (this caller's mistake, fixable by
// retyping) and a 409 for the ordering (a fact about the app's history that
// SetTarget's own message names).
func (s *Server) handleAPIVersionTargetSet(w http.ResponseWriter, r *http.Request) {
	addr, acct, app, ok := s.apiAccountApp(w, r)
	if !ok {
		return
	}
	// Keyed on the ADDRESS, not the token: the principal a write budget
	// belongs to is the PERSON, not the terminal they happen to be typing on
	// — the same key handleAPIPromote's budget uses.
	if !s.cli.write.allow(addr, time.Now()) {
		jsonError(w, http.StatusTooManyRequests, "too many requests — wait a minute and try again")
		return
	}
	var req struct {
		Target string `json:"target"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	target := strings.TrimSpace(req.Target)
	if _, ok := release.ParseSemVer(target); !ok {
		jsonError(w, http.StatusBadRequest, "version target: want MAJOR.MINOR.PATCH, like 0.5.0")
		return
	}
	if err := release.SetTarget(ctx, s.cfg.Releases, acct.Sqid, app, target, addr, time.Now().UTC()); err != nil {
		// SetTarget's own message names the offending tag when the target is
		// not above every release already cut — as useful over the API as it
		// is on the command line, so it passes through verbatim.
		jsonError(w, http.StatusConflict, err.Error())
		return
	}
	s.audit(acct, app, addr, "version-target", "version target set to "+target+" (cli)")
	writeJSON(w, http.StatusOK, map[string]string{"target": target})
}

// tagListRow is one row of `carlos tags` — deliberately WITHOUT Changelog,
// which can run to several KB per tag and is not what a list view needs;
// GetTag (below) is the door onto a single tag's full changelog.
type tagListRow struct {
	Version  string    `json:"version"`
	Release  string    `json:"release"`
	TaggedAt time.Time `json:"tagged_at"`
	Actor    string    `json:"actor,omitempty"`
}

// handleAPITagsList answers `carlos tags`: every tag this app has cut,
// semver-descending — release.ListTags' own order.
func (s *Server) handleAPITagsList(w http.ResponseWriter, r *http.Request) {
	_, acct, app, ok := s.apiAccountApp(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	tags, err := release.ListTags(ctx, s.cfg.Releases, acct.Sqid, app)
	if err != nil {
		// ListTags propagates anything beyond a list/delete race (a
		// corrupted tag object, an unreadable store) rather than swallowing
		// it into a shorter list — the same "an unreadable row is worth
		// refusing over, not hiding" call handleAPIChannels' per-row error
		// makes differently, because there a partial answer is still useful
		// and here list order already depends on parsing every row.
		jsonError(w, http.StatusBadGateway, "could not read the tags")
		return
	}
	out := make([]tagListRow, 0, len(tags))
	for _, t := range tags {
		out = append(out, tagListRow{Version: t.Version, Release: t.Release, TaggedAt: t.TaggedAt, Actor: t.Actor})
	}
	writeJSON(w, http.StatusOK, map[string]any{"tags": out})
}

// handleAPITagGet answers `carlos tags <version>`: one tag, in full —
// including the changelog the list route deliberately omits. A version this
// app never tagged is a 404 naming the version, distinct from
// apiAccountApp's byte-identical membership 404 above it: a member is told
// exactly what is missing, because by the time this line runs membership is
// already proved and there is nothing left to protect by staying vague.
func (s *Server) handleAPITagGet(w http.ResponseWriter, r *http.Request) {
	_, acct, app, ok := s.apiAccountApp(w, r)
	if !ok {
		return
	}
	version := r.PathValue("version")
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	tag, err := release.GetTag(ctx, s.cfg.Releases, acct.Sqid, app, version)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			jsonError(w, http.StatusNotFound, "no such tag "+version)
			return
		}
		jsonError(w, http.StatusBadGateway, "could not read tag "+version)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"version": tag.Version, "release": tag.Release, "commit": tag.Commit,
		"tagged_at": tag.TaggedAt, "actor": tag.Actor, "changelog": tag.Changelog,
	})
}

// handleAPIReleasesList answers `carlos releases`: every shipped release
// (Versions, view.go — the same read the console's own app page uses),
// joined against ListTags so a row that a tag points at carries the tag's
// name. The join key is Release, not Version-as-tag: a tag names the
// ITERATION it was cut from (Tag.Release), so this is the inverse lookup —
// "which tag, if any, points at this release".
func (s *Server) handleAPIReleasesList(w http.ResponseWriter, r *http.Request) {
	_, acct, app, ok := s.apiAccountApp(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	versions, err := Versions(s.cfg.Releases, acct.Sqid, app)
	if err != nil {
		jsonError(w, http.StatusBadGateway, "could not read the releases")
		return
	}
	tags, err := release.ListTags(ctx, s.cfg.Releases, acct.Sqid, app)
	if err != nil {
		jsonError(w, http.StatusBadGateway, "could not read the tags")
		return
	}
	byRelease := make(map[string]string, len(tags))
	for _, t := range tags {
		byRelease[t.Release] = t.Version
	}
	out := make([]map[string]any, 0, len(versions))
	for _, v := range versions {
		out = append(out, map[string]any{
			"version": v.Version, "kind": v.Kind, "built_at": v.BuiltAt,
			"label": v.Label, "tag": byRelease[v.Version],
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"releases": out})
}
