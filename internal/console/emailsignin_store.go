package console

// The email sign-in challenge (spec §5): one emailed link + code, for one
// purpose. A sign-in challenge belongs to the browser's sign-in flow (its
// flow cookie's hash), a step-up challenge to the session that asked; the
// code box finds the newest live challenge of either by that binding, so no
// browser ever holds a challenge's own id. Its own file, with its own
// migration, in the authstore/step-up precedent.
//
// Only hashes are stored, so a database read is not a sign-in. The six-digit
// code is stored as an HMAC under a key that lives only in this process
// (Store.codeKey): six digits bound to a row anyone reading the database can
// see would fall to an offline search in a blink if they were merely hashed. The price is that a
// console restart invalidates codes in flight; links still work, and asking
// again sends a fresh code.

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"math/big"
	"strings"
	"time"
)

const (
	// ChallengeSignIn and ChallengeStepUp are the two purposes of a challenge.
	ChallengeSignIn = "signin"
	ChallengeStepUp = "stepup"

	// MethodKeymail and MethodEmail are how a session was proved (spec §5.4).
	MethodKeymail = "keymail"
	MethodEmail   = "email"

	// emailCodeAttempts is how many wrong codes burn a challenge.
	emailCodeAttempts = 5
)

// EmailChallenge is what a caller supplies to create a challenge and what a
// read or a successful take hands back. FlowHash and Next are sign-in only;
// SessionHash and PendingHash are step-up only.
type EmailChallenge struct {
	Purpose, Address, SessionHash, PendingHash, Next, FlowHash string
	ExpiresAt                                                  time.Time

	// row is the challenge's row key (id_hash), set by LiveEmailChallenge, so
	// TakeEmailCode checks the very challenge that was read.
	row string
	// held, set by LiveEmailChallenge, is a challenge CreateEmailChallenge
	// stored for a refused request: its code was never sent, and no code
	// redeems it.
	held bool
}

// CodeResult is the verdict of TakeEmailCode.
type CodeResult int

const (
	// CodeOK: the code matched; the challenge is spent.
	CodeOK CodeResult = iota
	// CodeWrong: it did not match and the challenge still stands.
	CodeWrong
	// CodeGone: there is no usable challenge (unknown, expired, wrong
	// purpose, burned earlier, or minted under an earlier process's key).
	CodeGone
	// CodeBurned: the code did not match and that was the last attempt, so
	// the challenge is gone. It is a wrong code for the guessing budget.
	CodeBurned
)

func (s *Store) migrateEmailSignin() error {
	for _, stmt := range []string{
		`CREATE TABLE IF NOT EXISTS email_challenges (
  id_hash      TEXT PRIMARY KEY,
  link_hash    TEXT UNIQUE,
  code_mac     TEXT NOT NULL,
  purpose      TEXT NOT NULL,
  address      TEXT NOT NULL,
  session_hash TEXT NOT NULL DEFAULT '',
  pending      TEXT NOT NULL DEFAULT '',
  next         TEXT NOT NULL DEFAULT '',
  attempts     INTEGER NOT NULL DEFAULT 0,
  created_at   INTEGER NOT NULL,
  expires_at   INTEGER NOT NULL,
  flow_hash    TEXT NOT NULL DEFAULT '',
  held         INTEGER NOT NULL DEFAULT 0
);`,
		// KnownAddress asks, on the public sign-in path, whether an address
		// has a live invite; without this that is a table scan. (migrate
		// creates invites before this runs.)
		`CREATE INDEX IF NOT EXISTS invites_by_address ON invites (address, accepted_at, expires_at);`,
		// Additive columns from here, forgiving "duplicate column", so
		// re-running is always safe. First, the sign-in flow a challenge
		// belongs to. (An earlier build's alias_hashes column, where one
		// exists, is no longer read or written.)
		`ALTER TABLE email_challenges ADD COLUMN flow_hash TEXT NOT NULL DEFAULT ''`,
		// 1 marks a held challenge (CreateEmailChallenge), whose code was
		// never sent and never redeems. Rows from before it read 0, as they did.
		`ALTER TABLE email_challenges ADD COLUMN held INTEGER NOT NULL DEFAULT 0`,
	} {
		if _, err := s.db.Exec(stmt); err != nil && !strings.Contains(err.Error(), "duplicate column") {
			return err
		}
	}
	return nil
}

