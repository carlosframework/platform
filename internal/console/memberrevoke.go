package console

// Removing a member ends what they minted for the account (security hunt
// H4-M1). A person's own authority over an account is their membership,
// read on every request, so it ends with the row. The credentials they
// minted for the account do not read it: an instance token, a service
// credential, a link credential and a door key each name the account
// themselves and never expire. Left alone, every one of them outlives the
// removal, so a removed member keeps whatever they minted on the way out.
//
// revokeMemberCredentialsTx is the one place that ends them, inside the
// removal's own transaction, so there is no moment with the member gone
// and their credentials live. Every kind the store can mint for an
// account and record a minter on:
//
//	cli_tokens kind 'app'     instance tokens (NewAppToken; any member)
//	cli_tokens kind 'service' service credentials of every role, team and
//	                          deploy and run among them (owner-minted)
//	cli_tokens kind 'platform' per-customer credentials on a platform
//	                          account's customers: those the member minted
//	                          in person, and every one a platform
//	                          credential the member minted had minted
//	                          (endMemberPlatformDelegationTx, which a
//	                          demotion runs too); revoked with no permit
//	cli_tokens kind 'link'    link credentials, with their links rows
//	                          (approved by any member who creates apps)
//	door_keys                 door keys (any member), by created_by, and
//	                          every key of the account with no recorded
//	                          minter (created_by '')
//	invites                   pending invitations the member sent (owner)
//
// Each is refused at its check the moment the transaction commits:
// CLIPrincipal reads revoked_at on every request (no cache), and
// linkPrincipalLive reads the links row. Door keys and link channels also
// live outside this database, and their publication is durable:
//
//   - door keys: the removal writes a member_revocations row in its own
//     transaction; drainMemberRevocations republishes the account's
//     door-key records and deletes the row only once every publish
//     landed. Each app is attempted on its own: one app that cannot
//     publish (or, in claims mode, cannot take its permit) never stops
//     another app's revoke or publish on the same pass; it only keeps the
//     row. (The row names no app: member_revocations is a non-app table,
//     which the claims census allows no app column.) The browser door
//     drains at once after the commit; the link sync loop retries until it
//     succeeds, which also covers `console member remove` on the box. A
//     console with no signing key or deployment bucket keeps the row:
//     nothing was published, so the work is not done.
//   - link channels: the links row's revoke_synced flag, which the same
//     loop already retries (syncLinkChannel).
//
// So a revoked door key is refused at the edge within the drain cadence
// (10 seconds, when the immediate publish fails) plus the edge's 30-second
// door-key record poll; a successful immediate publish leaves the poll.
// Ten seconds is the first retry, not a bound: an app whose permit or
// publish keeps failing keeps the row, retried with a backoff that doubles
// to memberRevocationMaxBackoff (a minute), so a stuck row re-signs the
// account's records at most once a minute. Each failure is the LinkSync
// job's error on the operator pages, and once the row is older than
// memberRevocationOverdue each failure is logged as overdue.
//
// A person's own CLI token (kind '') is not touched: it names no account,
// and its reach into this one already ended with the membership.

import (
	"context"
	"crypto/ed25519"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"net/http"
	"time"

	"github.com/carlosframework/platform/internal/svcrole"
)

// memberRevocationOverdue is the age past which a queued row that still
// fails is logged as overdue: a revocation the drain has not finished in
// five minutes is blocked, not slow. memberRevocationMaxBackoff caps the
// wait between a failing row's attempts.
const (
	memberRevocationOverdue    = 5 * time.Minute
	memberRevocationMaxBackoff = time.Minute
)

// errDoorKeyPublishUnavailable is a queued door-key publication on a
// console with no signing key or deployment bucket: nothing was published,
// so the row stays.
var errDoorKeyPublishUnavailable = errors.New("console: door keys: no signing key or deployment bucket, so the record was not republished")

// memberRevocation is what one removal revoked outside cli_tokens, for the
// publish after the commit: the apps whose door-key record changed and the
// links whose channel must be revoked.
type memberRevocation struct {
	doorKeyApps []string
	links       []string
}

