// Service principals: the console API's non-address caller.
//
// A console API token has always resolved to a Keymail address, and an
// address's authority is the union of its memberships evaluated at request
// time (apiAccount). That is right for a human at a terminal and wrong for a
// server holding a credential: the reach grows without the holder acting, and
// the rate limits are the operator's own. This file is the principal that is
// not an address.
//
// It WIDENS an existing model rather than inventing one. cli_tokens has
// carried kind='app' — bound to one account and one app, minted by a member,
// never expiring — since the instances work, and apiInstancePrincipal has
// gated six doors on it. A legacy row reads back here as an app-scoped
// service principal holding role `instance`, which is defined by observation
// of what those tokens reach TODAY (instances, domains, logs — spec §5), not
// by what the word sounds like.
//
// Spec: docs/superpowers/specs/2026-08-18-service-principals-design.md §2.
package console

import (
	"crypto/subtle"
	"errors"
	"fmt"
	"time"

	"github.com/carlosframework/platform/internal/svcrole"
)

// PrincipalKind separates the two things a bearer token can be. It is a typed
// constant rather than a string compare at each call site so that "is this a
// person?" cannot be written two subtly different ways in two files.
type PrincipalKind int

const (
	PrincipalUser PrincipalKind = iota
	PrincipalService
)

// Principal is one resolved caller.
//
// Address is the CALLER for a person and the MINTER for a service — a fact
// recorded so a human stays answerable, never an authority. Nothing in the
// gate path may read a service's Address as a set of memberships; that
// mistake is exactly what issue #220 is about.
type Principal struct {
	Kind      PrincipalKind
	Address   string
	AccountID int64
	App       string // "" means account-scoped
	Role      svcrole.Role
	Name      string // "" for a person and for legacy kind='app' rows
}

// ErrServiceNameTaken is returned by NewServicePrincipal when the account
// already holds a live credential of that name.
var ErrServiceNameTaken = errors.New("console: a service credential of that name already exists")

// CLIPrincipal resolves a bearer token to whichever kind of caller minted it.
// ok is false for unknown, revoked, expired tokens, and — for a kind='service'
// row — for a role name this binary does not recognise: a caller that reads
// "unparseable" as "no authority" would still be wrong if this returned a
// role-less service principal instead of refusing outright, so it refuses.
func (s *Store) CLIPrincipal(rawToken string, now time.Time) (Principal, bool) {
	if rawToken == "" {
		return Principal{}, false
	}
	hash := hashToken(rawToken)
	var storedHash, addr, kind, app, role, name string
	var accountID, expires, revoked int64
	err := s.db.QueryRow(`SELECT token_hash, address, kind, account_id, app, role, name, expires_at, revoked_at
FROM cli_tokens WHERE token_hash = ?`, hash).
		Scan(&storedHash, &addr, &kind, &accountID, &app, &role, &name, &expires, &revoked)
	if err != nil {
		return Principal{}, false
	}
	if subtle.ConstantTimeCompare([]byte(storedHash), []byte(hash)) != 1 {
		return Principal{}, false
	}
	if revoked != 0 {
		return Principal{}, false
	}
	// 0 is "never" (app and service tokens); any other value is still
	// honoured.
	if !(expires == 0 || now.Unix() <= expires) {
		return Principal{}, false
	}
	var p Principal
	switch kind {
	case cliKindUser:
		// A person carries no role and no scope — nothing else here, ever.
		p = Principal{Kind: PrincipalUser, Address: addr}
	case cliKindApp:
		// The migration guarantee: identical authority to what
		// apiInstancePrincipal has always granted this row, expressed in the
		// new vocabulary.
		p = Principal{Kind: PrincipalService, Address: addr, AccountID: accountID, App: app, Role: svcrole.Instance}
	case cliKindService:
		r, ok := svcrole.Parse(role)
		if !ok {
			return Principal{}, false
		}
		p = Principal{Kind: PrincipalService, Address: addr, AccountID: accountID, App: app, Role: r, Name: name}
	default:
		return Principal{}, false
	}
	// Best-effort: "last used" is for the owner's benefit on the tokens page,
	// and a failed write must not fail the request it is annotating.
	s.db.Exec(`UPDATE cli_tokens SET last_used = ? WHERE token_hash = ?`, now.Unix(), hash)
	return p, true
}

