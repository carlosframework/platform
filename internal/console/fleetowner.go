package console

// The fleet owner record (rootfs apps Plan 4 D7, Plan 2 deviation 2). A
// fleet box cannot read the platform registry, so it learns which account
// owns its fleet from release.FleetOwnerKey(acct, fleet) in the deployment
// store, and refuses every rootfs start (RFS-2-C04) until that record names
// the row's account. The console writes it from the fleet row: at create
// (handleAPIFleetNew), on the retry that repairs a failed create, and once
// per console start for every fleet (backfillFleetOwners). It is only ever
// created, and then only ever gains fleet secrets key fingerprints
// (recordFleetKeyFP, plan ruling R-4): hostops' fleet-owner family admits a
// create and that append, nothing else. Removing it belongs to the fleet
// removal change, which does not exist yet.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"slices"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// fleetOwnerWriteTimeout bounds one record write: the read, and the Put.
const fleetOwnerWriteTimeout = 10 * time.Second

// fleetKeyRecordAttempts bounds recordFleetKeyFP's read-append-Put loop
// against concurrent writers of the same record.
const fleetKeyRecordAttempts = 3

// errFleetOwnerConflict is a record at the key that does not name this
// fleet and account. It is never overwritten.
var errFleetOwnerConflict = errors.New("the fleet owner record names another account or fleet")

// writeFleetOwner puts the record create-only (If-None-Match "*"). An
// existing record that names the same fleet and account is success, with no
// write; one that names anything else, or does not parse, is an error and is
// never overwritten.
func (s *Server) writeFleetOwner(ctx context.Context, f registry.Fleet) error {
	st := s.cfg.Releases
	if st == nil {
		return errors.New("fleet owner record: no deployment store")
	}
	// Both are key segments; the registry validated the name at create, and
	// the account is the console's own sqid. Checked again here so a row
	// can never build a key outside accounts/<acct>/fleets/.
	if !release.ValidAccount(f.Account) || !registry.ValidTunnelName(f.Name) {
		return fmt.Errorf("fleet owner record: fleet %q of account %q is not a valid key", f.Name, f.Account)
	}
	ctx, cancel := context.WithTimeout(ctx, fleetOwnerWriteTimeout)
	defer cancel()
	key := release.FleetOwnerKey(f.Account, f.Name)
	if ok, err := fleetOwnerRecorded(ctx, st, key, f); err != nil || ok {
		return err
	}
	createdAt := f.CreatedAt
	if createdAt == 0 {
		createdAt = time.Now().Unix()
	}
	body, err := json.Marshal(release.FleetOwner{Fleet: f.Name, Account: f.Account, CreatedAt: createdAt})
	if err != nil {
		return err
	}
	_, err = st.Put(ctx, key, body, "")
	if errors.Is(err, release.ErrCASConflict) {
		// Another writer created it between the read and the Put (a second
		// console's backfill, a concurrent retry): judge what it wrote.
		ok, rerr := fleetOwnerRecorded(ctx, st, key, f)
		if rerr != nil {
			return rerr
		}
		if !ok {
			return fmt.Errorf("fleet owner record %s: %w", key, err)
		}
		return nil
	}
	if err != nil {
		return fmt.Errorf("fleet owner record %s: %w", key, err)
	}
	return nil
}

// fleetOwnerRecorded reads the record at key: (true, nil) when it names f's
// fleet and account, (false, nil) when there is none, and an error for a
// failed read or a record that names anything else. It decodes as the box
// does (internal/host fleetOwnerCheck), so the console never takes a record
// as written that the box would not accept.
func fleetOwnerRecorded(ctx context.Context, st release.Store, key string, f registry.Fleet) (bool, error) {
	body, _, err := st.Get(ctx, key)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read %s: %w", key, err)
	}
	if _, err := fleetOwnerNamed(key, body, f); err != nil {
		return false, err
	}
	return true, nil
}

// fleetOwnerNamed decodes the owner record body read from key and checks it
// names f's fleet and account: the one identity rule, for fleetOwnerRecorded
// and for the region keys' start check (fleetOwnerHistory). null and {}
// name nothing, so they fail it.
func fleetOwnerNamed(key string, body []byte, f registry.Fleet) (release.FleetOwner, error) {
	var rec release.FleetOwner
	if err := json.Unmarshal(body, &rec); err != nil {
		return rec, fmt.Errorf("read %s: %w", key, err)
	}
	if rec.Fleet != f.Name || rec.Account != f.Account {
		return rec, fmt.Errorf("%s: %w", key, errFleetOwnerConflict)
	}
	return rec, nil
}

