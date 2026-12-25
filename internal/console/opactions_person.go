package console

import (
	"context"
	"errors"
	"time"
)

// Suspending a person. Their sessions and terminal tokens stay in the
// database, so a restore gives them back; every lookup of one asks whether
// its person is suspended in the same statement, so there is nothing to go
// stale. The credentials they minted for an account are the account's, and
// go on working.

// personOpenSQL is true for a row of sessions or cli_tokens whose address
// has no open suspension. operator_actions has no address column, so the
// name can only be the outer row's.
const personOpenSQL = `NOT EXISTS (SELECT 1 FROM operator_actions WHERE kind = 'person' AND target = address AND undone_at = 0)`

// errPersonSuspended is a sign-in, or a demo claim, by a suspended person.
var errPersonSuspended = errors.New("the person is suspended")

// PersonSuspended reports whether address has an open suspension.
func (s *Store) PersonSuspended(ctx context.Context, address string) (bool, error) {
	var open bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM operator_actions WHERE kind = ? AND target = ? AND undone_at = 0)`,
		actionPerson, address).Scan(&open)
	return open, err
}

// personOff is errPersonSuspended for a suspended person, nil for anyone
// else, and the error when that can't be read.
func (s *Server) personOff(ctx context.Context, address string) error {
	off, err := s.store.PersonSuspended(ctx, address)
	if err == nil && off {
		err = errPersonSuspended
	}
	return err
}

// SuspendedPersonReach is what suspending address leaves running: the
// accounts nobody else is in, and the live credentials they minted in the
// other accounts, whose deploys may depend on them.
func (s *Store) SuspendedPersonReach(ctx context.Context, address string, now time.Time) (only []Account, credentials []CLIToken, err error) {
	accts, err := s.AccountsForContext(ctx, address)
	if err != nil {
		return nil, nil, err
	}
	alone := map[int64]bool{}
	for _, a := range accts {
		var others int
		if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM memberships WHERE account_id = ? AND address != ?`, a.ID, address).Scan(&others); err != nil {
			return nil, nil, err
		}
		if others == 0 {
			only, alone[a.ID] = append(only, a), true
		}
	}
	rows, err := s.db.QueryContext(ctx, `SELECT token_hash, address, label, remote_addr, kind, account_id, app,
role, name, created_at, expires_at, last_used, revoked_at, rotated_at, rungs, commands, scope
FROM cli_tokens WHERE address = ? AND kind IN (?, ?, ?) AND revoked_at = 0 AND (expires_at = 0 OR expires_at >= ?)
ORDER BY account_id, name, token_hash`, address, cliKindService, cliKindApp, cliKindPlatform, now.Unix())
	if err != nil {
		return nil, nil, err
	}
	all, err := scanCLITokenRows(rows)
	if err != nil {
		return nil, nil, err
	}
	for _, c := range all {
		if !alone[c.AccountID] {
			credentials = append(credentials, c)
		}
	}
	return only, credentials, nil
}
