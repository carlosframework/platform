package console

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/usage"
)

// The attribution start, usage/instances/@from.json (instance usage design
// §4). A host is never reused only from the hostname history's activation
// on, so the console records the first whole UTC month it can answer, and
// the activation that month rests on. It is written the first time this
// console holds the history verified active with the switch on, as the
// first day of the next month, and moved only on a real break (the history
// held active with another At), only forward. A check that is pending, or
// a start-up read that failed and is retrying, is not a break: it answers
// 503 and touches nothing.

// usageFromEvery is how often RunUsageFrom checks until @from is held.
const usageFromEvery = time.Minute

// usageFromAttempts bounds the re-reads after lost CAS races in one check.
const usageFromAttempts = 4

// usageFromAttemptTimeout bounds each of RunUsageFrom's checks, as the
// route bounds its own (instanceStoreTimeout): a stalled store read must
// not hold the check, and every request waiting on it, for ever. A
// variable only so a test can show the bound quickly.
var usageFromAttemptTimeout = instanceStoreTimeout

// usageFromVerdict is one check's answer: ok (Status 0) with the From held,
// or the route's refusal with its copy.
type usageFromVerdict struct {
	From   usage.InstanceFrom
	Status int    // 0 ok; 503 pending; 409 not active, or not started
	Msg    string // Task 0 copy
}

// instanceUsageState is the server's instance usage memory: its clock
// seam, the @from it holds, and the route's memo.
type instanceUsageState struct {
	// usageNow is the usage paths' clock seam: nil means time.Now. Tests
	// set it; nothing in production does.
	usageNow func() time.Time
	// usageFromTurn serialises the checks that touch the store, so one
	// process writes @from once. It is a one-slot channel rather than a
	// mutex so a waiter gives up when its own context ends
	// (acquireUsageFrom); made once (usageFromTurnOnce).
	usageFromTurn     chan struct{}
	usageFromTurnOnce sync.Once
	// usageFromHeld is the @from this process last read or wrote; nil
	// until then. Under usageFromHeldMu, never held across a store call.
	usageFromHeldMu sync.Mutex
	usageFromHeld   *usage.InstanceFrom
	usageMemo       usageMemo
}

func (s *Server) usageClock() time.Time {
	if s.usageNow != nil {
		return s.usageNow()
	}
	return time.Now()
}

// acquireUsageFrom takes the check's turn, or gives up with ctx's error
// when ctx ends first. The caller releases it with releaseUsageFrom.
func (s *Server) acquireUsageFrom(ctx context.Context) error {
	s.usageFromTurnOnce.Do(func() { s.usageFromTurn = make(chan struct{}, 1) })
	select {
	case s.usageFromTurn <- struct{}{}:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("console: instance usage: wait for the attribution start check: %w", ctx.Err())
	}
}

func (s *Server) releaseUsageFrom() { <-s.usageFromTurn }

// heldUsageFrom is the held @from when it rests on the activation at.
func (s *Server) heldUsageFrom(at time.Time) (usage.InstanceFrom, bool) {
	s.usageFromHeldMu.Lock()
	defer s.usageFromHeldMu.Unlock()
	if h := s.usageFromHeld; h != nil && h.Activation.Equal(at) {
		return *h, true
	}
	return usage.InstanceFrom{}, false
}

// errUsageOff is the check's error on a console with the switch off: it
// never writes @from there.
var errUsageOff = errors.New("console: instance usage is switched off")

// errUsageFromRaced is the check's error when @from kept changing under it.
var errUsageFromRaced = errors.New("console: instance usage: the attribution start kept changing under the check")

// firstOfNextMonth is the first day of the UTC month after now's.
func firstOfNextMonth(now time.Time) string {
	now = now.UTC()
	return time.Date(now.Year(), now.Month()+1, 1, 0, 0, 0, 0, time.UTC).Format(time.DateOnly)
}

// usageFromCheck answers whether the route may answer, and from when,
// from the held hostname history state alone (it never reads the history).
// Not active (or a console with host claims, which never activates it) is
// 409; unread or not yet verified is 503. Verified active, it holds the
// @from whose activation is the held At, writing or moving it first when
// needed. A store error is returned.
func (s *Server) usageFromCheck(ctx context.Context, now time.Time) (usageFromVerdict, error) {
	if !s.cfg.InstanceUsage {
		return usageFromVerdict{}, errUsageOff
	}
	st, verified := s.hostsCached()
	switch {
	case s.cfg.HostClaim:
		return usageFromVerdict{Status: http.StatusConflict, Msg: msgUsageNotActive}, nil
	case st.Mode == "":
		// The start-up read failed and StartHostsCheck is retrying.
		return usageFromVerdict{Status: http.StatusServiceUnavailable, Msg: msgUsagePending}, nil
	case st.Mode != provision.HostsModeActive:
		return usageFromVerdict{Status: http.StatusConflict, Msg: msgUsageNotActive}, nil
	case !verified:
		return usageFromVerdict{Status: http.StatusServiceUnavailable, Msg: msgUsagePending}, nil
	}
	if f, ok := s.heldUsageFrom(st.At); ok {
		return usageFromVerdict{From: f}, nil
	}
	// A request waiting here while another check stalls on the store gives
	// up at its own deadline (the route answers 503).
	if err := s.acquireUsageFrom(ctx); err != nil {
		return usageFromVerdict{}, err
	}
	defer s.releaseUsageFrom()
	if f, ok := s.heldUsageFrom(st.At); ok { // the check it waited for
		return usageFromVerdict{From: f}, nil
	}
	if s.cfg.Releases == nil {
		return usageFromVerdict{}, errors.New("console: instance usage: no deployment store")
	}
	for range usageFromAttempts {
		f, err := s.settleUsageFrom(ctx, st.At, now)
		if errors.Is(err, release.ErrCASConflict) {
			continue // another console wrote it first: read what it wrote
		}
		if err != nil {
			return usageFromVerdict{}, err
		}
		s.usageFromHeldMu.Lock()
		s.usageFromHeld = &f
		s.usageFromHeldMu.Unlock()
		return usageFromVerdict{From: f}, nil
	}
	return usageFromVerdict{}, errUsageFromRaced
}

