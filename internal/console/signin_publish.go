package console

import (
	"context"
	"crypto/ed25519"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"math"
	"os"
	"time"

	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/signin"
)

// The sign-in revocation list's one publish operation (#852, spec §6.1),
// used by the drain (signin_drain.go), the renewal (signin_renew.go) and
// gate-on alike. In order, under the account's publication mutex:
//
//  0. The store, then the mode: on a store without atomic conditional
//     writes nothing is written (errSigninStoreNotAtomic), whoever called;
//     on a console in another record-lifecycle mode the renewal and gate-on
//     write nothing (errSigninWrongMode); the drain still publishes there,
//     except on a host-claim console, which publishes nothing at all (§22
//     item 5). Checked before the mutex, again with it held, and before
//     every reserve and every PUT: the mode can change while a publish
//     waits.
//  1. GET the list and its etag. Its revision is the one a valid signature
//     vouches for, 0 for anything absent or unverifiable (overwritten,
//     never trusted).
//  2. One SQL transaction: the drain's stamp; the account's rows (refused,
//     waking the drain, while any is unstamped); the rows past the
//     retention deleted; revision n = max(signin_lists, bucket) + 1
//     reserved; commit. signed_at is the clock read just before it.
//  3. Sign n and PUT it against step 1's etag (create-only with none).
//  4. A lost CAS starts again at step 1 with a new n (revisions may have
//     gaps). On success the PUT's completion time is recorded as
//     published_at, in one statement under the caller's same deadline; if
//     that fails the publish fails, though the list is out.
//
// Every time here is the lifetimes clock (lifetimesNow), pre-flight F1.

// The publish's refusals.
var (
	errSigninStoreNotAtomic = errors.New("console: sign-in list: the deployment store promises no atomic conditional write; publishing nothing") // copy: NEW
	errSigninWrongMode      = errors.New("console: sign-in list: this console is not in the lifetimes record mode; publishing nothing")          // copy: NEW
	errSigninNoKey          = errors.New("console: sign-in list: no signing key")                                                                // copy: NEW
	errSigninUnstamped      = errors.New("console: sign-in list: a member removal is not stamped yet; the drain stamps it first")                // copy: NEW
)

// signinCaller is who asked for a publish: the mode check of step 0 holds
// back the renewal and gate-on, never the drain.
type signinCaller int

const (
	signinByDrain signinCaller = iota
	signinByRenewal
	signinByGateOn
)

func (c signinCaller) String() string {
	switch c {
	case signinByDrain:
		return "drain"
	case signinByRenewal:
		return "renewal"
	}
	return "gate-on"
}

var (
	// signinPublishBudget is the whole publish's deadline for the drain and
	// gate-on (a renewal brings its own, signinRenewDeadline).
	signinPublishBudget = 10 * time.Second
	// signinPublishAttempts bounds the lost-CAS restarts of one publish.
	signinPublishAttempts = 5
)

// signinPublishStage, when set (tests only), is called before each stage of
// a publish ("mutex", "get", "reserve", "put", "published") and of a
// renewal attempt ("slot") with that attempt's context; an error fails the
// stage.
var signinPublishStage func(ctx context.Context, sqid, stage string) error

func signinStage(ctx context.Context, sqid, stage string) error {
	if signinPublishStage == nil {
		return nil
	}
	return signinPublishStage(ctx, sqid, stage)
}

// signinPublished is one successful publish.
type signinPublished struct {
	Revision    uint64
	SignedAt    time.Time
	PublishedAt time.Time
	// Through is the newest queue row the snapshot read: the snapshot
	// holds every row of the account up to it and none after it (the read
	// holds SQLite's write lock, and ids only grow). Set whenever a
	// snapshot was read, on a failed publish too; 0 otherwise.
	Through int64
}

