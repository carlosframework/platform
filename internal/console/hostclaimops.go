package console

import (
	"context"
	"errors"
	"log"
	"os"
	"time"

	"github.com/carlosframework/platform/internal/hostclaim"
	"github.com/carlosframework/platform/internal/hostops"
	"github.com/carlosframework/platform/internal/provision"
)

func (s *Server) retireHostRecord(ctx context.Context, h signinHold, ref provision.RetireRef) error {
	// Before anything is deleted: the canary-retire guard's evidence, in
	// memory, that this app lost a record just now (recentRecordDeletion),
	// and the hostname history's check of the app's records while the
	// start-up check runs. A delete that then fails costs at most a retire
	// held back for channelSettle. Every other console path that deletes a
	// record does the same.
	key := provision.RecordKey(ref.Account, ref.App, ref.Host)
	if ref.Family == "sidecar" {
		key = provision.SidecarRecordKey(ref.Account, ref.App, ref.Name)
	}
	if err := s.beginRecordDeletion(ctx, ref.Account, ref.App, key); err != nil {
		return err
	}
	// And noted again once the delete is over, whatever it answered: a note
	// made only before could predate a sign-in touch that a delete
	// finishing after it would then hide (spec §4.2, item 9).
	defer func() { s.noteRecordDeletion(ref.Account, ref.App, time.Now()) }()
	if s.cfg.HostClaim {
		// The claim chain does not ask the fleet seed hold (fleetSeedHold).
		// That is safe only because a claim console never admits a seed:
		// every seed door refuses it (seedClaimConsoleRefusal, and
		// seedFleetReady asks first), so no fleet file seed's record is
		// ever retired here. A claim console that admits seeds must add
		// the hold to this branch first.
		return s.retireClaimHostRecord(ctx, ref)
	}
	if ref.Family == "instance" && lifetimesUnit(ctx) {
		// Claims-off, admitted on: a retirement through a tombstone, bound to
		// the caller's own expectation (lifetimes_retire.go).
		return s.retireRecordWithLifetime(ctx, h, ref.Account, ref.App, ref.Host, ref.Expect)
	}
	var claims provision.ClaimRetirer
	if s.cfg.HostClaimOps != nil {
		claims = s.cfg.HostClaimOps
	}
	if ref.Family == "instance" {
		return s.retireLegacyInstanceRecord(ctx, h, ref)
	}
	return provision.RetireRecord(ctx, s.cfg.Releases, ref, provision.RetireOptions{HostClaim: s.cfg.HostClaim, Claims: claims})
}

// retireLegacyInstanceRecord is a claims-off instance retirement with
// lifetimes off: the fleet seed hold (fleetSeedHold, Task 16 review P1-1)
// asked of the record as it reads now, and the delete bound to that read
// (review round 2, P2-A). With lifetimes off no lock orders it against a
// create (the create door holds only the account lock, and a detach none),
// so an unconditional delete could remove a fleet file seed written at the
// host after the hold was asked. release.DeleteIfMatch on the read's etag
// deletes only the body the hold saw: a record written since answers
// release.ErrCASConflict, which every caller's failure branch answers as
// "try again", and the next try asks the hold of it. An absent key is
// done, as lifetimes on answers it. A body whose region and seed cannot be
// read is refused (fleetSeedHoldRaw fails closed, slice 3 review P3-1).
func (s *Server) retireLegacyInstanceRecord(ctx context.Context, h signinHold, ref provision.RetireRef) error {
	// The read is the judged reader's (observeRecord): with lifetimes off it
	// is the plain read, with the stored bytes and their etag.
	obs := s.observeRecord(ctx, ref.Account, ref.App, ref.Host)
	switch {
	case obs.Verdict == provision.LifetimeUnreadable:
		return obs.Err
	case !obs.Present:
		return nil
	}
	if err := fleetSeedHoldRaw(ref.Host, obs.Raw); err != nil {
		return err
	}
	key := provision.RecordKey(ref.Account, ref.App, ref.Host)
	if err := s.deleteRecordIfMatch(ctx, h, ref.Account, ref.App, key, obs.ETag); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
func (s *Server) adoptHostRecord(ctx context.Context, key string) (hostclaim.Observed, error) {
	if !s.cfg.HostClaim || s.cfg.HostClaimOps == nil {
		return hostclaim.Observed{}, hostops.ErrContract
	}
	rec, err := hostops.ReadRecord(ctx, s.cfg.Releases, key)
	if err != nil {
		return hostclaim.Observed{}, err
	}
	return s.cfg.HostClaimOps.Adopt(ctx, rec)
}

const claimRecoveryInterval = 2 * time.Minute

// Called by serve, never NewServer. Tests can invoke the one-pass method.
func (s *Server) StartClaimRecoveryPass(ctx context.Context) {
	if !s.cfg.HostClaim {
		return
	}
	if s.cfg.HostClaimOps == nil {
		log.Printf("console: claim recovery: %v", hostops.ErrContract)
		return
	}
	t := time.NewTicker(claimRecoveryInterval)
	defer t.Stop()
	for {
		if err := s.jobs.Run(ctx, "StartClaimRecoveryPass", s.RunClaimRecoveryPass); err != nil {
			log.Printf("console: claim recovery: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
func (s *Server) claimRecoveryPass(ctx context.Context) error {
	if !s.cfg.HostClaim {
		return nil
	}
	if s.cfg.HostClaimRecovery == nil {
		return hostops.ErrContract
	}
	if a := s.cfg.ClaimAuthority; a != nil && a.Control != nil {
		return errors.Join(a.Control.RecoveryPass(ctx, *s.cfg.HostClaimRecovery), a.Control.SweepWakeResets(ctx, hostops.WakeResetTransport{Store: a.Store, Directory: a.Directory, Now: a.Now}))
	}
	return s.cfg.HostClaimRecovery.Pass(ctx)
}