// challengeBinding is the column that ties together the challenges of one
// purpose: a sign-in flow's (flow_hash) or a session's step-ups
// (session_hash). Fixed names only, so it is safe to build into SQL.
func challengeBinding(purpose string) (column string, ok bool) {
	switch purpose {
	case ChallengeSignIn, ChallengeDemoClaim:
		return "flow_hash", true
	case ChallengeStepUp:
		return "session_hash", true
	}
	return "", false
}

// bindingOf is c's value in its purpose's binding column.
func bindingOf(c EmailChallenge) string {
	if c.Purpose == ChallengeStepUp {
		return c.SessionHash
	}
	return c.FlowHash
}

// codeMAC is epoch ":" hex(HMAC-SHA256(process key, link_hash ":" code)). The
// row's link hash binds the code to its challenge. The epoch is a random
// per-process label, not secret; see TakeEmailCode.
func (s *Store) codeMAC(linkHash, code string) string {
	m := hmac.New(sha256.New, s.codeKey)
	m.Write([]byte(linkHash + ":" + code))
	return s.codeEpoch + ":" + hex.EncodeToString(m.Sum(nil))
}

// CreateEmailChallenge is the one way a challenge comes to be, sent or not
// (H4-M5/M6 review 2, "one flow, one rule"). It returns the link token and
// six-digit code to email, and whether to email them. A zero ExpiresAt means
// ConfirmationTTL from now. In one transaction:
//
//   - A requester's repeat is kept as it is: when send is not nil and the
//     binding's newest live challenge is for c.Address and less than
//     emailResendGap old, nothing changes, send is not asked, and sent is
//     false. A double-click or an impatient resubmission so leaves the email
//     already on its way working, and resets no attempts.
//   - Otherwise send is asked (nil means yes); every earlier challenge of
//     the same purpose and binding (the flow's sign-ins, or the session's
//     step-ups) is deleted; and a new one is stored with no attempts, so
//     only the newest email's link and code work. When send said no, the
//     new row is held: its link and code are told to nobody, and no code
//     ever redeems it (TakeEmailCode), so guessing it is worthless.
//
// Whether a code goes out is the only difference between the two, and it
// shows to nobody but the mailbox: the requester sees the same challenge
// replaced, the same attempts and the same expiry either way, so nothing it
// can do tells a known address from an unknown one, or a sent challenge from
// a held one. An empty binding replaces nothing. send runs inside the
// transaction and must not use the store. ctx is the request's.
func (s *Store) CreateEmailChallenge(ctx context.Context, c EmailChallenge, now time.Time, send func() bool) (link, code string, sent bool, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", "", false, err
	}
	defer tx.Rollback()
	if send != nil {
		if col, ok := challengeBinding(c.Purpose); ok && bindingOf(c) != "" {
			var addr string
			var created int64
			err := tx.QueryRowContext(ctx, `SELECT address, created_at FROM email_challenges
WHERE purpose = ? AND `+col+` = ? AND expires_at >= ?
ORDER BY created_at DESC, rowid DESC LIMIT 1`, c.Purpose, bindingOf(c), now.Unix()).Scan(&addr, &created)
			if err == nil && addr == c.Address && created > now.Add(-emailResendGap).Unix() {
				return "", "", false, nil
			}
			if err != nil && err != sql.ErrNoRows {
				return "", "", false, err
			}
		}
	}
	sent = send == nil || send()
	if err := deleteBound(tx, c.Purpose, bindingOf(c)); err != nil {
		return "", "", false, err
	}
	if link, code, err = s.insertEmailChallenge(tx, c, !sent, now); err != nil {
		return "", "", false, err
	}
	if err := tx.Commit(); err != nil {
		return "", "", false, err
	}
	if !sent {
		return "", "", false, nil
	}
	return link, code, true, nil
}

// deleteBound deletes every challenge of purpose bound to bind; an empty bind
// deletes nothing.
func deleteBound(tx *sql.Tx, purpose, bind string) error {
	col, ok := challengeBinding(purpose)
	if !ok || bind == "" {
		return nil
	}
	_, err := tx.Exec(`DELETE FROM email_challenges WHERE purpose = ? AND `+col+` = ?`, purpose, bind)
	return err
}

