package mailer

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"sync"
	"time"

	"github.com/aws/smithy-go"

	"github.com/carlosframework/platform/internal/release"
)

// absentOnDeniedStore is the mailer's one store (plan Task 5, round 1 P2-4,
// round 2 P3). The mailer's IAM user has s3:GetObject on three key
// patterns and no s3:ListBucket, so S3 answers a missing key with 403
// AccessDenied, not 404. This wrapper reads that denial as absent
// (os.ErrNotExist), and passes every other answer through. It wraps the
// store itself, not one read, so provision.GetRecord's read of an instance
// record is covered as well as the mailer's own sender and domain reads.
//
// Absent always refuses (SUBMISSION_OFF, ROUTE_NOT_ON_BOX or
// FROM_NOT_ALLOWED), so the mapping cannot admit anything. A denial is
// logged as one, at most once a minute per key prefix, so a broken policy
// is visible rather than mistaken for a real absence.
type absentOnDeniedStore struct {
	release.Store
	logf func(string, ...any)
	now  func() time.Time
	// cred is told of every read: a credential error, or a success that
	// clears one. Nil tells nothing.
	cred *credState

	mu     sync.Mutex
	logged map[string]time.Time
}

func newAbsentOnDeniedStore(s release.Store, logf func(string, ...any)) *absentOnDeniedStore {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	return &absentOnDeniedStore{Store: s, logf: logf, now: time.Now, logged: map[string]time.Time{}}
}

func (s *absentOnDeniedStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	body, etag, err := s.Store.Get(ctx, key)
	s.cred.note(err)
	if err != nil && accessDenied(err) {
		s.noteDenied(key, err)
		return nil, "", fmt.Errorf("mailer: %s: access denied, read as absent: %w", key, os.ErrNotExist)
	}
	return body, etag, err
}

// accessDenied is S3's answer to a GET the caller may not make, or to a
// missing key the caller may not list: the AccessDenied code, and nothing
// else (review round 1, Task 5 P2-2). Every other 403 (a bad or expired
// key, a skewed clock, a bare 403 with no code) is an error the caller
// answers 503, and a credential one fails the mailer's health.
func accessDenied(err error) bool {
	var apiErr smithy.APIError
	return errors.As(err, &apiErr) && apiErr.ErrorCode() == "AccessDenied"
}

// credState is the mailer's last word on its own key: the last credential
// error any AWS call answered, until a call succeeds. Healthy reports it,
// so a box whose key stopped working reports the mailer not armed.
type credState struct {
	mu  sync.Mutex
	err error
}

// note records one call's outcome: a credential error sets the state, a
// success clears it, and any other error leaves it.
func (c *credState) note(err error) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case err == nil:
		c.err = nil
	case credentialError(err):
		c.err = err
	}
}

func (c *credState) current() error {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

func (s *absentOnDeniedStore) noteDenied(key string, err error) {
	prefix := path.Dir(key)
	now := s.now()
	s.mu.Lock()
	last, seen := s.logged[prefix]
	report := !seen || now.Sub(last) >= time.Minute
	if report {
		s.logged[prefix] = now
	}
	s.mu.Unlock()
	if report {
		s.logf("mailer: read of %s denied, taken as absent (a missing object answers 403 without s3:ListBucket; if this object exists, the mailer's policy is wrong): %v", key, err)
	}
}
