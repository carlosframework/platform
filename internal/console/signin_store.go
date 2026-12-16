package console

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"math"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/signin"
)

// The sign-in gate's console state (#852, spec §5.2, §6.2): the tables, the
// console's subject and attempt keys, the removal queue and the two sweeps.
// Every sign-in time here reads the lifetimes clock (lifetimesNow), the one
// a test moves, and every interval is a package variable a test shortens
// (pre-flight ruling F1).

// claimSigninUnsupportedMsg is every sign-in door's answer on a host-claim
// console (spec §22 item 5, R14), and the reason the sign-in workers give
// there for doing nothing. Copy id claims.unsupported.
const claimSigninUnsupportedMsg = "sign-in gates are not available on this console. they need the lifetimes record mode"

// The two row predicates of spec §5.2, over a signin_gates row, written once
// for every reader (pre-flight ruling F14). protected: the gate is on, or
// its switch off has not finished. issuable: on, finished, and with no
// cause.
const (
	signinProtectedSQL = `(state = 'on' OR (state = 'off' AND done_gen < gen))`
	signinIssuableSQL  = `(state = 'on' AND done_gen = gen AND cause = '')`
)

// The sweeps' intervals and the revocation rows' retention: a row whose
// stamp is older than the longest pass plus the edge's skew allowance can
// void nothing still alive (spec §6.1).
var (
	signinAttemptSweepEvery    = time.Minute
	signinRevocationSweepEvery = time.Hour
	signinRevocationKeep       = signin.PassLifetime + 5*time.Minute
)

// signinSweptHook, when set (tests only), is called after each sweep or
// drain pass with the worker's name.
var signinSweptHook func(name string)

// errSigninKeyLostOnClaims stops a host-claim console's start when its
// sign-in keys are gone while gate rows remain: the key-loss reset moves
// app-scoped gate rows, which a claims console's SQL gate refuses without
// an app permit, so it refuses whole (fail closed) and names the remedy.
// Placeholder operator text from the Task 8 review, pending copy review.
var errSigninKeyLostOnClaims = errors.New("sign-in keys lost while sign-in gates exist; start this console once in the lifetimes mode")

// signinKeyBytes is the length of each console sign-in key.
const signinKeyBytes = 32

// signinWallNow is the lifetimes clock's wall time, with no monotonic
// reading: what a sign-in time kept in memory is set from and compared
// with. Go orders two Times by their monotonic readings when both have
// one, which hides a wall clock that was set back, and the lists, the
// database and the edges all go by wall time.
func signinWallNow() time.Time { return lifetimesNow().Round(0) }

// signinState is the console's in-memory sign-in state, one field on the
// Server (pre-flight ruling F6); the later tasks' locks, publication slots
// and schedules live here.
type signinState struct {
	// shapeMu is signinShapeMu (spec §4.3, signin_lock.go). Take it only
	// through holdSigninShape and the exclusive acquire functions.
	shapeMu sync.RWMutex
	// notes is each app's latest deletion note on the lifetimes clock
	// (noteRemoval), the touch's and set's removal evidence (spec §4.2).
	notesMu sync.Mutex
	notes   map[string]time.Time
	// floorMu is signinFloorMu (spec §8, "Two-sided lock"): every system
	// channel publication holds it inside fleetFloorMu and before
	// replicaFloorMu and regionalMu, from the channel judge
	// (signinChannelJudge) through its pointer write (fleetFloorPublish);
	// set holds it from its floor reads through its commit. Nothing that
	// holds it takes fleetFloorMu.
	floorMu sync.Mutex
	// pub is each account's publication mutex (pubSlot,
	// signin_publish.go): a one-slot channel, so a wait ends at the
	// caller's deadline.
	pubMu sync.Mutex
	pub   map[int64]chan struct{}
	// woken is the accounts whose drain this process asked for (a removal
	// it committed, or a publish refused on an unstamped row); wake tells
	// the drain worker (signin_drain.go).
	wokenMu sync.Mutex
	woken   map[int64]bool
	wake    chan struct{}
	// claims is set's own claim cache (spec §4, step 2): read only by a
	// holder of floorMu, so its mutex is never waited for.
	claims domains.ClaimCache
	// finish is the finisher's in-memory state (signin_finish.go).
	finish signinFinishing
	// checks is where each account's record check is (signinReopenDropped).
	checks signinChecks
	// bumps shares one serial bump among the drains that wait for one
	// (signinBump, signin_drain.go).
	bumps signinBumps
}