// pubSlot is the account's publication mutex: a one-slot channel, taken by
// a send in a select with the caller's context, so a wait for it ends at
// the caller's deadline. Made on first use.
func (st *signinState) pubSlot(accountID int64) chan struct{} {
	st.pubMu.Lock()
	defer st.pubMu.Unlock()
	if st.pub == nil {
		st.pub = map[int64]chan struct{}{}
	}
	ch := st.pub[accountID]
	if ch == nil {
		ch = make(chan struct{}, 1)
		st.pub[accountID] = ch
	}
	return ch
}

// signinWrongMode reports whether this console is in another
// record-lifecycle mode (spec §4.4): a host-claim console, one the
// lifetimes gate does not govern, or the gate's state before. A console
// still starting (unknown, draining) is not another mode.
func (s *Server) signinWrongMode() bool {
	return s.cfg.HostClaim || !s.lifetimesGoverned() || s.cutover.current() == cutoverBefore
}

// signinStoreAtomic is step 0's store check, which every sign-in write and
// sign-in serial bump passes first.
func (s *Server) signinStoreAtomic() bool {
	return s.cfg.Releases != nil && release.HasAtomicConditionalPut(s.cfg.Releases)
}

// signinPublishRefusal is step 0: nil when by may publish on this console.
func (s *Server) signinPublishRefusal(by signinCaller) error {
	if !s.signinStoreAtomic() {
		return errSigninStoreNotAtomic
	}
	if s.cfg.HostClaim || (by != signinByDrain && s.signinWrongMode()) {
		return errSigninWrongMode
	}
	if len(s.cfg.Key) != ed25519.PrivateKeySize {
		return errSigninNoKey
	}
	return nil
}

// publishSigninList publishes the account's list (the operation above).
// sqid is the account's; a sqid no list key can be made for is refused.
func (s *Server) publishSigninList(ctx context.Context, accountID int64, sqid string, by signinCaller) (signinPublished, error) {
	if err := s.signinPublishRefusal(by); err != nil {
		return signinPublished{}, err
	}
	key := signin.ListKey(sqid)
	if key == "" {
		return signinPublished{}, fmt.Errorf("console: sign-in list: account %d has no valid sqid %q", accountID, sqid)
	}
	if err := signinStage(ctx, sqid, "mutex"); err != nil {
		return signinPublished{}, err
	}
	slot := s.signin.pubSlot(accountID)
	select {
	case slot <- struct{}{}:
	case <-ctx.Done():
		return signinPublished{}, fmt.Errorf("console: sign-in list %s: waiting for the publication lock: %w", sqid, ctx.Err())
	}
	defer func() { <-slot }()
	pub, _ := s.cfg.Key.Public().(ed25519.PublicKey)
	var lost error
	var through int64
	for range signinPublishAttempts {
		res, err := s.publishSigninListOnce(ctx, accountID, sqid, key, pub, by)
		through = max(through, res.Through)
		res.Through = through
		if errors.Is(err, release.ErrCASConflict) {
			lost = err
			continue
		}
		return res, err
	}
	return signinPublished{Through: through}, fmt.Errorf("console: sign-in list %s: lost the write %d times: %w", sqid, signinPublishAttempts, lost)
}

