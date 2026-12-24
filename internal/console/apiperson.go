package console

import (
	"log"
	"net/http"
	"time"
)

// GET /api/cli/ops/people/{address}: an operator finds someone's accounts
// and the apps in them by the address they sign in with (carlos accounts
// find). It is the person page (opperson.go) for a terminal: the operator
// doors take an account's sqid and an app's name, and this is where an
// operator who knows only the person gets both. SQLite only; it writes
// nothing. Everyone but an operator gets the stdlib 404.

type personReply struct {
	Address  string               `json:"address"`
	LastSeen *time.Time           `json:"last_seen,omitempty"`
	Accounts []personAccountReply `json:"accounts"`
}

type personAccountReply struct {
	Account string   `json:"account"`
	Name    string   `json:"name"`
	Role    string   `json:"role"`
	Plan    string   `json:"plan,omitempty"`
	Apps    []string `json:"apps"`
}

func (s *Server) handleAPIPerson(w http.ResponseWriter, r *http.Request) {
	addr, ok := s.cliUser(w, r)
	if !ok {
		return
	}
	isOp, err := s.store.IsOperator(addr)
	if err != nil {
		log.Printf("console: api person: is-operator: %v", err)
	}
	if err != nil || !isOp {
		http.NotFound(w, r)
		return
	}
	p, err := s.operatorPersonNamed(r.Context(), r.PathValue("address"))
	if err != nil {
		log.Printf("console: api person: %v", err)
		jsonError(w, http.StatusInternalServerError, "could not read this person. try again")
		return
	}
	if p == nil {
		// The code tells the CLI this from a console with no such door.
		jsonErrorCode(w, http.StatusNotFound, "no_person", "nobody has signed in with that address")
		return
	}
	out := personReply{Address: p.Address, Accounts: make([]personAccountReply, 0, len(p.Accounts))}
	if !p.LastSeen.IsZero() {
		out.LastSeen = &p.LastSeen
	}
	for _, a := range p.Accounts {
		apps, err := s.store.AppsInContext(r.Context(), a.ID)
		if err != nil {
			log.Printf("console: api person: apps of %s: %v", a.Sqid, err)
			jsonError(w, http.StatusInternalServerError, "could not read this person. try again")
			return
		}
		if apps == nil {
			apps = []string{}
		}
		out.Accounts = append(out.Accounts, personAccountReply{Account: a.Sqid, Name: a.Name, Role: a.Role, Plan: a.Plan, Apps: apps})
	}
	writeJSON(w, http.StatusOK, out)
}