func newSigninState() *signinState {
	return &signinState{wake: make(chan struct{}, 1), bumps: signinBumps{lead: make(chan struct{}, 1)},
		finish: signinFinishing{wake: make(chan struct{}, 1)}}
}

// migrateSignin creates the sign-in tables (spec §5.2, §6.2). Additive and
// idempotent. The migration never inserts: the keys are made at console
// start by InitSigninSecret, so a verb that only opens the database cannot
// create one.
func (s *Store) migrateSignin() error {
	ctx := context.Background() // migrate takes no context to pass on
	for _, stmt := range []string{
		`CREATE TABLE IF NOT EXISTS signin_gates (
  account_id INTEGER NOT NULL,
  app TEXT NOT NULL,
  host TEXT NOT NULL CHECK (host != ''),
  state TEXT NOT NULL,
  gen INTEGER NOT NULL,
  gid TEXT NOT NULL,
  done_gen INTEGER NOT NULL DEFAULT 0,
  announce_pending INTEGER NOT NULL DEFAULT 0,
  cause TEXT NOT NULL DEFAULT '',
  set_by TEXT NOT NULL,
  set_at INTEGER NOT NULL,
  PRIMARY KEY (account_id, app)
);`,
		// The path-map publish asks by host (signinProtectedByHost).
		`CREATE INDEX IF NOT EXISTS signin_gates_host ON signin_gates (host);`,
		`CREATE TABLE IF NOT EXISTS signin_secret (
  id INTEGER PRIMARY KEY CHECK (id = 1),
  subject_key BLOB NOT NULL,
  attempt_key BLOB NOT NULL
);`,
		`CREATE TABLE IF NOT EXISTS signin_attempts_used (
  attempt TEXT PRIMARY KEY,
  expires INTEGER NOT NULL
);`,
		`CREATE INDEX IF NOT EXISTS signin_attempts_used_expires ON signin_attempts_used (expires);`,
		`CREATE TABLE IF NOT EXISTS signin_lists (
  account_id INTEGER PRIMARY KEY,
  sqid TEXT NOT NULL,
  revision INTEGER NOT NULL,
  published_at INTEGER NOT NULL
);`,
		// AUTOINCREMENT: an id is never used again, even after the sweep
		// deletes the newest row, so a drain's snapshot (every row of the
		// account up to an id) can never come to mean a later removal.
		`CREATE TABLE IF NOT EXISTS signin_revocations (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  account_id INTEGER NOT NULL,
  sqid TEXT NOT NULL,
  subject TEXT NOT NULL DEFAULT '',
  all_members INTEGER NOT NULL DEFAULT 0,
  removed_at INTEGER NOT NULL,
  at INTEGER,
  attempts INTEGER NOT NULL DEFAULT 0,
  next_at INTEGER NOT NULL DEFAULT 0,
  done_at INTEGER
);`,
		`CREATE INDEX IF NOT EXISTS signin_revocations_account ON signin_revocations (account_id, at);`,
	} {
		if _, err := s.db.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	return nil
}

// InitSigninSecret is the start-up transaction of spec §5.2, "The secret,
// and key loss" (R10.3, R11.6). The console runs it once, before serving
// (cmd/console startSignin); Open never does.
//   - signin_secret has its row: nothing happens.
//   - no row and no signin_gates row: fresh keys are inserted.
//   - no row but a signin_gates row: the key was lost. In the same
//     transaction fresh keys are inserted, every protected gate row moves
//     to a new gen and gid with done_gen left behind (so no gate is issuable
//     until its finisher completes), and one account-wide revocation (at
//     NULL) is queued for every account with a gate row, so every pass
//     minted under the old key is voided once the drain stamps and publishes
//     it. A finished off row stays as it is: it protects nothing, the next
//     set mints a gid of its own, and moving it would hand the finisher a
//     clear nobody asked for, on an app that may be in the trash by now.
//
// Any failure rolls the whole transaction back and is returned: the
// console must not serve with a half-made key (fail closed).
func (s *Store) InitSigninSecret(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var have int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM signin_secret WHERE id = 1`).Scan(&have); err != nil {
		return err
	}
	if have == 1 {
		return nil
	}
	subject, err := signinRandom(signinKeyBytes)
	if err != nil {
		return err
	}
	attempt, err := signinRandom(signinKeyBytes)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO signin_secret (id, subject_key, attempt_key) VALUES (1, ?, ?)`, subject, attempt); err != nil {
		return err
	}
	if err := signinKeyLossTx(ctx, tx, s.claimGated()); err != nil {
		return err
	}
	return tx.Commit()
}

