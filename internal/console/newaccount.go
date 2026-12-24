package console

import (
	"errors"
	"log"
	"net/http"
	"net/url"
	"strings"

	"github.com/carlosframework/platform/internal/domains"
)

// handleNewAccountForm is the "New account" screen: its own gated page at its
// own URL, linked from the switcher, rather than a text box wedged into the
// header. It takes no account parameter of any kind — there is nothing here
// to point at another account, so it cannot become a way to probe one — and
// it deliberately does NOT record an MRU: you are not "in" an account here,
// and moving the pointer would send the next sign-in somewhere never chosen.
func (s *Server) handleNewAccountForm(w http.ResponseWriter, r *http.Request) {
	addr, raw, ok := s.session(r)
	if !ok {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	if ok, err := s.mayOpenAccount(addr); err != nil {
		log.Printf("console: new-account page: operator check: %v", err)
		s.renderMessage(w, r, http.StatusInternalServerError, "Error", "Could not open this page. Please try again.")
		return
	} else if !ok {
		s.renderSignupsClosed(w, r, addr)
		return
	}
	p := page{Title: "New account", Address: addr, CSRF: csrfToken(raw), MobileParent: &navLink{Label: "Accounts", Href: "/accounts#nav-new"}}
	p.Flash, p.FlashErr = s.takeFlash(w, r)
	if accts, err := s.store.AccountsForContext(r.Context(), addr); err != nil {
		log.Printf("console: switcher: %v", err)
	} else {
		p.Accounts = accts
	}
	chromeAccounts(p.Accounts)
	// The header chrome wants an account to name in the switcher's trigger.
	// memberAccount, not currentAccount: looking at this page must never mint.
	// A user with no memberships at all simply gets the wordmark header.
	if a, err := s.memberAccount(r.Context(), addr); err != nil {
		log.Printf("console: new-account chrome: %v", err)
	} else if a != nil {
		p.Account = a
		p.Role = a.Role
		p.Base = "/a/" + url.PathEscape(a.Sqid)
		if len(p.Accounts) == 0 {
			p.Nav = p.Base
		} else {
			p.Nav = "/a/" + url.PathEscape(preferredSeg(p.Accounts, a))
		}
	}
	s.render(w, http.StatusOK, "newaccount", p)
}

// handleNewAccount creates an account for any signed-in user, or only for an
// operator on a closed console (signups.go).
func (s *Server) handleNewAccount(w http.ResponseWriter, r *http.Request) {
	addr, raw, ok := s.session(r)
	if !ok {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	if !csrfFormOK(r, raw) {
		s.renderMessage(w, r, http.StatusForbidden, "Refused", "Cross-site request blocked.")
		return
	}
	if errors.Is(s.checkMayOpen(addr), errSignupsClosed) {
		s.renderSignupsClosed(w, r, addr)
		return
	}
	name := strings.TrimSpace(r.FormValue("name"))
	if !domains.ValidAccountName(name) {
		// Back to the screen the mistake was made on, not off to some other
		// account: the form is a page now, and a page can show its own error.
		s.setFlash(w, "err", "Account names appear in URLs: 1–63 characters of a-z, 0-9 and hyphen, no leading or trailing hyphen.")
		http.Redirect(w, r, "/accounts/new", http.StatusSeeOther)
		return
	}
	// Plans 3a: one free account per person, checked at creation only (spec
	// §8.1). A person's first account, minted on landing, is never refused.
	defer s.planPersonLock(addr)()
	if err := s.checkNewFreeAccount(addr); err != nil {
		var planCap *planCapError
		if errors.As(err, &planCap) {
			s.setFlash(w, "err", planCap.Browser())
			http.Redirect(w, r, "/accounts/new", http.StatusSeeOther)
			return
		}
		log.Printf("console: create account for %s: plan cap: %v", addr, err)
		s.renderMessage(w, r, http.StatusInternalServerError, "Error", "Could not create the account. Please try again.")
		return
	}
	a, err := s.mintAccount(r.Context(), name, addr)
	if errors.Is(err, errSignupsClosed) {
		s.renderSignupsClosed(w, r, addr)
		return
	}
	if err != nil {
		log.Printf("console: create account for %s: %v", addr, err)
		s.renderMessage(w, r, http.StatusInternalServerError, "Error", "Could not create the account. Please try again.")
		return
	}
	s.setFlash(w, "ok", "Created account "+name+" — you're its owner.")
	http.Redirect(w, r, "/a/"+url.PathEscape(a.Sqid)+"/", http.StatusSeeOther)
}