// publishSigninListOnce is steps 1 to 4 once; a lost CAS is returned as
// release.ErrCASConflict for the caller to start again.
func (s *Server) publishSigninListOnce(ctx context.Context, accountID int64, sqid, key string, pub ed25519.PublicKey, by signinCaller) (signinPublished, error) {
	// Step 0 again, now that the mutex is held.
	if err := s.signinPublishRefusal(by); err != nil {
		return signinPublished{}, err
	}
	// 1. The bucket's object and its etag.
	if err := signinStage(ctx, sqid, "get"); err != nil {
		return signinPublished{}, err
	}
	// Bounded before it is buffered (§22 item 6): an object over
	// MaxListBytes is unverifiable, revision 0, and overwritten against the
	// etag that comes back with ErrTooLarge.
	wire, etag, err := release.GetLimitedETag(ctx, s.cfg.Releases, key, signin.MaxListBytes)
	var bucketRev uint64
	switch {
	case errors.Is(err, os.ErrNotExist):
		etag = ""
	case errors.Is(err, release.ErrTooLarge) && etag != "":
		log.Printf("console: sign-in list %s: overwriting an object that does not verify: %v", sqid, err) // copy: NEW
	case err != nil:
		return signinPublished{}, fmt.Errorf("console: sign-in list %s: read: %w", sqid, err)
	default:
		if l, verr := signin.OpenList(pub, wire, sqid); verr == nil {
			bucketRev = l.Revision
		} else {
			log.Printf("console: sign-in list %s: overwriting an object that does not verify: %v", sqid, verr) // copy: NEW
		}
	}

	// 2. Stamp (the drain's), read and reserve, in one transaction.
	if err := signinStage(ctx, sqid, "reserve"); err != nil {
		return signinPublished{}, err
	}
	if err := s.signinPublishRefusal(by); err != nil {
		return signinPublished{}, err
	}
	signedAt := time.Unix(lifetimesNow().Unix(), 0)
	snap, err := s.store.signinReserveTx(ctx, accountID, sqid, bucketRev, by == signinByDrain, signedAt)
	if errors.Is(err, errSigninUnstamped) {
		s.wakeSigninDrain(accountID)
	}
	if err != nil {
		return signinPublished{}, err
	}

	read := signinPublished{Through: snap.through}

	// 3. Sign n and put it against the etag of step 1.
	l := signin.List{V: 1, Account: sqid, Revision: snap.revision, Entries: snap.entries,
		SignedAt: signedAt.Unix(), ValidUntil: signedAt.Add(signin.ListLifetime).Unix()}
	body, err := signin.SignList(s.cfg.Key, l)
	if err != nil {
		return read, fmt.Errorf("console: sign-in list %s: %w", sqid, err)
	}
	if err := signinStage(ctx, sqid, "put"); err != nil {
		return read, err
	}
	if err := s.signinPublishRefusal(by); err != nil {
		return read, err
	}
	// A store may ignore the context: a publish past its deadline writes
	// nothing.
	if err := ctx.Err(); err != nil {
		return read, err
	}
	if _, err := s.cfg.Releases.Put(ctx, key, body, etag); err != nil {
		if errors.Is(err, release.ErrCASConflict) {
			return read, err
		}
		return read, fmt.Errorf("console: sign-in list %s: write revision %d: %w", sqid, snap.revision, err)
	}
	p := signinWallNow()

	// 4. published_at, under the caller's same deadline.
	if err := signinStage(ctx, sqid, "published"); err != nil {
		return read, fmt.Errorf("console: sign-in list %s: revision %d is out, but recording it failed: %w", sqid, snap.revision, err)
	}
	if err := s.store.signinRecordPublished(ctx, accountID, p); err != nil {
		return read, fmt.Errorf("console: sign-in list %s: revision %d is out, but recording it failed: %w", sqid, snap.revision, err)
	}
	return signinPublished{Revision: snap.revision, SignedAt: signedAt, PublishedAt: p, Through: snap.through}, nil
}

// signinSnapshot is step 2's read: the entries to sign, the reserved
// revision, and the newest row it read (signinPublished.Through).
type signinSnapshot struct {
	entries  []signin.Entry
	revision uint64
	through  int64
}

