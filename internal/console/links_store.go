package console

// Linked deployments, the serving console's record (spec
// 2026-11-10-linked-deployments-design.md §5.1, §6.1).
//
// A home deployment links to an account through the device-code flow
// (authcli.go, purpose "link"). Collecting an approved link request mints
// two rows in one transaction: the link credential, a cli_tokens row of kind
// 'link' bound to the account (its name column is the link ID), and this
// file's links row. The links row is the authority for the link's channel in
// the hub registry: token_hash is the sha256 of the current credential (one
// secret, two uses: the console's bearer and the channel's dial-in) and
// generation orders every change to it. syncLinkChannel (links_sync.go) is
// the one writer of the channel and reads nothing but this row.

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/registry"
)

// Link is one linked deployment as the serving console records it. Name is
// what the home deployment calls itself (supplied by it, shown with that
// caveat); CreatedBy is the person who approved the link. RevokedAt is zero
// for a live link.
type Link struct {
	ID        string
	AccountID int64
	Name      string
	CreatedBy string
	CreatedAt time.Time
	RevokedAt time.Time
	// Kind is linkKindHome for a linked deployment and linkKindShare for a
	// public share (shares.go, public share spec §2.1). ShareName and
	// ExpiresAt are set for a share only: the one app name its credential
	// may publish, and the end of its lifetime.
	Kind      string
	ShareName string
	ExpiresAt time.Time
}

// IsShare reports whether l is a public share's link.
func (l *Link) IsShare() bool { return l != nil && l.Kind == linkKindShare }

// ErrNoLink is a link ID with no live row: never minted, or unlinked.
var ErrNoLink = errors.New("console: no such link")

// migrateLinks creates the links table. Additive and idempotent, called from
// Store.migrate. synced_generation and revoke_synced record what the hub
// registry was last told (syncLinkChannel), so linkSyncLoop can find a link
// whose channel write failed.
func (s *Store) migrateLinks() error {
	for _, stmt := range []string{
		`CREATE TABLE IF NOT EXISTS links (
  id                TEXT PRIMARY KEY,
  account_id        INTEGER NOT NULL,
  name              TEXT NOT NULL,
  created_by        TEXT NOT NULL,
  created_at        INTEGER NOT NULL,
  revoked_at        INTEGER NOT NULL DEFAULT 0,
  token_hash        TEXT NOT NULL,
  generation        INTEGER NOT NULL,
  synced_generation INTEGER NOT NULL DEFAULT 0,
  revoke_synced     INTEGER NOT NULL DEFAULT 0
);`,
		`CREATE INDEX IF NOT EXISTS links_account ON links (account_id);`,
	} {
		if _, err := s.db.Exec(stmt); err != nil {
			return err
		}
	}
	for _, stmt := range []string{
		// A linked app's row names its link (spec §6.0); '' for every other
		// app. An ALTER after migrateAppsKey (Store.migrate calls this after
		// it), so the rebuild never has to carry the column.
		`ALTER TABLE apps ADD COLUMN linked_link_id TEXT NOT NULL DEFAULT ''`,
		// Public shares (shares.go): a link's kind, and a share's one name
		// and expiry. Every row written before them is a home link.
		`ALTER TABLE links ADD COLUMN kind TEXT NOT NULL DEFAULT 'home'`,
		`ALTER TABLE links ADD COLUMN share_name TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE links ADD COLUMN expires_at INTEGER NOT NULL DEFAULT 0`,
	} {
		if _, err := s.db.Exec(stmt); err != nil && !strings.Contains(err.Error(), "duplicate column") {
			return err
		}
	}
	return nil
}

