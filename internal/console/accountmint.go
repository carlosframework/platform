package console

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/carlosframework/platform/internal/domains"
)

// mintAccount creates an account owned by addr: the next free id allocated in
// the bucket, its frozen sqid, and the console DB rows.
//
// The bucket write comes FIRST and is no longer best-effort, because it is now
// the allocator: the id is claimed by a create-only manifest write, which is
// what stops two boxes minting the same integer at the same moment. A console
// row whose manifest never landed would be an account that vanishes on the
// next rebuild — worse than a "new account" button that reports the outage.
//
// The name is NOT validated here: auto-mint names personal accounts by
// keymail address, and landing must never refuse a name (spec §1).
func (s *Server) mintAccount(ctx context.Context, name, ownerAddr string) (*Account, error) {
	// The owner is a STORED principal (a session's or token's address), so it
	// is used exactly and never canonicalised (identity.go). A legacy
	// non-canonical one (Sam@...) is refused here, before any bucket write:
	// otherwise MintAccount would write sam@ into the manifest while the local
	// membership said Sam@, and the next materialisation would hand the
	// account to the lower-case twin. Past this check the manifest owner and
	// the membership are the same exact string.
	if !isCanonicalIdentity(ownerAddr) {
		return nil, fmt.Errorf("console: %w: %q", errNonCanonicalOwner, ownerAddr)
	}
	// Every door opens an account through here, so this is where a closed
	// console says no (signups.go).
	if err := s.checkMayOpen(ownerAddr); err != nil {
		return nil, err
	}
	now := time.Now()
	id, sqid, err := domains.MintAccount(ctx, s.cfg.Releases, name, ownerAddr, now)
	if err != nil {
		return nil, err
	}
	// The default-on analytics setting is written after the manifest and
	// before the membership is published, so an account that exists for its
	// owner always has it. A failure is handled like a failed CreateAccount
	// below: the account is stranded and the caller reports the outage.
	if err := s.startNewAccountAnalytics(ctx, sqid); err != nil {
		log.Printf("console: minted account %s (id %d, %q) into the bucket but could not turn analytics on: "+
			"%v — accounts/%s/account.json is stranded with no owner", sqid, id, name, err, sqid)
		return nil, err
	}
	if err := s.store.CreateAccount(id, sqid, name, ownerAddr, now); err != nil {
		// The manifest already landed, so the id is claimed and there is now an
		// account in the bucket with no console row. Nobody can open it until
		// the next materialization, which adopts the owner the manifest names;
		// the next mint simply takes the id after it. But without this line the
		// only trace is a 500 in the user's browser: name the sqid so the
		// stranded account can be found and either adopted with
		// `console member -add … -role owner` or deleted from the bucket.
		log.Printf("console: minted account %s (id %d, %q) into the bucket but could not record it "+
			"locally: %v — accounts/%s/account.json is stranded with no owner", sqid, id, name, err, sqid)
		return nil, err
	}
	if err := s.store.SetLastAccount(ctx, ownerAddr, id); err != nil {
		log.Printf("console: set last account for %s: %v", ownerAddr, err)
	}
	acct := &Account{ID: id, Sqid: sqid, Name: name, Role: RoleOwner, CreatedAt: now}
	s.auditAccountCreated(acct, ownerAddr)
	return acct, nil
}