// signinReserveTx is step 2 in one transaction. The transaction's first
// statement is a write, so it holds SQLite's write lock from its start:
// every removal it can miss commits after it, and the stamp time it reads
// is after every removal it stamps committed.
func (s *Store) signinReserveTx(ctx context.Context, accountID int64, sqid string, bucketRev uint64, stamp bool, signedAt time.Time) (signinSnapshot, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return signinSnapshot{}, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE signin_lists SET revision = revision WHERE account_id = ?`, accountID); err != nil {
		return signinSnapshot{}, err
	}
	if stamp {
		if err := signinStampTx(ctx, tx, accountID); err != nil {
			return signinSnapshot{}, err
		}
	}
	var unstamped int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM signin_revocations WHERE account_id = ? AND at IS NULL`, accountID).Scan(&unstamped); err != nil {
		return signinSnapshot{}, err
	}
	if unstamped > 0 {
		return signinSnapshot{}, errSigninUnstamped
	}
	cutoff := signedAt.Add(-signinRevocationKeep).Unix()
	if _, err := tx.ExecContext(ctx, `DELETE FROM signin_revocations WHERE account_id = ? AND at IS NOT NULL AND at < ?`, accountID, cutoff); err != nil {
		return signinSnapshot{}, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT id, subject, all_members, at FROM signin_revocations
WHERE account_id = ? ORDER BY id`, accountID)
	if err != nil {
		return signinSnapshot{}, err
	}
	var snap signinSnapshot
	latest := map[string]int64{}
	var order []string
	var all int64
	for rows.Next() {
		var (
			id      int64
			subject string
			allRow  bool
			at      int64
		)
		if err := rows.Scan(&id, &subject, &allRow, &at); err != nil {
			rows.Close()
			return signinSnapshot{}, err
		}
		snap.through = max(snap.through, id)
		if allRow || !signin.ValidSubject(subject) {
			// Account-wide, or a subject no list can carry: cut every
			// pass off at at, never weaker.
			all = max(all, at)
			continue
		}
		if _, ok := latest[subject]; !ok {
			order = append(order, subject)
		}
		latest[subject] = max(latest[subject], at)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return signinSnapshot{}, err
	}
	snap.entries = make([]signin.Entry, 0, len(order)+1)
	for _, sub := range order {
		snap.entries = append(snap.entries, signin.Entry{Sub: sub, At: latest[sub]})
	}
	if all > 0 {
		snap.entries = append(snap.entries, signin.Entry{All: true, At: all})
	}
	var sqlRev int64
	switch err := tx.QueryRowContext(ctx, `SELECT revision FROM signin_lists WHERE account_id = ?`, accountID).Scan(&sqlRev); {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return signinSnapshot{}, err
	}
	n := max(uint64(max(sqlRev, 0)), bucketRev)
	if n >= math.MaxInt64 {
		return signinSnapshot{}, fmt.Errorf("console: sign-in list %s: revision %d cannot move on", sqid, n)
	}
	snap.revision = n + 1
	if _, err := tx.ExecContext(ctx, `INSERT INTO signin_lists (account_id, sqid, revision, published_at) VALUES (?, ?, ?, 0)
ON CONFLICT (account_id) DO UPDATE SET sqid = excluded.sqid, revision = excluded.revision`, accountID, sqid, int64(snap.revision)); err != nil {
		return signinSnapshot{}, err
	}
	if err := tx.Commit(); err != nil {
		return signinSnapshot{}, err
	}
	return snap, nil
}

// signinStampTx is the drain's stamp (spec §6.2): at = now, whole seconds
// floored, on every row of the account with no stamp. The caller's
// transaction already holds the write lock, so now is read after every
// row it stamps committed.
func signinStampTx(ctx context.Context, tx *sql.Tx, accountID int64) error {
	_, err := tx.ExecContext(ctx, `UPDATE signin_revocations SET at = ? WHERE account_id = ? AND at IS NULL`,
		lifetimesNow().Unix(), accountID)
	return err
}

// signinRecordPublished is step 4's statement: published_at = p. It is not
// kept at its highest value: a clock stepped back must not leave a future
// time the renewal would wait for.
func (s *Store) signinRecordPublished(ctx context.Context, accountID int64, p time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE signin_lists SET published_at = ? WHERE account_id = ?`, p.Unix(), accountID)
	if err == nil {
		err = ctx.Err()
	}
	return err
}