// recordFleetKeyFP lists fp on f's bucket owner record: it creates the
// record, naming f and listing fp, when there is none, and otherwise appends
// fp (when it is not already listed) with If-Match on the etag it read.
// Nothing here ever removes a fingerprint, and a record naming another
// fleet or account is never written over (errFleetOwnerConflict).
func (s *Server) recordFleetKeyFP(ctx context.Context, f registry.Fleet, fp string) error {
	st := s.cfg.Releases
	if st == nil {
		return errors.New("fleet owner record: no deployment store")
	}
	if !release.ValidAccount(f.Account) || !registry.ValidTunnelName(f.Name) {
		return fmt.Errorf("fleet owner record: fleet %q of account %q is not a valid key", f.Name, f.Account)
	}
	ctx, cancel := context.WithTimeout(ctx, fleetOwnerWriteTimeout)
	defer cancel()
	key := release.FleetOwnerKey(f.Account, f.Name)
	for range fleetKeyRecordAttempts {
		body, etag, err := st.Get(ctx, key)
		var rec release.FleetOwner
		switch {
		case errors.Is(err, os.ErrNotExist):
			createdAt := f.CreatedAt
			if createdAt == 0 {
				createdAt = time.Now().Unix()
			}
			rec, etag = release.FleetOwner{Fleet: f.Name, Account: f.Account, CreatedAt: createdAt}, ""
		case err != nil:
			return fmt.Errorf("read %s: %w", key, err)
		default:
			if err := json.Unmarshal(body, &rec); err != nil {
				return fmt.Errorf("read %s: %w", key, err)
			}
			if rec.Fleet != f.Name || rec.Account != f.Account {
				return fmt.Errorf("%s: %w", key, errFleetOwnerConflict)
			}
			if slices.Contains(rec.SecretsKeyFPs, fp) {
				return nil
			}
		}
		rec.SecretsKeyFPs = append(rec.SecretsKeyFPs, fp)
		next, err := json.Marshal(rec)
		if err != nil {
			return err
		}
		_, err = st.Put(ctx, key, next, etag)
		if errors.Is(err, release.ErrCASConflict) {
			// Another writer moved the record between the read and the
			// Put: read it again and judge what it wrote.
			continue
		}
		if err != nil {
			return fmt.Errorf("fleet owner record %s: %w", key, err)
		}
		return nil
	}
	return fmt.Errorf("fleet owner record %s: still changing after %d attempts: %w", key, fleetKeyRecordAttempts, release.ErrCASConflict)
}

// backfillFleetOwners writes the record for every fleet ListFleets returns.
// It runs once per console start, is idempotent (a record already in place
// costs one read and no write), logs and continues past one fleet's error,
// and returns them all joined. A console with no deployment store or no
// registry has nothing to do.
func (s *Server) backfillFleetOwners(ctx context.Context) error {
	if s.cfg.Releases == nil || s.cfg.Registry == "" {
		return nil
	}
	reg, err := openRegistry(s.cfg.Registry)
	if err != nil {
		return fmt.Errorf("fleet owner backfill: open registry: %w", err)
	}
	fleets, err := reg.ListFleets()
	if err != nil {
		return fmt.Errorf("fleet owner backfill: list fleets: %w", err)
	}
	var errs []error
	for _, f := range fleets {
		if err := ctx.Err(); err != nil {
			errs = append(errs, fmt.Errorf("fleet owner backfill stopped before %s: %w", f.Name, err))
			break
		}
		if err := s.writeFleetOwner(ctx, f); err != nil {
			log.Printf("console: fleet owner backfill %s/%s: %v", f.Account, f.Name, err)
			errs = append(errs, fmt.Errorf("fleet %s: %w", f.Name, err))
		}
	}
	return errors.Join(errs...)
}

// RunFleetOwnerBackfill is backfillFleetOwners for cmd/console, started in
// its own goroutine with a bounded ctx so it never holds up serving. It
// logs the outcome; the next start tries again.
func (s *Server) RunFleetOwnerBackfill(ctx context.Context) {
	if err := s.backfillFleetOwners(ctx); err != nil {
		log.Printf("console: fleet owner backfill: %v", err)
	}
}
