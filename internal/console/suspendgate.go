package console

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
)

// What an account that an operator suspended, or an app they took down, may
// no longer do: change anything (spec 2026-12-23-operator-review-and-
// suspension §7). Reading stays open, so its owner can see what they have
// and take a copy of it.

// offClass is what a door does for a suspended account.
type offClass uint8

const (
	// offUnset is a door that has not said. A read is open and a change
	// that names an account in its path is refused; anything else must say.
	offUnset offClass = iota
	// offRefuse: registerDecls refuses the caller before the handler.
	offRefuse
	// offAllow: the door stays open, or has no account behind it.
	offAllow
	// offOwn: the handler learns the account from a body or a token, and
	// asks for itself (refuseSuspended).
	offOwn
)

// offClass is d's class, and whether it has one.
func (d routeDecl) offClass() (offClass, bool) {
	if d.Off != offUnset {
		return d.Off, true
	}
	method, path, ok := strings.Cut(d.Pattern, " ")
	switch {
	case !ok:
		return offUnset, false
	case method == http.MethodGet || method == http.MethodHead:
		return offAllow, true
	case strings.Contains(path, "{account}") || strings.Contains(path, "{sqid}"):
		return offRefuse, true
	}
	return offUnset, false
}

// errSuspended is a change refused on a suspended account, for a path that
// returns an error rather than write its own answer.
var errSuspended = errors.New("the account is suspended")

// suspension is which open action stops app in the account: actionAccount
// for all of it, actionApp for that app alone, "" for neither.
func (s *Server) suspension(ctx context.Context, accountID int64, app string) (string, error) {
	acts, err := s.store.OpenActionsFor(ctx, accountID)
	if err != nil {
		return "", err
	}
	if a := stoppedBy(acts, app); a != nil {
		return a.Kind, nil
	}
	return "", nil
}

// stoppedBy is the action among open that stops app: the account's own
// before the app's, nil for none.
func stoppedBy(open []OperatorAction, app string) *OperatorAction {
	var by *OperatorAction
	for i, a := range open {
		if a.Kind == actionAccount {
			return &open[i]
		}
		if app != "" && a.App == app {
			by = &open[i]
		}
	}
	return by
}

// refuseHeldResume answers 409, and reports whether it did, when an
// operator would resume email or push that a suspension or a takedown
// holds: restoring the action is what lifts it.
func (s *Server) refuseHeldResume(w http.ResponseWriter, r *http.Request, acct *Account, app string) bool {
	acts, err := s.store.OpenActionsFor(r.Context(), acct.ID)
	if err != nil {
		s.suspensionUnread(w, r, err)
		return true
	}
	a := stoppedBy(acts, app)
	if a == nil {
		return false
	}
	jsonErrorCode(w, http.StatusConflict, "suspended", strings.ReplaceAll(operatorCopy["err.held"], "{id}", strconv.FormatInt(a.ID, 10)))
	return true
}

// refuseSuspended answers the refusal, and reports whether it did, when an
// operator stopped the account or this app of it (app "" asks about the
// account alone). A lookup that fails refuses too.
func (s *Server) refuseSuspended(w http.ResponseWriter, r *http.Request, acct *Account, app string) bool {
	kind, err := s.suspension(r.Context(), acct.ID, app)
	if err != nil {
		s.suspensionUnread(w, r, err)
		return true
	}
	if kind == "" {
		return false
	}
	msg := operatorCopy["off."+kind]
	if strings.HasPrefix(r.URL.Path, "/api/") {
		jsonErrorCode(w, http.StatusForbidden, "suspended", msg)
	} else {
		s.renderMessage(w, r, http.StatusForbidden, operatorCopy["off.title"], msg)
	}
	return true
}

func (s *Server) suspensionUnread(w http.ResponseWriter, r *http.Request, err error) {
	log.Printf("console: %s: read what is suspended: %v", r.Pattern, err)
	if strings.HasPrefix(r.URL.Path, "/api/") {
		jsonError(w, http.StatusServiceUnavailable, operatorCopy["err.read"])
		return
	}
	s.renderMessage(w, r, http.StatusServiceUnavailable, "Error", operatorCopy["err.read"])
}

// suspendGate puts the refusal in front of a door that names its account in
// its path. It runs after the caller is known, and refuses only a caller who
// belongs to the account: everyone else goes on to the handler's own answer,
// so nobody learns from here that an account is suspended. While nothing is
// suspended it costs one indexed read.
func (s *Server) suspendGate(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		any, err := s.store.anySuspended(r.Context())
		if err != nil {
			s.suspensionUnread(w, r, err)
			return
		}
		if any {
			accts, err := s.pathAccountsOf(r)
			if err != nil {
				s.suspensionUnread(w, r, err)
				return
			}
			for _, acct := range accts {
				if s.refuseSuspended(w, r, acct, normalizeAppName(r.PathValue("app"))) {
					return
				}
			}
		}
		h(w, r)
	}
}

// pathAccountsOf is every account the path can mean that the caller belongs
// to: a person's by its name or sqid, a credential's its own. One account's
// name can be another's sqid, and which of the two a door takes depends on
// the door and on ?exact=sqid, so all of them are answered, and the sqid's
// alone when that was asked for.
func (s *Server) pathAccountsOf(r *http.Request) ([]*Account, error) {
	seg := r.PathValue("account")
	if seg == "" {
		seg = r.PathValue("sqid")
	}
	ctx := r.Context()
	address := ""
	if p, ok := principalFrom(ctx); ok {
		if p.Kind != PrincipalUser {
			acct, err := s.store.AccountByID(p.AccountID)
			if err != nil || acct == nil {
				return nil, err
			}
			return matchAccounts([]Account{*acct}, seg), nil
		}
		address = p.Address
	} else if addr, _, ok := s.session(r); ok {
		address = addr
	}
	if address == "" {
		return nil, nil
	}
	accts, err := s.store.AccountsForContext(ctx, address)
	if err != nil {
		return nil, err
	}
	matches := matchAccounts(accts, seg)
	if exactSqidAsked(r) {
		for _, a := range matches {
			if a.Sqid == seg {
				return []*Account{a}, nil
			}
		}
	}
	return matches, nil
}

// keepsStoppedApp reports whether a purge must leave an app in the trash
// because an operator stopped it or its account: what it holds may be
// evidence, and a restore gives it back. A read that fails keeps it too.
func (s *Server) keepsStoppedApp(ctx context.Context, accountID int64, sqid, app, pass string) bool {
	kind, err := s.suspension(ctx, accountID, app)
	if err != nil {
		log.Printf("console: %s: %s/%s: read what is suspended: %v; not purging", pass, sqid, app, err)
		jobFailed(ctx, fmt.Errorf("%s: %s/%s: read what is suspended: %w; not purging", pass, sqid, app, err))
		return true
	}
	return kind != ""
}
