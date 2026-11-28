package console

// Per-customer credentials (platform accounts spec §6.2): a platform mints a
// short-lived credential bound to one of its customer accounts, a cli_tokens
// row of kind platform.
//
// This is the one exception to "a credential never mints a credential"
// (AGENTS.md, "Rules this repo has paid for"). Its limits are what keep it
// one: only the platform role reaches the door; what it mints is bound to
// one customer account linked to that platform; it is Publish on that
// account, or Deploy on one of its apps; it lives at most 24 hours; its role
// reaches no mint door; and every request checks its link and its grant
// generation.
//
// The invariant (Astra r1-2): a per-customer credential is valid only under
// the grant generation it was minted in, and it is only ever written while
// that generation is current and its minter still holds authority under it.
// The mint (inside its insert transaction) and the resolver
// (platformCustomerPrincipal) both ask platformLinkLive, which is
// PlatformGenerationLive plus the customer's link, so they cannot disagree.

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/carlosframework/platform/internal/svcrole"
)

// A per-customer credential's lifetime: the default, and the bounds a
// requested one must fall within.
const (
	PlatformCredentialDefaultTTL = time.Hour
	PlatformCredentialMaxTTL     = 24 * time.Hour
	PlatformCredentialMinTTL     = time.Minute
)

var (
	ErrPlatformCredentialRole = errors.New("console: a customer credential is publish, or deploy on one app")
	ErrPlatformCredentialTTL  = errors.New("console: a customer credential lives 1 minute to 24 hours")
	// ErrPlatformAuthorityEnded is a mint whose authority was gone by the
	// time its insert transaction ran: the grant generation ended, the
	// customer's link ended, or the minter lost its own authority (its
	// platform credential revoked, or the person, or the person who minted
	// that platform credential, no longer an owner).
	// Nothing is written.
	ErrPlatformAuthorityEnded = errors.New("console: the platform's grant or the minter's authority ended during the request")
	// errPlatformCredentialNoApp is a Deploy mint whose app the customer no
	// longer holds when the insert transaction runs: the door had found it,
	// and it was deleted since. A credential bound to an app name that is
	// not there would reach the next app given that name.
	errPlatformCredentialNoApp = errors.New("console: the customer account no longer has that app")
)

// PlatformCredentialRequest is one per-customer credential mint.
type PlatformCredentialRequest struct {
	CustomerID, PlatformAccountID int64
	Generation                    int64     // the grant generation the platform gate admitted the caller under (Astra r1-2)
	Minter                        Principal // re-checked inside the insert transaction
	Name                          string    // the minter's handle: the platform credential's name, or the person's address
	MintedBy                      string    // auditActor of the minter
	Role                          svcrole.Role
	App                           string
	Rungs                         []string
	TTL                           time.Duration // 0 means PlatformCredentialDefaultTTL

	// MinterTokenHash is the hash of the secret a service minter
	// authenticated with (hashToken of its bearer). The insert transaction
	// requires its row to hold that hash still, so a mint admitted before
	// a rotation cannot commit after it. A person minter leaves it "".
	MinterTokenHash string
}

// platformCredentialShape checks a per-customer credential's role, app,
// rungs and lifetime, writing nothing, and answers its stored rungs and its
// lifetime. Role Publish takes no app and no rungs; role Deploy takes one
// app and at least one rung, through canonicalRungs (stable is refused as
// the services door refuses it); every other role is
// ErrPlatformCredentialRole. A lifetime outside [1 minute, 24 hours] is
// ErrPlatformCredentialTTL; 0 is the default hour. The door runs it before
// anything is written, and the mint again.
func platformCredentialShape(role svcrole.Role, app string, rungs []string, ttl time.Duration) (string, time.Duration, error) {
	var canon string
	switch role {
	case svcrole.Publish:
		if app != "" || len(rungs) != 0 {
			return "", 0, ErrPlatformCredentialRole
		}
	case svcrole.Deploy:
		var err error
		if canon, err = canonicalRungs(rungs); err != nil {
			return "", 0, err
		}
		if app == "" || canon == "" {
			return "", 0, ErrPlatformCredentialRole
		}
	default:
		return "", 0, ErrPlatformCredentialRole
	}
	if ttl == 0 {
		ttl = PlatformCredentialDefaultTTL
	}
	if ttl < PlatformCredentialMinTTL || ttl > PlatformCredentialMaxTTL {
		return "", 0, ErrPlatformCredentialTTL
	}
	return canon, ttl, nil
}

