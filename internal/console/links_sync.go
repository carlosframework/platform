package console

// The one writer of a link's channel in the hub registry (linked
// deployments spec §6.1; Paul's choice 1, 2026-11-10).
//
// syncLinkChannel is the only production caller of the registry's
// PutLinkChannel and RevokeLinkChannel. It reads the console's links row and
// writes the registry from that row alone: never a hash, a generation or a
// status taken from a request. Every event that changes a link changes the
// row first, in one console transaction (mint, rotate, unlink), and then
// asks for a sync. A sync may run late, twice or concurrently with another;
// the registry applies a channel write only at a higher generation and never
// after a revocation, so a sync that read an older row can only be refused,
// and the last word is always the row's current state.
//
// A sync that fails leaves the row unsynced (synced_generation below
// generation, or revoke_synced 0). linkSyncLoop finds those every ten
// seconds and syncs them again, and Task 5's link doors sync before every
// handler, so a failed registry write heals without any further call.

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/carlosframework/platform/internal/registry"
)

// linkSyncInterval is linkSyncLoop's period.
const linkSyncInterval = 10 * time.Second

// The stages syncLinkChannel reports to linkSyncHook (tests only).
const (
	linkSyncBeforeRead  = "before-read"
	linkSyncBeforeWrite = "before-write"
)

// linkReg is the registry a link sync writes.
func (s *Server) linkReg() (consoleRegistry, error) {
	if s.linkRegistry != nil {
		return s.linkRegistry()
	}
	return openRegistry(s.cfg.Registry)
}

// syncLinkChannel writes linkID's channel in the hub registry from the
// console's links row: PutLinkChannel at the row's generation with its
// token hash for a live link, RevokeLinkChannel for a revoked one. On
// success it records what the registry now holds (markLinkSynced). A link
// with no row is an error and writes nothing.
func (s *Server) syncLinkChannel(ctx context.Context, linkID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.linkSyncHook != nil {
		s.linkSyncHook(linkID, linkSyncBeforeRead)
	}
	row, err := s.store.linkRow(ctx, linkID)
	if err != nil {
		return fmt.Errorf("link %s: read: %w", linkID, err)
	}
	if row == nil {
		return fmt.Errorf("link %s: %w", linkID, ErrNoLink)
	}
	revoked := !row.RevokedAt.IsZero()
	if !revoked && row.accountGone {
		// A live link of an account that is gone (deleted outside the
		// deletion transactions, which revoke links themselves, or no row
		// at all) is ended on the console first, then revoked below like
		// any other: never kept active, and never an error every tick.
		if err := s.store.RevokeLink(linkID, time.Now()); err != nil {
			return fmt.Errorf("link %s: revoke for a gone account: %w", linkID, err)
		}
		revoked = true
	}
	reg, err := s.linkReg()
	if err != nil {
		return fmt.Errorf("link %s: open registry: %w", linkID, err)
	}
	if s.linkSyncHook != nil {
		s.linkSyncHook(linkID, linkSyncBeforeWrite)
	}
	// The registry calls take no context; a caller's deadline is honoured
	// up to here.
	if err := ctx.Err(); err != nil {
		return err
	}
	if revoked {
		if _, err := reg.RevokeLinkChannel(linkID); err != nil {
			return fmt.Errorf("link %s: revoke channel: %w", linkID, err)
		}
	} else {
		// applied is false for a write the registry already holds, or one
		// it refuses as older than what it holds or as after a
		// revocation: in every case the registry is at or past this row,
		// so the row is synced as far as this generation goes.
		if _, err := reg.PutLinkChannel(registry.LinkChannel{
			LinkID:     linkID,
			Account:    row.sqid,
			TokenHash:  row.tokenHash,
			Status:     "active",
			Generation: uint64(row.generation),
			CreatedAt:  row.CreatedAt,
		}); err != nil {
			return fmt.Errorf("link %s: put channel: %w", linkID, err)
		}
	}
	if err := s.store.markLinkSynced(linkID, row.generation, revoked); err != nil {
		return fmt.Errorf("link %s: record sync: %w", linkID, err)
	}
	return nil
}

// linkFirstSyncTimeout bounds the poll's background first sync up to its
// registry write (syncLinkChannel checks it between steps).
const linkFirstSyncTimeout = 10 * time.Second

// firstLinkSync writes a just-minted link's channel in the background. The
// poll that minted it has already committed the credential and must hand it
// over without waiting on the registry: a slow or failing registry costs the
// channel a later linkSyncLoop tick, never the token. Failures are logged.
// linkFirstSyncs lets a test wait for it.
func (s *Server) firstLinkSync(linkID string) {
	s.linkFirstSyncs.Add(1)
	go func() {
		defer s.linkFirstSyncs.Done()
		ctx, cancel := context.WithTimeout(context.Background(), linkFirstSyncTimeout)
		defer cancel()
		if err := s.syncLinkChannel(ctx, linkID); err != nil {
			log.Printf("console: link %s: first channel sync: %v (linkSyncLoop retries)", linkID, err)
		}
	}()
}

// linkSyncLoop runs linkSyncPass now and then every linkSyncInterval until
// ctx is done: the delivery retry for a channel write that failed. It reads
// only the console database and writes only the registry.
func (s *Server) linkSyncLoop(ctx context.Context) {
	t := time.NewTicker(linkSyncInterval)
	defer t.Stop()
	for {
		_ = s.jobs.Run(ctx, "LinkSync", s.linkSyncPass)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// linkSyncPass syncs every link the registry is behind on, then finishes
// every unlink whose apps rows outlived it. One link's failure does not
// stop the others; the pass returns them all joined.
func (s *Server) linkSyncPass(ctx context.Context) error {
	ids, err := s.store.linksNeedingSync()
	if err != nil {
		return fmt.Errorf("links needing sync: %w", err)
	}
	var errs []error
	for _, id := range ids {
		if err := s.syncLinkChannel(ctx, id); err != nil {
			errs = append(errs, err)
		}
	}
	// An unlink whose last step did not run (its sync failed, or the
	// account was reaped): the registry holds the revocation, so the
	// link's apps rows go now.
	revoked, err := s.store.revokedLinksHoldingApps()
	if err != nil {
		errs = append(errs, fmt.Errorf("revoked links holding apps: %w", err))
	}
	for _, id := range revoked {
		if err := s.dropLinkedApps(ctx, id); err != nil {
			errs = append(errs, fmt.Errorf("link %s: finish unlink: %w", id, err))
		}
	}
	// Public shares past their life, or switched off, or whose creator
	// left (shares.go).
	if err := s.shareSweep(ctx, time.Now()); err != nil {
		errs = append(errs, err)
	}
	// Member removals' door-key follow-up rides the same cadence
	// (memberrevoke.go): each row retries until its publishes land.
	if err := s.drainMemberRevocations(ctx, 0); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}
