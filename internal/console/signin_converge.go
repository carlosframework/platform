package console

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/carlosframework/platform/internal/gate"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// The converge (#852, spec §5.2): the one write that adds, changes or
// removes a record's sign-in gate. Only the finisher calls it.

const (
	// signinConvergeWithin bounds one converge's store calls.
	signinConvergeWithin = 10 * time.Second
	// signinConvergeAttempts bounds its restarts after a lost CAS.
	signinConvergeAttempts = 3
)

// errSigninConvergeRecord marks a converge the record itself refuses: it is
// gone, or cannot carry the gate. Trying again changes nothing.
var errSigninConvergeRecord = errors.New("console: sign-in converge: the record cannot be switched over")

// convergeSigninGate makes the record the gate was set on (row.Host) agree with its signin_gates
// row and answers the row it made it agree with, nil when there is none, and
// whether it wrote. On: a hash of a secret nobody is told, fresh for each
// generation, and signin with the row's generation and gid, in one write, so
// no box ever reads the app ungated. Off: both are removed, and only from a
// record that carries signin, so a member's own password is never touched.
// Each write is a CAS on the bytes read, and a lost one reads again.
//
// The caller holds h, the shape lock, so no set or clear moves the row
// meanwhile; ctx is an admitted mutating unit's. The app lock is taken here.
// On a store with no atomic conditional write it reads and writes nothing.
func (s *Server) convergeSigninGate(ctx context.Context, h signinHold, accountID int64, app string) (row *signinGate, wrote bool, err error) {
	if !h.held() {
		return nil, false, errSigninNoHold
	}
	if !s.signinStoreAtomic() {
		return nil, false, errSigninStoreNotAtomic
	}
	ctx, cancel := context.WithTimeout(ctx, signinConvergeWithin)
	defer cancel()
	ctx = s.recordCtx(ctx, unitFrom(ctx))
	sqid := accountSqid(accountID)
	err = s.withRecordLock(sqid, app, func() error {
		if row, err = signinGateRow(ctx, s.store.db, accountID, app); err != nil || row == nil {
			return err
		}
		for range signinConvergeAttempts {
			wrote, err = s.convergeSigninOnce(ctx, sqid, *row)
			if !errors.Is(err, release.ErrCASConflict) {
				return err
			}
		}
		return err
	})
	return row, wrote, err
}

// convergeSigninOnce is one read and at most one write.
func (s *Server) convergeSigninOnce(ctx context.Context, sqid string, row signinGate) (wrote bool, err error) {
	host := row.Host
	obs := s.observeRecord(ctx, sqid, row.App, host)
	if done, err := s.signinRecordAgrees(obs, row); done || err != nil {
		return false, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(obs.Raw, &fields); err != nil {
		return false, fmt.Errorf("%w: %s: %w", errSigninConvergeRecord, host, err)
	}
	if row.State == signinOn {
		hash, err := signinUnknowableHash()
		if err != nil {
			return false, err
		}
		if fields["gate"], err = json.Marshal(hash); err != nil {
			return false, err
		}
		if fields["signin"], err = json.Marshal(s.signinWant(row)); err != nil {
			return false, err
		}
	} else {
		delete(fields, "gate")
		delete(fields, "signin")
	}
	body, err := json.Marshal(fields)
	if err != nil {
		return false, err
	}
	_, _, err = provision.WriteRecord(provision.WithSigninConverge(ctx), s.cfg.Releases, provision.RecordKey(sqid, row.App, host), obs.Raw, body, obs.ETag)
	if errors.Is(err, provision.ErrSigninProtected) {
		return false, fmt.Errorf("%w: %s: %w", errSigninConvergeRecord, host, err)
	}
	return err == nil, err
}

// signinWant is the signin field a record has when it agrees with an on row.
func (s *Server) signinWant(row signinGate) provision.SignInGate {
	return provision.SignInGate{Console: s.cfg.Origin, Gen: row.Gen, GID: row.GID}
}

// signinRecordAgrees reports whether an observed record agrees with the row:
// on, the live record carries exactly the row's signin and a hash; off, it
// carries no signin, or there is no record. obs is a judged read of the
// row's own host, so an absence is that record's and not another name's. A
// record that could not be read
// is an error, and one that cannot be what an on row needs is
// errSigninConvergeRecord.
func (s *Server) signinRecordAgrees(obs provision.Observation, row signinGate) (bool, error) {
	if obs.Verdict == provision.LifetimeUnreadable {
		return false, fmt.Errorf("console: sign-in converge: read the record: %w", obs.Err)
	}
	if row.State != signinOn && !obs.Present {
		return true, nil
	}
	if !obs.Present || obs.Rec == nil || (row.State == signinOn && (obs.Verdict != provision.LifetimeValid || obs.Rec.Retired)) {
		return false, fmt.Errorf("%w: %w", errSigninConvergeRecord, errors.Join(obs.Err, os.ErrNotExist))
	}
	if row.State == signinOn {
		return obs.Rec.SignIn != nil && *obs.Rec.SignIn == s.signinWant(row) && obs.Rec.Gate != "", nil
	}
	return obs.Rec.SignIn == nil, nil
}

// signinUnknowableHash is the password hash a sign-in record keeps for boxes
// that predate sign-in: of 32 random bytes that are told to nobody.
func signinUnknowableHash() (string, error) {
	b, err := signinRandom(32)
	if err != nil {
		return "", err
	}
	return gate.Hash(hex.EncodeToString(b))
}