// insertEmailChallenge mints a challenge's row key, link and code and stores
// c under them, marked held when its code is not sent. The row key is
// internal: no browser is given it.
func (s *Store) insertEmailChallenge(tx *sql.Tx, c EmailChallenge, held bool, now time.Time) (link, code string, err error) {
	row, err := randomToken()
	if err != nil {
		return "", "", err
	}
	if link, err = randomToken(); err != nil {
		return "", "", err
	}
	n, err := rand.Int(rand.Reader, big.NewInt(1_000_000))
	if err != nil {
		return "", "", err
	}
	code = fmt.Sprintf("%06d", n.Int64())
	exp := c.ExpiresAt
	if exp.IsZero() {
		exp = now.Add(ConfirmationTTL)
	}
	if _, err := tx.Exec(`INSERT INTO email_challenges
(id_hash, link_hash, code_mac, purpose, address, session_hash, pending, next, flow_hash, attempts, created_at, expires_at, held)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 0, ?, ?, ?)`,
		hashToken(row), hashToken(link), s.codeMAC(hashToken(link), code), c.Purpose, c.Address,
		c.SessionHash, c.PendingHash, c.Next, c.FlowHash, now.Unix(), exp.Unix(), held); err != nil {
		return "", "", err
	}
	return link, code, nil
}

const challengeColumns = `purpose, address, session_hash, pending, next, flow_hash, expires_at`

// PeekEmailLink reads a challenge by its emailed link without spending it, so
// a mail scanner's GET leaves the link good for the person's own click. It
// reports false for unknown or expired links and deletes nothing.
func (s *Store) PeekEmailLink(link string, now time.Time) (*EmailChallenge, bool) {
	c, exp, err := scanEmailChallenge(s.db.QueryRow(`SELECT `+challengeColumns+`
FROM email_challenges WHERE link_hash = ?`, hashToken(link)))
	if err != nil || now.Unix() > exp {
		return nil, false
	}
	return c, true
}

// LiveEmailChallenge is the newest live challenge of purpose bound to bind
// (a sign-in flow's hash, or a session's hash for a step-up), without
// spending it or counting an attempt. It reports false for an empty binding
// or when there is none.
func (s *Store) LiveEmailChallenge(purpose, bind string, now time.Time) (*EmailChallenge, bool) {
	col, ok := challengeBinding(purpose)
	if !ok || bind == "" {
		return nil, false
	}
	var row string
	var c EmailChallenge
	var exp int64
	err := s.db.QueryRow(`SELECT id_hash, `+challengeColumns+`, held FROM email_challenges
WHERE purpose = ? AND `+col+` = ? AND expires_at >= ?
ORDER BY created_at DESC, rowid DESC LIMIT 1`, purpose, bind, now.Unix()).
		Scan(&row, &c.Purpose, &c.Address, &c.SessionHash, &c.PendingHash, &c.Next, &c.FlowHash, &exp, &c.held)
	if err != nil {
		return nil, false
	}
	c.ExpiresAt = time.Unix(exp, 0)
	c.row = row
	return &c, true
}

// TakeEmailLink spends a challenge by its emailed link. The row is deleted
// before the expiry verdict (burn-then-check, as TakeConfirmation), so a link
// can never be retried into validity. A live one also takes its binding's
// other challenges with it: a successful sign-in ends the flow's others.
func (s *Store) TakeEmailLink(link string, now time.Time) (*EmailChallenge, bool) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, false
	}
	defer tx.Rollback()
	c, exp, err := scanEmailChallenge(tx.QueryRow(`SELECT `+challengeColumns+`
FROM email_challenges WHERE link_hash = ?`, hashToken(link)))
	if err != nil {
		return nil, false
	}
	if _, err := tx.Exec(`DELETE FROM email_challenges WHERE link_hash = ?`, hashToken(link)); err != nil {
		return nil, false
	}
	if now.Unix() > exp {
		if err := tx.Commit(); err != nil {
			return nil, false
		}
		return nil, false
	}
	if err := deleteBound(tx, c.Purpose, bindingOf(*c)); err != nil {
		return nil, false
	}
	if err := tx.Commit(); err != nil {
		return nil, false
	}
	return c, true
}

