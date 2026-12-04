package console

import (
	"log"
	"net/http"
)

// handleTeam lists the account's members and, for owners, the invite
// machinery. The mutations it hosts all POST to their existing paths.
func (s *Server) handleTeam(w http.ResponseWriter, r *http.Request) {
	addr, raw, acct, role, ok := s.account(w, r)
	if !ok {
		return
	}
	p := s.accountPage(w, r, addr, raw, acct, role)
	p.Title = "Team"
	p.ActiveNav = "team"
	p.ConfirmNote = copyText("team.confirm_note")
	p.TeamRoleCopy = teamRoleCopy
	p.InvitePlaceholder = copyText("team.invite_placeholder")
	p.InviteNote = copyText("team.invite_note")
	if members, err := s.store.Members(acct.ID); err != nil {
		log.Printf("console: members: %v", err)
	} else {
		p.Members = members
	}
	if role == RoleOwner {
		if invites, err := s.store.PendingInvites(acct.ID); err != nil {
			log.Printf("console: pending invites: %v", err)
		} else {
			p.Invites = invites
		}
	}
	s.render(w, http.StatusOK, "team", p)
}

// stillOwnerLocked re-reads addr's role once the member lock is held. The
// invite doors check ownership before they queue on the lock; with several
// owners, another can demote this one meanwhile, and every role change
// takes the same lock, so the answer read here holds until it is released.
func (s *Server) stillOwnerLocked(acct *Account, addr string) bool {
	role, err := s.store.Role(acct.ID, addr)
	if err != nil {
		log.Printf("console: owner recheck %s %s: %v", acct.Sqid, addr, err)
	}
	return err == nil && role == RoleOwner
}