// NewPlatformCustomerCredential mints a per-customer credential: a
// cli_tokens row of kind platform on the customer's account, recording its
// platform and the grant generation it is minted under, expiring at now +
// TTL. It answers the secret and that expiry.
//
// The shape is checked first (platformCredentialShape). The authority is
// checked inside the insert transaction (Astra r1-2): the customer's link to
// the platform under req.Generation (platformLinkLive), and the minter's own
// authority under it, a service minter's platform credential still
// unrevoked at that generation and unrotated since the request
// authenticated (req.MinterTokenHash), or a person still an owner of the
// platform account. Any of those gone is ErrPlatformAuthorityEnded, and nothing is
// written.
//
// A Deploy credential names an app, so under the host-claim gate its row
// is written under that app's permit (withAutoAppSQL), as an app-bound
// service credential's is.
func (s *Store) NewPlatformCustomerCredential(ctx context.Context, req PlatformCredentialRequest, now time.Time) (raw string, expiresAt time.Time, err error) {
	rungs, ttl, err := platformCredentialShape(req.Role, req.App, req.Rungs, req.TTL)
	if err != nil {
		return "", time.Time{}, err
	}
	if req.CustomerID == 0 || req.PlatformAccountID == 0 || req.Generation == 0 || req.Name == "" || req.MintedBy == "" {
		return "", time.Time{}, errors.New("console: a customer credential needs a customer, a platform, a generation, a name and a minter")
	}
	expires := now.Add(ttl).Unix()
	err = s.withAutoAppSQL(ctx, req.CustomerID, req.App, "sql.NewPlatformCustomerCredential", func(v *Store) error {
		var err error
		raw, err = v.claimRawNewPlatformCustomerCredential(ctx, req, rungs, expires, now)
		return err
	})
	if err != nil {
		return "", time.Time{}, err
	}
	return raw, time.Unix(expires, 0).UTC(), nil
}