// revokeMemberCredentialsTx revokes, inside tx, every credential address
// minted for accountID (the list above). It never commits.
//
// With the host claim on (gated), cli_tokens rows that name an app and
// door_keys are gated tables a plain transaction may not write. Then the
// transaction revokes only what names no app (account-scoped service and
// link credentials, links, invites) and queues the rest:
// drainMemberRevocations revokes each app's rows under that app's own SQL
// permit, the way every other gated write to those tables is made. Until
// it has, the removed member's app-scoped credentials in that app still
// resolve; the drain runs at once after a browser removal and then from
// the link sync loop, each app on its own.
func revokeMemberCredentialsTx(tx *sql.Tx, accountID int64, address string, now time.Time, gated bool) (memberRevocation, error) {
	ctx := context.Background()
	var out memberRevocation
	appFree := ""
	if gated {
		appFree = " AND app = ''"
	}
	// Before the update below revokes the member's platform credentials:
	// the per-customer delegation reads them by their live rows.
	if err := endMemberPlatformDelegationTx(ctx, tx, accountID, address, now); err != nil {
		return out, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE cli_tokens SET revoked_at = ?
WHERE account_id = ? AND address = ? AND kind IN (?, ?, ?) AND revoked_at = 0`+appFree,
		now.Unix(), accountID, address, cliKindApp, cliKindService, cliKindLink); err != nil {
		return out, err
	}
	links, err := tx.QueryContext(ctx, `SELECT id FROM links WHERE account_id = ? AND created_by = ? AND revoked_at = 0 ORDER BY id`,
		accountID, address)
	if err != nil {
		return out, err
	}
	out.links, err = scanStrings(links)
	if err != nil {
		return out, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE links SET revoked_at = ? WHERE account_id = ? AND created_by = ? AND revoked_at = 0`,
		now.Unix(), accountID, address); err != nil {
		return out, err
	}
	// A link's credential row names its approver as address, rotation
	// included (RotateLinkToken), so the cli_tokens update above has
	// already revoked it (a link credential names no app).
	apps, err := memberCredentialApps(ctx, tx, accountID, address, now.Unix())
	if err != nil {
		return out, err
	}
	queue := gated && len(apps) > 0
	if !gated {
		for _, app := range apps {
			keys, err := revokeMemberAppCredentials(ctx, tx, accountID, app, address, now.Unix(), now)
			if err != nil {
				return out, err
			}
			if keys {
				out.doorKeyApps = append(out.doorKeyApps, app)
			}
		}
		queue = len(out.doorKeyApps) > 0
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM invites WHERE account_id = ? AND invited_by = ? AND accepted_at = 0`, accountID, address); err != nil {
		return out, err
	}
	if queue {
		if _, err := tx.ExecContext(ctx, `INSERT INTO member_revocations (account_id, address, created_at) VALUES (?, ?, ?)`,
			accountID, address, now.Unix()); err != nil {
			return out, err
		}
	}
	return out, nil
}

// endMemberPlatformDelegationTx revokes, inside tx, the per-customer
// credentials (kind platform) address holds through the platform account
// accountID: those they minted in person, and every one minted by a live
// platform credential they minted (endPlatformMintsTx). It never commits.
//
// A per-customer Publish credential is an owner of its customer account
// (ownerAuthority), so it is owner reach its minter keeps only while they
// own the platform account. Removal runs this (revokeMemberCredentialsTx),
// and so does every demotion, in the demotion's own transaction: a
// transfer (TransferOwnership) and a role change to member (addMemberTx;
// the browser, AddMember and the box tool's AddMemberWrite). Review round 4.
// The platform credentials themselves are the caller's: removal revokes
// them, and a demotion leaves them, refused at every platform door while
// their minter is not an owner (platformAuthorizeDoor).
//
// Every row it touches carries a platform_account_id, so revoking one
// needs no permit under the claim gate (store_gate.go RevokeFree),
// app-bound or not. On an account that is no platform it matches nothing.
func endMemberPlatformDelegationTx(ctx context.Context, tx *sql.Tx, accountID int64, address string, now time.Time) error {
	rows, err := tx.QueryContext(ctx, `SELECT name FROM cli_tokens
WHERE account_id = ? AND address = ? AND kind = ? AND role = ? AND name != '' AND revoked_at = 0`,
		accountID, address, cliKindService, string(svcrole.Platform))
	if err != nil {
		return err
	}
	names, err := scanStrings(rows)
	if err != nil {
		return err
	}
	for _, name := range names {
		if err := endPlatformMintsTx(ctx, tx, accountID, name, now); err != nil {
			return err
		}
	}
	// Minted in person: the rows sit on the customer's account and carry
	// the person's address.
	_, err = tx.ExecContext(ctx, `UPDATE cli_tokens SET revoked_at = ?
WHERE kind = ? AND platform_account_id = ? AND address = ? AND revoked_at = 0`,
		now.Unix(), cliKindPlatform, accountID, address)
	return err
}

// sqlExecQuery is what the per-app revocation needs from a transaction or
// a bound view.
type sqlExecQuery interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// memberCredentialApps lists the apps where address still holds a live
// app-scoped credential in accountID minted no later than before (Unix
// seconds): instance tokens and app-bound service credentials it minted,
// and door keys it minted or whose minter is unknown (an empty created_by,
// which fails safe: removing any member ends them, review round 1).
func memberCredentialApps(ctx context.Context, q sqlExecQuery, accountID int64, address string, before int64) ([]string, error) {
	rows, err := q.QueryContext(ctx, `SELECT app FROM cli_tokens
WHERE account_id = ? AND address = ? AND kind IN (?, ?) AND app != '' AND revoked_at = 0 AND created_at <= ?
UNION SELECT app FROM door_keys
WHERE account_id = ? AND created_by IN (?, '') AND revoked_at = 0 AND created_at <= ?
ORDER BY 1`, accountID, address, cliKindApp, cliKindService, before,
		accountID, address, before*int64(time.Second)+int64(time.Second)-1)
	if err != nil {
		return nil, err
	}
	return scanStrings(rows)
}

// revokeMemberAppCredentials revokes, on q, address's app-scoped
// credentials in one app minted no later than before (Unix seconds), and
// the app's door keys with no recorded minter; it bumps the door-key
// revision when a key went, and reports whether one did. Run inside the
// removal's transaction, or inside the app's own permit by the drain.
func revokeMemberAppCredentials(ctx context.Context, q sqlExecQuery, accountID int64, app, address string, before int64, now time.Time) (bool, error) {
	if _, err := q.ExecContext(ctx, `UPDATE cli_tokens SET revoked_at = ?
WHERE account_id = ? AND app = ? AND address = ? AND kind IN (?, ?) AND revoked_at = 0 AND created_at <= ?`,
		now.Unix(), accountID, app, address, cliKindApp, cliKindService, before); err != nil {
		return false, err
	}
	res, err := q.ExecContext(ctx, `UPDATE door_keys SET revoked_at = ?
WHERE account_id = ? AND app = ? AND created_by IN (?, '') AND revoked_at = 0 AND created_at <= ?`,
		now.UnixNano(), accountID, app, address, before*int64(time.Second)+int64(time.Second)-1)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil || n == 0 {
		return false, err
	}
	if _, err := q.ExecContext(ctx, `INSERT INTO door_key_revisions (account_id, app, revision) VALUES (?, ?, 1)
ON CONFLICT (account_id, app) DO UPDATE SET revision = revision + 1`, accountID, app); err != nil {
		return false, err
	}
	return true, nil
}

// claimRawRevokeMemberAppCredentials is revokeMemberAppCredentials in one
// transaction of its own, for the drain under the app's permit.
func (s *Store) claimRawRevokeMemberAppCredentials(ctx context.Context, accountID int64, app, address string, before int64, now time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := revokeMemberAppCredentials(ctx, tx, accountID, app, address, before, now); err != nil {
		return err
	}
	return tx.Commit()
}

// migrateMemberRevocations creates the follow-up queue. Additive and
// idempotent, called from Store.migrate. attempts and next_at are a
// failing row's backoff (Unix seconds; 0 is due now).
func (s *Store) migrateMemberRevocations() error {
	_, err := s.db.ExecContext(context.Background(), `CREATE TABLE IF NOT EXISTS member_revocations (
  id         INTEGER PRIMARY KEY AUTOINCREMENT,
  account_id INTEGER NOT NULL,
  address    TEXT NOT NULL,
  created_at INTEGER NOT NULL,
  attempts   INTEGER NOT NULL DEFAULT 0,
  next_at    INTEGER NOT NULL DEFAULT 0
);`)
	return err
}

// memberRevocationRow is one queued follow-up.
type memberRevocationRow struct {
	ID        int64
	AccountID int64
	Address   string
	CreatedAt int64 // Unix seconds: the removal's time
	Attempts  int
	NextAt    int64 // Unix seconds: not retried before
}

// pendingMemberRevocations lists the queue, oldest first; accountID 0 is
// every account.
func (s *Store) pendingMemberRevocations(ctx context.Context, accountID int64) ([]memberRevocationRow, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, account_id, address, created_at, attempts, next_at FROM member_revocations
WHERE ? = 0 OR account_id = ? ORDER BY id`, accountID, accountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []memberRevocationRow
	for rows.Next() {
		var r memberRevocationRow
		if err := rows.Scan(&r.ID, &r.AccountID, &r.Address, &r.CreatedAt, &r.Attempts, &r.NextAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// deferMemberRevocation records a failed attempt on a row: the next is
// not before linkSyncInterval doubled per earlier failure, at most
// memberRevocationMaxBackoff.
func (s *Store) deferMemberRevocation(ctx context.Context, row memberRevocationRow, now time.Time) error {
	wait := memberRevocationMaxBackoff
	if row.Attempts < 8 {
		wait = min(linkSyncInterval<<row.Attempts, memberRevocationMaxBackoff)
	}
	_, err := s.db.ExecContext(ctx, `UPDATE member_revocations SET attempts = attempts + 1, next_at = ? WHERE id = ?`,
		now.Add(wait).Unix(), row.ID)
	return err
}

// finishMemberRevocation deletes a drained row.
func (s *Store) finishMemberRevocation(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM member_revocations WHERE id = ?`, id)
	return err
}

// drainMemberRevocations finishes queued removals: each app's revoke
// under its own permit, then every door-key record of the row's account
// republished (the revoke bumped the changed apps' revisions; an unchanged
// record re-signs harmlessly). The row goes once all of it landed.
// accountID 0 drains every account. Every app is attempted whatever another
// app did; a row with any failure stays, retried after its backoff. The
// errors are returned joined, each overdue one marked so.
func (s *Server) drainMemberRevocations(ctx context.Context, accountID int64) error {
	rows, err := s.store.pendingMemberRevocations(ctx, accountID)
	if err != nil {
		return fmt.Errorf("member revocations: %w", err)
	}
	now := time.Now()
	var errs []error
	for _, row := range rows {
		if row.NextAt > now.Unix() {
			continue
		}
		if err := s.finishOneMemberRevocation(ctx, row); err != nil {
			err = fmt.Errorf("member revocation %d (account %d): %w", row.ID, row.AccountID, err)
			if age := now.Sub(time.Unix(row.CreatedAt, 0)); age >= memberRevocationOverdue {
				err = fmt.Errorf("%w (overdue: queued %s ago)", err, age.Round(time.Second))
				log.Printf("console: OVERDUE %v", err)
			}
			errs = append(errs, err)
			if derr := s.store.deferMemberRevocation(ctx, row, now); derr != nil {
				errs = append(errs, derr)
			}
			continue
		}
		if err := s.store.finishMemberRevocation(ctx, row.ID); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// finishOneMemberRevocation is one row's work: the revokes the removal
// could not make in its own transaction (with the host claim on), each
// under its app's permit, and the account's door-key publication. Each app
// and each publish is attempted even when another failed, so a healthy
// app's revoke lands and is published while a blocked app keeps the row.
// An account that is gone has nothing left to do.
func (s *Server) finishOneMemberRevocation(ctx context.Context, row memberRevocationRow) error {
	acct, err := s.store.AccountByID(row.AccountID)
	if err != nil {
		return err
	}
	if acct == nil {
		return nil
	}
	// Only rows minted no later than the removal: a member added back
	// since keeps what they minted after rejoining.
	apps, err := memberCredentialApps(ctx, s.store.db, row.AccountID, row.Address, row.CreatedAt)
	if err != nil {
		return err
	}
	var errs []error
	for _, app := range apps {
		err := s.store.withAutoAppSQL(ctx, row.AccountID, app, "sql.RevokeMemberCredentials", func(v *Store) error {
			return v.claimRawRevokeMemberAppCredentials(ctx, row.AccountID, app, row.Address, row.CreatedAt, time.Now())
		})
		if err != nil {
			errs = append(errs, fmt.Errorf("app %s: revoke: %w", app, err))
		}
	}
	keyApps, err := s.store.DoorKeyApps()
	if err != nil {
		return errors.Join(append(errs, err)...)
	}
	for _, a := range keyApps {
		if a.AccountID != row.AccountID {
			continue
		}
		if len(s.cfg.Key) != ed25519.PrivateKeySize || s.cfg.Releases == nil {
			errs = append(errs, errDoorKeyPublishUnavailable)
			break
		}
		pctx, cancel := context.WithTimeout(ctx, doorKeyPublishBudget)
		err := s.publishDoorKeys(pctx, acct, a.App)
		cancel()
		if err != nil {
			errs = append(errs, fmt.Errorf("app %s: publish: %w", a.App, err))
		}
	}
	return errors.Join(errs...)
}

// scanStrings reads one string column to the end and closes rows.
func scanStrings(rows *sql.Rows) ([]string, error) {
	defer rows.Close()
	var out []string
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// afterMemberRemoved publishes, at once, what a committed removal revoked
// outside the database: the queued door-key records (drainMemberRevocations)
// and each link's channel (syncLinkChannel, as unlink does). A failure here
// is retried by the link sync loop: the queue row and revoke_synced stay.
func (s *Server) afterMemberRemoved(r *http.Request, acct *Account, rev memberRevocation) {
	s.wakeSigninDrain(acct.ID)
	dctx, dcancel := context.WithTimeout(context.WithoutCancel(r.Context()), doorKeyPublishBudget)
	if err := s.drainMemberRevocations(dctx, acct.ID); err != nil {
		log.Printf("console: door keys after member removal: %v (the link sync loop retries)", err)
	}
	dcancel()
	for _, id := range rev.links {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), linkFirstSyncTimeout)
		if err := s.syncLinkChannel(ctx, id); err != nil {
			log.Printf("console: link %s: revoke after member removal: %v (linkSyncLoop retries)", id, err)
		}
		cancel()
	}
}
