package console

import (
	"log"
	"time"
)

// Account-level audit actions: things a person did that belong to no app, so
// their rows carry app "" and never show on an app's Activity tab. The
// operator pages read them (Task 11's kinds use accountAuditActions). Each is
// recorded after its action has succeeded, and a failed write is logged and
// never fails the action.
const (
	auditFirstSignin    = "first-signin"
	auditSignin         = "signin"
	auditInviteSent     = "invite-sent"
	auditInviteAccepted = "invite-accepted"
	auditAccountCreated = "account-created"
	auditAccountDeleted = "account-deleted"
	// An operator action (apioperatoract.go): in the ops account's history
	// with its reason and evidence, and in the stopped account's with
	// neither.
	auditOperatorStopped  = "operator-suspended"
	auditOperatorRestored = "operator-restored"
	auditPlatformStopped  = "platform-suspended"
	auditPlatformRestored = "platform-restored"
)

// accountAuditActions is the six actions above.
var accountAuditActions = []string{
	auditFirstSignin, auditSignin, auditInviteSent,
	auditInviteAccepted, auditAccountCreated, auditAccountDeleted,
}

// auditAccount records one account-level row for accountID (0 when the action
// belongs to no account, as a sign-in does). The row's address is who acted.
// The text of every Detail is stored in the row when the action happens, so
// a later change to the words does not rewrite history.
func (s *Server) auditAccount(accountID int64, addr string, a Activity) {
	if err := s.store.RecordActivity(accountID, "", addr, a, time.Now()); err != nil {
		log.Printf("console: account audit %s: %v", a.Action, err)
	}
}

// auditSignInRow is the sign-in row: first-signin when the address was new.
func (s *Server) auditSignInRow(addr string, first bool) {
	if first {
		s.auditAccount(0, addr, Activity{Action: auditFirstSignin, Detail: "Signed in for the first time"})
		return
	}
	s.auditAccount(0, addr, Activity{Action: auditSignin, Detail: "Signed in"})
}

func (s *Server) auditInviteSent(acct *Account, addr, invitee string) {
	s.auditAccount(acct.ID, addr, Activity{
		Action: auditInviteSent, TargetType: "person", Target: invitee,
		Detail: "Invited " + invitee,
	})
}

func (s *Server) auditInviteAccepted(acct *Account, addr string) {
	s.auditAccount(acct.ID, addr, Activity{
		Action: auditInviteAccepted, TargetType: "account", Target: acct.Sqid,
		Detail: "Joined " + acct.Name + " by invitation",
	})
}

func (s *Server) auditAccountCreated(acct *Account, addr string) {
	s.auditAccount(acct.ID, addr, Activity{
		Action: auditAccountCreated, TargetType: "account", Target: acct.Sqid,
		Detail: "Created the account " + acct.Name,
	})
}

func (s *Server) auditAccountDeleted(acct *Account, addr string) {
	s.auditAccount(acct.ID, addr, Activity{
		Action: auditAccountDeleted, TargetType: "account", Target: acct.Sqid,
		Detail: "Deleted the account " + acct.Name,
	})
}