// claimRawNewPlatformCustomerCredential is the mint's transaction: the
// authority checks and the insert, on one connection, so a revoke, a
// re-grant or the minter's own revoke commits either before all of it or
// after the row exists (and then ends it).
func (s *Store) claimRawNewPlatformCustomerCredential(ctx context.Context, req PlatformCredentialRequest, rungs string, expires int64, now time.Time) (string, error) {
	credID, err := newCredentialID()
	if err != nil {
		return "", err
	}
	raw, err := randomToken()
	if err != nil {
		return "", err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	if _, live := s.platformLinkLive(ctx, tx, req.CustomerID, req.PlatformAccountID, req.Generation); !live {
		return "", ErrPlatformAuthorityEnded
	}
	if held, err := platformMinterHolds(ctx, tx, req, now); err != nil {
		return "", err
	} else if !held {
		return "", ErrPlatformAuthorityEnded
	}
	if req.App != "" {
		var one int
		err := tx.QueryRowContext(ctx, `SELECT 1 FROM apps WHERE account_id = ? AND app = ? AND deleted_at = 0`,
			req.CustomerID, req.App).Scan(&one)
		if errors.Is(err, sql.ErrNoRows) {
			return "", errPlatformCredentialNoApp
		}
		if err != nil {
			return "", err
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO cli_tokens
(token_hash, address, label, remote_addr, created_at, rotated_at, expires_at, kind, account_id, app, role, name, rungs,
credential_id, commands, scope, platform_account_id, platform_generation)
VALUES (?, ?, '', '', ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '', '', ?, ?)`,
		hashToken(raw), req.MintedBy, now.Unix(), now.Unix(), expires, cliKindPlatform, req.CustomerID, req.App,
		string(req.Role), req.Name, rungs, credID, req.PlatformAccountID, req.Generation); err != nil {
		return "", err
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	return raw, nil
}

// platformMinterHolds reports whether the minter still holds the authority
// it was admitted with, read in the mint's transaction: a service minter's
// own row (by credential id) is a live platform credential of this platform
// at req.Generation, and still holds the secret the request authenticated
// with (req.MinterTokenHash: a rotation replaces it, a revoke sets
// revoked_at, and either ends the mint), and the person who minted that
// credential (its address) is still an owner of the platform account
// (review round 3, Astra P2); a person is an owner of the platform
// account. Any other principal holds nothing.
func platformMinterHolds(ctx context.Context, tx *sql.Tx, req PlatformCredentialRequest, now time.Time) (bool, error) {
	var one int
	var err error
	switch req.Minter.Kind {
	case PrincipalService:
		if req.Minter.CredentialID == "" || req.MinterTokenHash == "" {
			return false, nil
		}
		err = tx.QueryRowContext(ctx, `SELECT 1 FROM cli_tokens t WHERE credential_id = ? AND token_hash = ? AND kind = ?
 AND role = ? AND account_id = ? AND platform_account_id = ? AND platform_generation = ? AND revoked_at = 0
 AND (expires_at = 0 OR expires_at >= ?)
 AND EXISTS (SELECT 1 FROM memberships m WHERE m.account_id = t.account_id AND m.address = t.address AND m.role = ?)`,
			req.Minter.CredentialID, req.MinterTokenHash, cliKindService, string(svcrole.Platform), req.PlatformAccountID,
			req.PlatformAccountID, req.Generation, now.Unix(), RoleOwner).Scan(&one)
	case PrincipalUser:
		if req.Minter.Address == "" {
			return false, nil
		}
		err = tx.QueryRowContext(ctx, `SELECT 1 FROM memberships WHERE account_id = ? AND address = ? AND role = ?`,
			req.PlatformAccountID, req.Minter.Address, RoleOwner).Scan(&one)
	default:
		return false, nil
	}
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// platformLinkLive is the one check that a per-customer credential's
// authority stands: PlatformGenerationLive (the grant active at exactly
// generation, the platform account live) and the customer account live and
// linked to that platform, in one query. It answers the platform's sqid. q
// is the pool or the mint's transaction, so resolution and minting ask the
// identical question. Any error is "not live".
func (s *Store) platformLinkLive(ctx context.Context, q dbQuerier, customerID, platformAccountID, generation int64) (platformSqid string, ok bool) {
	err := q.QueryRowContext(ctx, `SELECT p.sqid FROM platform_grants g
 JOIN accounts p ON p.id = g.account_id
 JOIN accounts c ON c.platform = p.sqid
 WHERE g.account_id = ? AND g.state = ? AND g.generation = ? AND p.deleted_at = 0
  AND c.id = ? AND c.id != p.id AND c.deleted_at = 0`,
		platformAccountID, PlatformGrantActive, generation, customerID).Scan(&platformSqid)
	if err != nil || platformSqid == "" {
		return "", false
	}
	return platformSqid, true
}

// platformCustomerPrincipal is the resolver's reading of a kind platform
// row (CLIPrincipalContext, which has already refused a revoked row and one
// whose expiry is 0 or past). It is the row the mint writes or nothing:
// bound to a customer and a platform under a generation, named, with a
// credential id; role Publish with no app and no rungs, or Deploy with an
// app and readable rungs; no commands and no scope. And its authority
// stands on this request: platformLinkLive. Deleting or unlinking the
// customer, revoking the grant or deleting the platform ends it here,
// whatever its revoked_at says.
func (s *Store) platformCustomerPrincipal(ctx context.Context, addr string, accountID int64, app, role, name, rungs, credID, commands, scope string,
	platformAccountID, generation int64) (Principal, bool) {
	if accountID == 0 || platformAccountID == 0 || accountID == platformAccountID || generation == 0 || name == "" ||
		credID == "" || commands != "" || scope != "" {
		return Principal{}, false
	}
	r, ok := svcrole.Parse(role)
	if !ok {
		return Principal{}, false
	}
	var stored []string
	switch r {
	case svcrole.Publish:
		if app != "" || rungs != "" {
			return Principal{}, false
		}
	case svcrole.Deploy:
		if stored, ok = parseStoredRungs(rungs); !ok || app == "" {
			return Principal{}, false
		}
	default:
		return Principal{}, false
	}
	sqid, live := s.platformLinkLive(ctx, s.db, accountID, platformAccountID, generation)
	if !live {
		return Principal{}, false
	}
	// A Deploy credential's app must be live too (defence in depth: app
	// delete, rename and move already end it, revokeCustomerCredentialsAt
	// and forgetAppTx). A trashed app's credential does not resolve.
	if r == svcrole.Deploy {
		if held, err := s.HasAppInContext(ctx, accountID, app); err != nil || !held {
			return Principal{}, false
		}
	}
	return Principal{Kind: PrincipalService, Address: addr, AccountID: accountID, App: app, Role: r, Name: name,
		Rungs: stored, CredentialID: credID, PlatformAccountID: platformAccountID, Platform: sqid,
		PlatformGeneration: generation}, true
}

// revokeCustomerCredentialsAt revokes, in the caller's transaction, every
// live per-customer credential (kind platform) bound to one of names. A
// per-customer Deploy credential is bound to an app by its (account, name),
// and it never follows an app to a new name or account: an app rename or
// move revokes those at the source name, and those at the destination
// name, where a live one can only be a predecessor's leftover that the
// arriving app would otherwise answer to (discussion #219, item 1). The
// holder asks the platform for a new one. Revoking only raises revoked_at,
// which the claim gate allows on a platform row (store_gate.go RevokeFree).
// The callers take no ctx (pre-flight C11).
func revokeCustomerCredentialsAt(tx *sql.Tx, now time.Time, names ...appNameKey) error {
	for _, n := range names {
		if _, err := tx.ExecContext(context.Background(), `UPDATE cli_tokens SET revoked_at = ?
 WHERE kind = ? AND account_id = ? AND app = ? AND revoked_at = 0`, now.Unix(), cliKindPlatform, n.accountID, n.app); err != nil {
			return err
		}
	}
	return nil
}