// NewServicePrincipal mints a credential a SERVER holds, scoped to one
// account and — optionally — one app within it, and carrying exactly one
// role from the closed svcrole catalogue. mintedBy is the member who minted
// it: it goes in `address`, the same field NewAppToken uses for the same
// reason — the credential speaks for a service, but a human stays
// answerable for it.
//
// The token never expires (expires_at = 0), the same deliberate trade
// NewAppToken documents: a production path that silently dies on day 91 is a
// worse failure than a long-lived credential whose rotation is one command.
// Revocation is the control.
func (s *Store) NewServicePrincipal(accountID int64, name, app string, role svcrole.Role, mintedBy string, now time.Time) (string, error) {
	if _, ok := svcrole.Parse(string(role)); !ok {
		return "", fmt.Errorf("console: unknown service role %q", role)
	}
	tx, err := s.db.Begin()
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	var count int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM cli_tokens WHERE kind = ? AND account_id = ? AND name = ? AND revoked_at = 0`,
		cliKindService, accountID, name).Scan(&count); err != nil {
		return "", err
	}
	if count > 0 {
		return "", ErrServiceNameTaken
	}
	raw, err := randomToken()
	if err != nil {
		return "", err
	}
	if _, err := tx.Exec(`INSERT INTO cli_tokens
(token_hash, address, label, remote_addr, created_at, expires_at, kind, account_id, app, role, name)
VALUES (?, ?, '', '', ?, 0, ?, ?, ?, ?, ?)`,
		hashToken(raw), mintedBy, now.Unix(), cliKindService, accountID, app, string(role), name); err != nil {
		return "", err
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	return raw, nil
}

// ServicePrincipals lists one account's live service credentials, newest
// first: kind='service' rows AND legacy kind='app' rows, normalized here to
// the instance role they have always held. Absorbing the legacy kind into
// this model must not make it invisible to the account it is bound to — this
// is the one place that normalization happens, so no reader downstream has
// to re-derive it.
func (s *Store) ServicePrincipals(accountID int64) ([]CLIToken, error) {
	rows, err := s.db.Query(`SELECT token_hash, address, label, remote_addr, kind, account_id, app,
role, name, created_at, expires_at, last_used, revoked_at
FROM cli_tokens WHERE account_id = ? AND kind IN (?, ?) AND revoked_at = 0
ORDER BY created_at DESC, token_hash`, accountID, cliKindService, cliKindApp)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CLIToken
	for rows.Next() {
		var t CLIToken
		var created, expires, used, revoked int64
		if err := rows.Scan(&t.ID, &t.Address, &t.Label, &t.RemoteAddr, &t.Kind, &t.AccountID, &t.App,
			&t.Role, &t.Name, &created, &expires, &used, &revoked); err != nil {
			return nil, err
		}
		t.CreatedAt = time.Unix(created, 0).UTC()
		t.ExpiresAt = time.Unix(expires, 0).UTC()
		if used != 0 {
			t.LastUsed = time.Unix(used, 0).UTC()
		}
		if revoked != 0 {
			t.RevokedAt = time.Unix(revoked, 0).UTC()
		}
		if t.Kind == cliKindApp {
			t.Role = string(svcrole.Instance)
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// RotateServicePrincipal mints a fresh secret for a live, NAMED credential
// and retires the old one in the same statement: same row, same name, same
// role, only the secret moves. Zero rows affected — including a call with
// name="" — is an error the door renders as 404.
//
// name != ” guards against a legacy kind='app' row, whose name column is
// always ”: without it, RotateServicePrincipal(acctID, "") would match that
// row's own nameless twin (or, if the account somehow held more than one, all
// of them) and rotate a credential the caller never named.
func (s *Store) RotateServicePrincipal(accountID int64, name string, now time.Time) (string, error) {
	raw, err := randomToken()
	if err != nil {
		return "", err
	}
	res, err := s.db.Exec(`UPDATE cli_tokens SET token_hash = ?, created_at = ?, last_used = 0
WHERE kind = ? AND account_id = ? AND name = ? AND name != '' AND revoked_at = 0`,
		hashToken(raw), now.Unix(), cliKindService, accountID, name)
	if err != nil {
		return "", err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return "", err
	}
	if n == 0 {
		return "", errors.New("console: no such service credential")
	}
	return raw, nil
}

// RevokeServicePrincipal soft-revokes a live, NAMED credential — UPDATE, not
// DELETE, so ServicePrincipals can still show a revoked credential's last-used
// time to whoever is working out what broke. name != ” guards against a
// legacy kind='app' row for the same reason RotateServicePrincipal needs it.
func (s *Store) RevokeServicePrincipal(accountID int64, name string) error {
	res, err := s.db.Exec(`UPDATE cli_tokens SET revoked_at = ?
WHERE kind = ? AND account_id = ? AND name = ? AND name != '' AND revoked_at = 0`,
		time.Now().Unix(), cliKindService, accountID, name)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return errors.New("console: no such service credential")
	}
	return nil
}

// RevokeAccountToken kills one credential by its listing id (the token hash),
// scoped to the ACCOUNT rather than to the address that minted it.
// RevokeCLIToken scopes by address, which is right for a person killing their
// own terminal and wrong for an owner revoking a credential a colleague
// minted — and legacy kind='app' rows have no name to address them by, so
// this is the only handle they have.
func (s *Store) RevokeAccountToken(accountID int64, id string) error {
	res, err := s.db.Exec(`DELETE FROM cli_tokens WHERE token_hash = ? AND account_id = ?`, id, accountID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return errors.New("console: no such token")
	}
	return nil
}