// settleUsageFrom reads @from and makes it rest on the activation at:
// absent, it is created as the next month; present with that activation,
// it is kept; present with another (a break), From moves to the later of
// its own and the next month. A lost race is release.ErrCASConflict.
func (s *Server) settleUsageFrom(ctx context.Context, at, now time.Time) (usage.InstanceFrom, error) {
	raw, etag, err := s.cfg.Releases.Get(ctx, usage.InstanceFromKey)
	if errors.Is(err, os.ErrNotExist) {
		f := usage.InstanceFrom{From: firstOfNextMonth(now), Activation: at}
		return f, s.putUsageFrom(ctx, f, "")
	}
	if err != nil {
		return usage.InstanceFrom{}, fmt.Errorf("console: instance usage: read %s: %w", usage.InstanceFromKey, err)
	}
	old, err := decodeUsageFrom(raw)
	if err != nil {
		return usage.InstanceFrom{}, err
	}
	if old.Activation.Equal(at) {
		return old, nil
	}
	f := usage.InstanceFrom{From: max(old.From, firstOfNextMonth(now)), Activation: at}
	if err := s.putUsageFrom(ctx, f, etag); err != nil {
		return usage.InstanceFrom{}, err
	}
	log.Printf("console: instance usage: the hostname history was activated again (%s, was %s): counting by instance now starts on %s",
		at.UTC().Format(time.RFC3339), old.Activation.UTC().Format(time.RFC3339), f.From)
	return f, nil
}

// putUsageFrom writes f on ifMatch ("" is create-only).
func (s *Server) putUsageFrom(ctx context.Context, f usage.InstanceFrom, ifMatch string) error {
	raw, err := json.Marshal(f)
	if err != nil {
		return err
	}
	if _, err := s.cfg.Releases.Put(ctx, usage.InstanceFromKey, raw, ifMatch); err != nil {
		return fmt.Errorf("console: instance usage: write %s: %w", usage.InstanceFromKey, err)
	}
	return nil
}

// decodeUsageFrom parses @from, whose From must be a month's first day.
func decodeUsageFrom(raw []byte) (usage.InstanceFrom, error) {
	var f usage.InstanceFrom
	if err := json.Unmarshal(raw, &f); err != nil {
		return usage.InstanceFrom{}, fmt.Errorf("console: instance usage: parse %s: %w", usage.InstanceFromKey, err)
	}
	d, err := time.Parse(time.DateOnly, f.From)
	if err != nil || d.Day() != 1 {
		return usage.InstanceFrom{}, fmt.Errorf("console: instance usage: %s holds no month start (%q)", usage.InstanceFromKey, f.From)
	}
	return f, nil
}

// RunUsageFrom checks the attribution start at console start and every
// minute after, until @from is held, then returns: so @from is written
// once the history is verified active, whether or not anyone asks for
// usage. Started from cmd/console only when the switch is on.
func (s *Server) RunUsageFrom(ctx context.Context) {
	t := time.NewTicker(usageFromEvery)
	defer t.Stop()
	s.runUsageFrom(ctx, t.C)
}

// runUsageFrom is RunUsageFrom on tick (the test seam).
func (s *Server) runUsageFrom(ctx context.Context, tick <-chan time.Time) {
	if !s.cfg.InstanceUsage || s.cfg.HostClaim {
		return // nothing to write: off, or a history that never activates
	}
	for {
		v, err := s.usageFromAttempt(ctx)
		if err != nil {
			log.Printf("console: instance usage: check the attribution start: %v (checking again in a minute)", err)
		} else if v.Status == 0 {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-tick:
		}
	}
}

// usageFromAttempt is one of RunUsageFrom's checks, bounded by
// usageFromAttemptTimeout.
func (s *Server) usageFromAttempt(ctx context.Context) (usageFromVerdict, error) {
	ctx, cancel := context.WithTimeout(ctx, usageFromAttemptTimeout)
	defer cancel()
	return s.usageFromCheck(ctx, s.usageClock())
}