// signinKeyLossTx is InitSigninSecret's key-loss half: with no gate row it
// does nothing. On a host-claim console (claims) with a row to move it
// refuses with errSigninKeyLostOnClaims before any write.
func signinKeyLossTx(ctx context.Context, tx *sql.Tx, claims bool) error {
	type gateRow struct {
		account   int64
		app       string
		gen       int64
		protected bool
	}
	rows, err := tx.QueryContext(ctx, `SELECT account_id, app, gen, `+signinProtectedSQL+` FROM signin_gates ORDER BY account_id, app`)
	if err != nil {
		return err
	}
	defer rows.Close()
	var gates []gateRow
	moves := false
	for rows.Next() {
		var g gateRow
		if err := rows.Scan(&g.account, &g.app, &g.gen, &g.protected); err != nil {
			return err
		}
		gates, moves = append(gates, g), moves || g.protected
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if claims && moves {
		return errSigninKeyLostOnClaims
	}
	cut := map[int64]bool{}
	for _, g := range gates {
		if !cut[g.account] {
			cut[g.account] = true
			if err := queueSigninRevocationTx(ctx, tx, g.account, ""); err != nil {
				return err
			}
		}
		if !g.protected {
			continue
		}
		if g.gen < 0 || g.gen == math.MaxInt64 {
			return fmt.Errorf("console: sign-in gate %d/%s: generation %d cannot move on", g.account, g.app, g.gen)
		}
		gid, err := newSigninGID()
		if err != nil {
			return err
		}
		// done_gen is at most the old gen, so it is behind the new one.
		if _, err := tx.ExecContext(ctx, `UPDATE signin_gates SET gen = ?, gid = ? WHERE account_id = ? AND app = ?`,
			g.gen+1, gid, g.account, g.app); err != nil {
			return err
		}
	}
	return nil
}

// newSigninGID mints a gate generation's id: 16 random bytes, hex.
func newSigninGID() (string, error) {
	b, err := signinRandom(16)
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func signinRandom(n int) ([]byte, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return nil, fmt.Errorf("console: sign-in keys: %w", err)
	}
	return b, nil
}

// signinSubjectKeyTx reads the subject key; nil with no error when the
// console has none yet. It never creates one.
func signinSubjectKeyTx(ctx context.Context, tx *sql.Tx) ([]byte, error) {
	var key []byte
	err := tx.QueryRowContext(ctx, `SELECT subject_key FROM signin_secret WHERE id = 1`).Scan(&key)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return key, err
}

// queueSigninRevocationTx queues one removal for the sign-in drain (spec
// §6.2), in the caller's transaction, whatever credentials the member held
// and whether or not the account has any sign-in gate. address is the
// address exactly as the memberships row stores it; "" queues an
// account-wide row (all_members = 1). A per-address removal on a console
// with no subject key yet, or whose subject cannot be formed, is queued
// account-wide instead: safe, and never weaker. The row's at stays NULL
// until the drain stamps it after the commit; removed_at is the record's
// own, never published.
func queueSigninRevocationTx(ctx context.Context, tx *sql.Tx, accountID int64, address string) error {
	var sqid string
	switch err := tx.QueryRowContext(ctx, `SELECT sqid FROM accounts WHERE id = ?`, accountID).Scan(&sqid); {
	case errors.Is(err, sql.ErrNoRows):
		// No account row (a raw fixture): queued all the same, with no sqid.
	case err != nil:
		return err
	}
	subject := ""
	if address != "" {
		key, err := signinSubjectKeyTx(ctx, tx)
		if err != nil {
			return err
		}
		if key != nil {
			if sub, err := signin.Subject(key, sqid, address); err == nil {
				subject = sub
			}
		}
	}
	all := 0
	if subject == "" {
		all = 1
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO signin_revocations (account_id, sqid, subject, all_members, removed_at)
VALUES (?, ?, ?, ?, ?)`, accountID, sqid, subject, all, lifetimesNow().Unix())
	return err
}

// sweepSigninAttempts deletes the used-attempt rows that have expired,
// through the expires index.
func (s *Store) sweepSigninAttempts(ctx context.Context, now time.Time) (int64, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM signin_attempts_used WHERE expires < ?`, now.Unix())
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// sweepSigninRevocations deletes revocation rows stamped longer ago than
// signinRevocationKeep, for the accounts that never publish (a publish
// deletes its own the same way). An unstamped row is never deleted: it is
// a removal the drain has not yet stamped.
func (s *Store) sweepSigninRevocations(ctx context.Context, now time.Time) (int64, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM signin_revocations WHERE at IS NOT NULL AND at < ?`,
		now.Add(-signinRevocationKeep).Unix())
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// signinWorkerOff logs a sign-in worker's refusal on a host-claim console:
// its job label (copy ids jobs.signin_*) and claimSigninUnsupportedMsg.
func signinWorkerOff(name string) {
	log.Printf("console: %s: %s", jobLabels[name], claimSigninUnsupportedMsg)
}

// StartSigninAttemptSweep deletes expired used-attempt rows every
// signinAttemptSweepEvery. Off on a host-claim console (R14): it logs that
// and returns.
func (s *Server) StartSigninAttemptSweep(ctx context.Context) {
	if s.cfg.HostClaim {
		signinWorkerOff("SigninAttemptSweep")
		return
	}
	lifetimesWorker(ctx, signinAttemptSweepEvery, func(ctx context.Context) {
		_ = s.jobs.Run(ctx, "SigninAttemptSweep", func(ctx context.Context) error {
			_, err := s.store.sweepSigninAttempts(ctx, lifetimesNow())
			return err
		})
		if signinSweptHook != nil {
			signinSweptHook("SigninAttemptSweep")
		}
	})
}

// StartSigninRevocationSweep deletes old revocation rows every
// signinRevocationSweepEvery. Off on a host-claim console (R14): it logs
// that and returns.
func (s *Server) StartSigninRevocationSweep(ctx context.Context) {
	if s.cfg.HostClaim {
		signinWorkerOff("SigninRevocationSweep")
		return
	}
	lifetimesWorker(ctx, signinRevocationSweepEvery, func(ctx context.Context) {
		_ = s.jobs.Run(ctx, "SigninRevocationSweep", func(ctx context.Context) error {
			_, err := s.store.sweepSigninRevocations(ctx, lifetimesNow())
			return err
		})
		if signinSweptHook != nil {
			signinSweptHook("SigninRevocationSweep")
		}
	})
}