// newLinkID mints a link ID: 12 lowercase hex characters from crypto/rand
// (registry.ValidLinkID's grammar).
func newLinkID() (string, error) {
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// linkIDSource is how s mints link IDs: newLinkID, or the test seam
// s.linkIDs when one is set.
func (s *Store) linkIDSource() func() (string, error) {
	if s.linkIDs != nil {
		return s.linkIDs
	}
	return newLinkID
}

// linkRoleCreates reports whether an account role may create apps, which is
// the role linking needs (spec §5.1: the role `carlos deploy` of a new app
// needs). handleAPICreateApp admits every member of the account, and the two
// roles a membership holds are owner and member; anything else is refused.
func linkRoleCreates(role string) bool { return role == RoleOwner || role == RoleMember }

// linkApproverHolds reports, inside tx, whether address may still link to
// accountID (a live account where address holds a role that creates apps),
// with the account's sqid.
func linkApproverHolds(tx *sql.Tx, accountID int64, address string) (sqid string, ok bool, err error) {
	var role string
	err = tx.QueryRow(`SELECT a.sqid, m.role FROM accounts a JOIN memberships m ON m.account_id = a.id
WHERE a.id = ? AND m.address = ? AND a.deleted_at = 0`, accountID, address).Scan(&sqid, &role)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return sqid, linkRoleCreates(role), nil
}

// mintLinkTx writes, inside tx, a new link for accountID and its credential
// raw: the cli_tokens row (kind 'link', name the link ID, expires_at 0) and
// the links row (raw's hash, generation 1). It returns the link ID, minted
// by newID (Store.linkIDSource).
func mintLinkTx(tx *sql.Tx, newID func() (string, error), accountID int64, name, approvedBy, remote, raw string, now time.Time) (string, error) {
	var id string
	for attempt := 0; ; attempt++ {
		if attempt == 3 {
			return "", errors.New("console: could not mint a free link id")
		}
		var err error
		if id, err = newID(); err != nil {
			return "", err
		}
		var one int
		err = tx.QueryRow(`SELECT 1 FROM links WHERE id = ?`, id).Scan(&one)
		if errors.Is(err, sql.ErrNoRows) {
			break
		}
		if err != nil {
			return "", err
		}
	}
	hash := hashToken(raw)
	if _, err := tx.Exec(`INSERT INTO cli_tokens
(token_hash, address, label, remote_addr, created_at, expires_at, kind, account_id, name)
VALUES (?, ?, ?, ?, ?, 0, ?, ?, ?)`, hash, approvedBy, name, remote, now.Unix(), cliKindLink, accountID, id); err != nil {
		return "", err
	}
	if _, err := tx.Exec(`INSERT INTO links (id, account_id, name, created_by, created_at, token_hash, generation)
VALUES (?, ?, ?, ?, ?, ?, 1)`, id, accountID, name, approvedBy, now.Unix(), hash); err != nil {
		return "", err
	}
	return id, nil
}

// revokeAccountLinksTx ends, inside an account deletion's transaction tx,
// every live link of accountID and its credentials: the console rows only.
// linkSyncLoop then revokes each channel through syncLinkChannel.
func revokeAccountLinksTx(tx *sql.Tx, accountID int64, now time.Time) error {
	if _, err := tx.Exec(`UPDATE cli_tokens SET revoked_at = ? WHERE kind = ? AND account_id = ? AND revoked_at = 0`,
		now.Unix(), cliKindLink, accountID); err != nil {
		return err
	}
	_, err := tx.Exec(`UPDATE links SET revoked_at = ? WHERE account_id = ? AND revoked_at = 0`, now.Unix(), accountID)
	return err
}

// linkState is a links row whole: the Link, the account's sqid ("" when the
// account row is gone), whether the account is gone (no row, or deleted),
// and the channel fields syncLinkChannel reads.
type linkState struct {
	Link
	sqid             string
	accountGone      bool
	tokenHash        string
	generation       int64
	syncedGeneration int64
	revokeSynced     bool
}

const linkStateCols = `l.id, l.account_id, l.name, l.created_by, l.created_at, l.revoked_at,
COALESCE(a.sqid, ''), COALESCE(a.deleted_at, -1), l.token_hash, l.generation, l.synced_generation, l.revoke_synced,
l.kind, l.share_name, l.expires_at`

func scanLinkState(scan func(...any) error) (*linkState, error) {
	var l linkState
	var created, revoked, revokeSynced, deleted, expires int64
	if err := scan(&l.ID, &l.AccountID, &l.Name, &l.CreatedBy, &created, &revoked,
		&l.sqid, &deleted, &l.tokenHash, &l.generation, &l.syncedGeneration, &revokeSynced,
		&l.Kind, &l.ShareName, &expires); err != nil {
		return nil, err
	}
	if expires != 0 {
		l.ExpiresAt = time.Unix(expires, 0).UTC()
	}
	l.accountGone = deleted != 0
	l.CreatedAt = time.Unix(created, 0).UTC()
	if revoked != 0 {
		l.RevokedAt = time.Unix(revoked, 0).UTC()
	}
	l.revokeSynced = revokeSynced != 0
	return &l, nil
}

// linkRow reads one link's whole row; nil, nil when there is none.
func (s *Store) linkRow(ctx context.Context, id string) (*linkState, error) {
	l, err := scanLinkState(s.db.QueryRowContext(ctx, `SELECT `+linkStateCols+`
FROM links l LEFT JOIN accounts a ON a.id = l.account_id WHERE l.id = ?`, id).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return l, err
}

// LinkByID returns one link, revoked or not; nil, nil when there is none. It
// is LinkByIDContext for callers with no request to follow.
func (s *Store) LinkByID(id string) (*Link, error) {
	return s.LinkByIDContext(context.Background(), id)
}

// LinkByIDContext is LinkByID under the caller's context.
func (s *Store) LinkByIDContext(ctx context.Context, id string) (*Link, error) {
	l, err := s.linkRow(ctx, id)
	if l == nil || err != nil {
		return nil, err
	}
	return &l.Link, nil
}

// LinksForAccount lists an account's links, oldest first, revoked ones
// included (an unlink in progress is still shown).
func (s *Store) LinksForAccount(accountID int64) ([]Link, error) {
	rows, err := s.db.Query(`SELECT `+linkStateCols+`
FROM links l LEFT JOIN accounts a ON a.id = l.account_id WHERE l.account_id = ? ORDER BY l.created_at, l.id`, accountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Link
	for rows.Next() {
		l, err := scanLinkState(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, l.Link)
	}
	return out, rows.Err()
}

// linksNeedingSync lists the links whose channel the hub registry has not
// yet been told: a generation not yet written, a revocation not yet
// written, or a live link whose account is gone (no row, or deleted), which
// syncLinkChannel revokes. linkSyncLoop's work list.
func (s *Store) linksNeedingSync() ([]string, error) {
	rows, err := s.db.Query(`SELECT l.id FROM links l LEFT JOIN accounts a ON a.id = l.account_id
WHERE l.synced_generation < l.generation OR (l.revoked_at != 0 AND l.revoke_synced = 0)
   OR (l.revoked_at = 0 AND COALESCE(a.deleted_at, -1) != 0) ORDER BY l.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// markLinkSynced records that the registry now holds generation of link id
// (and, when revoked, its revocation). The recorded generation only rises, so
// a slower sync of an older row never lowers it.
func (s *Store) markLinkSynced(id string, generation int64, revoked bool) error {
	q := `UPDATE links SET synced_generation = MAX(synced_generation, ?) WHERE id = ?`
	if revoked {
		q = `UPDATE links SET synced_generation = MAX(synced_generation, ?), revoke_synced = 1 WHERE id = ?`
	}
	_, err := s.db.Exec(q, generation, id)
	return err
}

// RotateLinkToken replaces a live link's credential in one transaction: a
// new link token, the old one(s) revoked, and the links row given the new
// hash at generation+1. It returns the new raw token. The caller then runs
// syncLinkChannel, which moves the channel to the new hash. ErrNoLink for a
// link that is missing or revoked.
func (s *Store) RotateLinkToken(id string, now time.Time) (string, error) {
	raw, err := randomToken()
	if err != nil {
		return "", err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	var accountID, revoked int64
	var name, createdBy string
	err = tx.QueryRow(`SELECT account_id, name, created_by, revoked_at FROM links WHERE id = ?`, id).
		Scan(&accountID, &name, &createdBy, &revoked)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && revoked != 0) {
		return "", ErrNoLink
	}
	if err != nil {
		return "", err
	}
	hash := hashToken(raw)
	if _, err := tx.Exec(`UPDATE cli_tokens SET revoked_at = ? WHERE kind = ? AND name = ? AND revoked_at = 0`,
		now.Unix(), cliKindLink, id); err != nil {
		return "", err
	}
	if _, err := tx.Exec(`INSERT INTO cli_tokens
(token_hash, address, label, remote_addr, created_at, expires_at, kind, account_id, name)
VALUES (?, ?, ?, '', ?, 0, ?, ?, ?)`, hash, createdBy, name, now.Unix(), cliKindLink, accountID, id); err != nil {
		return "", err
	}
	res, err := tx.Exec(`UPDATE links SET token_hash = ?, generation = generation + 1 WHERE id = ? AND revoked_at = 0`, hash, id)
	if err != nil {
		return "", err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return "", fmt.Errorf("console: rotate link %s: %d rows, %v", id, n, err)
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	return raw, nil
}

// RevokeLink ends a link on the console in one transaction: the links row's
// revoked_at and its credential revoked. The caller then runs
// syncLinkChannel, which revokes the channel and its forward rows in the
// registry. Revoking a revoked link changes nothing and is not an error;
// ErrNoLink for an ID with no row.
func (s *Store) RevokeLink(id string, now time.Time) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var revoked int64
	err = tx.QueryRow(`SELECT revoked_at FROM links WHERE id = ?`, id).Scan(&revoked)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNoLink
	}
	if err != nil {
		return err
	}
	if revoked == 0 {
		if _, err := tx.Exec(`UPDATE links SET revoked_at = ? WHERE id = ? AND revoked_at = 0`, now.Unix(), id); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`UPDATE cli_tokens SET revoked_at = ? WHERE kind = ? AND name = ? AND revoked_at = 0`,
		now.Unix(), cliKindLink, id); err != nil {
		return err
	}
	return tx.Commit()
}

// linkPrincipalLive reports whether a kind='link' credential (its hash,
// account and link ID) is the live credential of a live link: the links
// row exists, is not revoked, belongs to the same account, which is live
// (deleted_at 0), and holds this hash as its current one.
func (s *Store) linkPrincipalLive(ctx context.Context, hash string, accountID int64, linkID string) bool {
	var acct, revoked int64
	var current string
	err := s.db.QueryRowContext(ctx, `SELECT l.account_id, l.revoked_at, l.token_hash
FROM links l JOIN accounts a ON a.id = l.account_id
WHERE l.id = ? AND a.deleted_at = 0`, linkID).Scan(&acct, &revoked, &current)
	return err == nil && revoked == 0 && acct == accountID && current == hash
}

// ---- linked apps (spec §6.0) ----------------------------------------------

// linkedApp is one linked app: a live apps row of the link's account whose
// linked_link_id names the link.
type linkedApp struct {
	AccountID int64
	Sqid      string // the account's sqid, deleted account or not; "" with no row
	App       string
	CreatedAt time.Time
}

// CreateLinkedApp inserts app as a linked app of linkID in accountID, through
// insertAppRow (a fresh lifetime). created is false when the account already
// holds the name, live or trashed, linked or not.
func (s *Store) CreateLinkedApp(accountID int64, app, createdBy, linkID string, now time.Time) (created bool, err error) {
	if !registry.ValidLinkID(linkID) {
		return false, fmt.Errorf("console: linked app %s: invalid link id %q", app, linkID)
	}
	return insertAppRow(s.db, newAppRow{AccountID: accountID, App: app, CreatedBy: createdBy, CreatedAt: now.Unix(), LinkID: linkID})
}

// appLinkID reads the link app belongs to in accountID: "" for an ordinary
// app and for no row at all. It is appLinkIDContext for callers with no
// request to follow.
func (s *Store) appLinkID(accountID int64, app string) (string, error) {
	return s.appLinkIDContext(context.Background(), accountID, app)
}

// appLinkIDContext is appLinkID under the caller's context: the linked-app
// guard on every app door asks it.
func (s *Store) appLinkIDContext(ctx context.Context, accountID int64, app string) (string, error) {
	var id string
	err := s.db.QueryRowContext(ctx, `SELECT linked_link_id FROM apps WHERE account_id = ? AND app = ?`, accountID, app).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return id, err
}

// appIdentity reads the live app row app in accountID: its lifetime id
// (equal values are the same app lifetime) and its link ("" for an
// ordinary app). live is false when there is no live row.
func (s *Store) appIdentity(accountID int64, app string) (lifetime, linkID string, live bool, err error) {
	err = s.db.QueryRow(`SELECT lifetime, linked_link_id FROM apps WHERE account_id = ? AND app = ? AND deleted_at = 0`,
		accountID, app).Scan(&lifetime, &linkID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", false, nil
	}
	return lifetime, linkID, err == nil, err
}

// LinkedApps lists linkID's linked apps by name. Linked rows are never
// trashed (every trash statement skips them), so every row is live.
func (s *Store) LinkedApps(linkID string) ([]linkedApp, error) {
	rows, err := s.db.Query(`SELECT p.account_id, COALESCE(a.sqid, ''), p.app, p.created_at FROM apps p
LEFT JOIN accounts a ON a.id = p.account_id
WHERE p.linked_link_id = ? AND p.linked_link_id != '' ORDER BY p.app`, linkID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []linkedApp
	for rows.Next() {
		var a linkedApp
		var created int64
		if err := rows.Scan(&a.AccountID, &a.Sqid, &a.App, &created); err != nil {
			return nil, err
		}
		a.CreatedAt = time.Unix(created, 0).UTC()
		out = append(out, a)
	}
	return out, rows.Err()
}

// deleteLinkedAppRow deletes app's row in accountID only while it is a
// linked app of linkID, with everything keyed by the name that PurgeAppRow
// also forgets (forgetAppTx), so a later app of the name inherits nothing.
// It is the one statement that deletes a linked app's row: unpublish and
// unlink reach it, and every other app delete and trash skips linked rows
// (TestEveryAppDeleteRespectsLinked). A row that is not there, or is not
// this link's, is not an error: deleted is false.
func (s *Store) deleteLinkedAppRow(ctx context.Context, accountID int64, app, linkID string) (deleted bool, err error) {
	if !registry.ValidLinkID(linkID) {
		return false, fmt.Errorf("console: unpublish %s: invalid link id %q", app, linkID)
	}
	defer s.lockAppNames(appNameKey{accountID, app})()
	err = s.withAutoAppSQL(ctx, accountID, app, "sql.DeleteLinkedApp", func(st *Store) error {
		tx, err := st.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if _, err := tx.ExecContext(ctx, `DELETE FROM app_stars WHERE account_id = ? AND lifetime IN (SELECT lifetime FROM apps WHERE account_id = ? AND app = ? AND linked_link_id = ?)`,
			accountID, accountID, app, linkID); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `DELETE FROM apps WHERE account_id = ? AND app = ? AND linked_link_id = ?`, accountID, app, linkID)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n > 0 {
			if err := forgetAppTx(ctx, tx, accountID, app); err != nil {
				return err
			}
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		deleted = n > 0
		return nil
	})
	if err != nil {
		return false, err
	}
	if deleted {
		s.appNameFreed(accountID, app)
	}
	return deleted, nil
}

// revokedLinksHoldingApps lists the revoked links whose revocation the hub
// registry already holds (revoke_synced) but which still have linked app
// rows: an unlink whose last step did not run (a failed sync, a reaped
// account). linkSyncPass finishes each one.
func (s *Store) revokedLinksHoldingApps() ([]string, error) {
	rows, err := s.db.Query(`SELECT l.id FROM links l WHERE l.revoked_at != 0 AND l.revoke_synced = 1
AND EXISTS (SELECT 1 FROM apps p WHERE p.linked_link_id = l.id) ORDER BY l.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// revokedLinkPrincipal resolves raw when it is the last credential of a
// revoked link: a kind='link' token whose hash is still the links row's
// current one (so not one a rotation replaced) on a link that is revoked.
// Only the unlink door asks (linkRoute), to run the revocation again; every
// other door resolves through CLIPrincipal, which refuses it.
func (s *Store) revokedLinkPrincipal(raw string) (Principal, bool) {
	if raw == "" {
		return Principal{}, false
	}
	hash := hashToken(raw)
	var p Principal
	err := s.db.QueryRow(`SELECT t.account_id, l.id FROM cli_tokens t JOIN links l ON l.id = t.name
WHERE t.token_hash = ? AND t.kind = ? AND l.token_hash = t.token_hash AND l.account_id = t.account_id AND l.revoked_at != 0`,
		hash, cliKindLink).Scan(&p.AccountID, &p.LinkID)
	if err != nil {
		return Principal{}, false
	}
	p.Kind = PrincipalLink
	return p, true
}

// linkedAppHomes maps each linked app of accountID to the name of the
// deployment it is served from: what the account's app list labels it
// with (LD-C31) and what the Fleet tab leaves out of its platform count.
func (s *Store) linkedAppHomes(ctx context.Context, accountID int64) (map[string]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT p.app, l.name FROM apps p JOIN links l ON l.id = p.linked_link_id
WHERE p.account_id = ? AND p.linked_link_id != ''`, accountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var app, home string
		if err := rows.Scan(&app, &home); err != nil {
			return nil, err
		}
		out[app] = home
	}
	return out, rows.Err()
}