// TakeEmailCode checks a typed code against the challenge read by
// LiveEmailChallenge. One transaction: a challenge gone, expired or changed
// meanwhile is reported CodeGone (an expired one is deleted); a wrong code
// adds an attempt, and the fifth burns the challenge (CodeBurned); a right
// code deletes it, with its binding's other challenges, and reports CodeOK.
// On a held challenge every code is a wrong one: its code was never sent.
func (s *Store) TakeEmailCode(read *EmailChallenge, code string, now time.Time) (*EmailChallenge, CodeResult) {
	if read == nil || read.row == "" {
		return nil, CodeGone
	}
	tx, err := s.db.Begin()
	if err != nil {
		return nil, CodeGone
	}
	defer tx.Rollback()
	var mac, linkHash string
	var attempts int
	var held bool
	var c EmailChallenge
	var exp int64
	if err := tx.QueryRow(`SELECT `+challengeColumns+`, code_mac, link_hash, attempts, held
FROM email_challenges WHERE id_hash = ?`, read.row).
		Scan(&c.Purpose, &c.Address, &c.SessionHash, &c.PendingHash, &c.Next, &c.FlowHash, &exp, &mac, &linkHash, &attempts, &held); err != nil {
		return nil, CodeGone
	}
	c.ExpiresAt = time.Unix(exp, 0)
	if now.Unix() > exp || c.Purpose != read.Purpose {
		if _, err := tx.Exec(`DELETE FROM email_challenges WHERE link_hash = ?`, linkHash); err != nil {
			return nil, CodeGone
		}
		if err := tx.Commit(); err != nil {
			return nil, CodeGone
		}
		return nil, CodeGone
	}
	// A code minted under an earlier process's key can never match: report it
	// used up, but leave the row and its attempts alone so the link still works.
	if !strings.HasPrefix(mac, s.codeEpoch+":") {
		return nil, CodeGone
	}
	if held || !hmac.Equal([]byte(mac), []byte(s.codeMAC(linkHash, code))) {
		attempts++
		res := CodeWrong
		if attempts >= emailCodeAttempts {
			res = CodeBurned
			_, err = tx.Exec(`DELETE FROM email_challenges WHERE link_hash = ?`, linkHash)
		} else {
			_, err = tx.Exec(`UPDATE email_challenges SET attempts = ? WHERE link_hash = ?`, attempts, linkHash)
		}
		if err != nil {
			return nil, CodeGone
		}
		if err := tx.Commit(); err != nil {
			return nil, CodeGone
		}
		return nil, res
	}
	if _, err := tx.Exec(`DELETE FROM email_challenges WHERE link_hash = ?`, linkHash); err != nil {
		return nil, CodeGone
	}
	if err := deleteBound(tx, c.Purpose, bindingOf(c)); err != nil {
		return nil, CodeGone
	}
	if err := tx.Commit(); err != nil {
		return nil, CodeGone
	}
	return &c, CodeOK
}

func scanEmailChallenge(row *sql.Row) (*EmailChallenge, int64, error) {
	var c EmailChallenge
	var exp int64
	if err := row.Scan(&c.Purpose, &c.Address, &c.SessionHash, &c.PendingHash, &c.Next, &c.FlowHash, &exp); err != nil {
		return nil, 0, err
	}
	c.ExpiresAt = time.Unix(exp, 0)
	return &c, exp, nil
}

// KnownAddress reports whether the console already knows addr as a person:
// a user, an email sign-in method, a membership, or an unaccepted, unexpired
// invite. Sign-in mail to a known address is bounded by that address's own
// limits, not the console-wide cap (emailsignin_limits.go), so strangers'
// sends cannot use up the people who already have a way in. Callers pass
// addr canonical (trimmed, lower-cased).
func (s *Store) KnownAddress(ctx context.Context, addr string, now time.Time) (bool, error) {
	var known bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM users WHERE address = ?)
OR EXISTS (SELECT 1 FROM sign_in_methods WHERE kind = ? AND subject = ?)
OR EXISTS (SELECT 1 FROM memberships WHERE address = ?)
OR EXISTS (SELECT 1 FROM invites WHERE address = ? AND accepted_at = 0 AND expires_at >= ?)`,
		addr, MethodEmail, addr, addr, addr, now.Unix()).Scan(&known)
	return known, err
}
