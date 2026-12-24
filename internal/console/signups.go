package console

import (
	"errors"
	"fmt"
	"log"
	"net/http"
)

// Who can open an account (CONSOLE_SIGNUPS, discussion 2111). A console is
// open unless told: any person who signs in gets an account of their own.
// Closed, only an operator can open one, and anybody else needs an invitation
// to an account that exists. The gate is in mintAccount, which every door
// opens an account through; the doors only choose how to say no.

// errSignupsClosed is mintAccount's refusal on a closed console.
var errSignupsClosed = errors.New("console: only an operator can open an account here")

// signupsCopy is what people read on a closed console.
var signupsCopy = map[string]string{
	"closed.title":  "This console is invitation only",
	"closed.body":   "You’re signed in as {address}, but you’re not a member of an account here. Ask the person who runs it to invite you.",
	"closed.member": "Only the people who run this console can open a new account. Ask one of them to open it and invite you.",
	"closed.cli":    "this console is invitation only, so only the people who run it can open an account. Ask one of them to invite you",
	"closed.demo":   "This console is invitation only. Ask the person who runs it to invite you, then open your demo link again.",
}

// mayOpenAccount reports whether addr can open an account here. An operator
// is any of the three ways this console knows one: the SystemOperators list,
// an owner of the ops account, or the box-side `console grant --operator`
// bit, which becomes ops ownership only at the next start.
func (s *Server) mayOpenAccount(addr string) (bool, error) {
	if !s.cfg.SignupsClosed || s.systemOperator(addr) {
		return true, nil
	}
	role, err := s.store.Role(OpsAccountID, addr)
	if err != nil {
		return false, err
	}
	if role == RoleOwner {
		return true, nil
	}
	return s.store.IsOperator(addr)
}

// checkMayOpen is mayOpenAccount as an error: nil, errSignupsClosed, or the
// store's. A door with other refusals of its own (a plan's cap) asks it first,
// so a closed console always gives the same answer; mintAccount asks it for
// every door.
func (s *Server) checkMayOpen(addr string) error {
	ok, err := s.mayOpenAccount(addr)
	if err != nil {
		return fmt.Errorf("console: may %s open an account: %w", addr, err)
	}
	if !ok {
		return errSignupsClosed
	}
	return nil
}

// offersNewAccount is mayOpenAccount for a page deciding whether to link to
// /accounts/new. An error hides the link: the page behind it reports.
func (s *Server) offersNewAccount(addr string) bool {
	ok, err := s.mayOpenAccount(addr)
	if err != nil {
		log.Printf("console: sign-ups: operator check: %v", err)
	}
	return err == nil && ok
}

// renderSignupsClosed answers a person who cannot open an account. Somebody
// with no account is told which address they signed in as, because signing in
// with the wrong one is the usual way to get here.
func (s *Server) renderSignupsClosed(w http.ResponseWriter, r *http.Request, addr string) {
	p := s.basePage(r)
	p.Title, p.Msg, p.NoBack = copyText("closed.title"), copyText("closed.body", "address", addr), true
	if a, err := s.memberAccount(r.Context(), addr); err != nil {
		log.Printf("console: sign-ups: membership: %v", err)
	} else if a != nil {
		p.Msg, p.NoBack = copyText("closed.member"), false
	}
	s.render(w, http.StatusForbidden, "message", p)
}

// WarnSignupsClosed logs, at boot, a closed console that nobody can open an
// account on. It is not fatal: the accounts that exist still work.
func (s *Server) WarnSignupsClosed() {
	if !s.cfg.SignupsClosed {
		return
	}
	for _, entry := range s.cfg.SystemOperators {
		// An entry that is not an address matches nobody.
		if _, ok := canonicalAddress(entry); ok {
			return
		}
	}
	ops, err := s.store.Operators()
	if err != nil {
		log.Printf("console: sign-ups: read operators: %v", err)
		return
	}
	if len(ops) > 0 {
		return
	}
	members, err := s.store.Members(OpsAccountID)
	if err != nil {
		log.Printf("console: sign-ups: read ops owners: %v", err)
		return
	}
	for _, m := range members {
		if m.Role == RoleOwner {
			return
		}
	}
	log.Print("console: CONSOLE_SIGNUPS=closed and this console has no operator, so nobody can open an account. " +
		"Make one with: console grant --operator <address>")
}
