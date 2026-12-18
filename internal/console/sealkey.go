package console

// sealKeyFor: the one answer to "which key does a secret for this app get
// sealed to" (fleet secrets key spec §5.2, plan Task 5).
//
// I1 (spec §2.1) rests here. A value sealed for app X of account A must open
// only on platform boxes (the deployment key) or on boxes of a fleet A owns.
// So this function returns exactly one of two keys: the key of the fleet the
// app is placed on, after checking that fleet belongs to A, or the
// deployment key for an app placed nowhere. With the deployment key come the
// keys of the regions that have one of their own and that the app's
// instances manifest names (appSealRegions; region secrets key spec, R1):
// each secret gets one more envelope per such region, so that region's
// boxes, which do not hold the deployment key, can read this app and no
// app that does not name them. Every other case is a refusal,
// never a fallback: a keyless fleet, a fleet of another account, an app or
// account it cannot find. The deployment key is never the answer for a
// fleet-placed app, because that app's boxes do not hold it and the
// operator's boxes would.
//
// It takes the account's sqid and resolves the row itself (spec A2): a
// caller that built an &Account{Sqid: ...} by hand has a zero ID, and the
// placement reads by ID would answer "not placed".
//
// It takes no lock. Callers that seal and write hold s.lockAccount(sqid)
// from this call through their write (§5.2.1); the lock is not reentrant,
// so taking it here would deadlock every one of them.

import (
	"context"
	"crypto/ecdh"
	"errors"
	"fmt"
	"log"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/registry"
)

var (
	// errUnknownAccount: the sqid names no live account.
	errUnknownAccount = errors.New("console: seal key: no account with that sqid")
	// errNoDeploymentKey: an app placed nowhere, on a console with no
	// CARLOS_SECRETS_PUBKEY.
	errNoDeploymentKey = errors.New("console: seal key: no deployment secrets key (CARLOS_SECRETS_PUBKEY)")
	// errDeploymentKeyUnreadable: the console's CARLOS_SECRETS_PUBKEY does
	// not parse. Wrapped with the parse error.
	errDeploymentKeyUnreadable = errors.New("console: seal key: the deployment secrets key (CARLOS_SECRETS_PUBKEY) cannot be read")
)

// errFleetNoSecretsKey: the app is placed on Fleet, which has no secrets key
// registered. Its message is the owner's fix.
type errFleetNoSecretsKey struct{ Fleet string }

func (e errFleetNoSecretsKey) Error() string {
	return fmt.Sprintf("%s has no secrets key, so apps placed on it cannot hold secrets. run carlos fleets secrets-key %s <pubkey> with a key from carlos secrets genkey", e.Fleet, e.Fleet)
}

// errUnknownApp: the account has no live app called App. A missing row is
// a refusal, never "not placed" (spec A2).
type errUnknownApp struct{ App string }

func (e errUnknownApp) Error() string {
	return fmt.Sprintf("no app called %s in this account. check the name with carlos apps list", e.App)
}

// errFleetNotOwned: the app's placement names a fleet that does not exist or
// belongs to another account. No door writes such a placement
// (placeAppTarget refuses it); this is the I1 backstop for a row that says
// so anyway. Not copy: the message names nothing of the other account and
// is for the log.
type errFleetNotOwned struct{ Fleet string }

func (e errFleetNotOwned) Error() string {
	return fmt.Sprintf("console: seal key: placement fleet/%s is not a fleet of this account", e.Fleet)
}

// sealKeyAbsent reports whether err is one of sealKeyFor's refusals that
// describe the app, not a fault: its fleet has no key (errFleetNoSecretsKey),
// it is placed nowhere on a console with no deployment key
// (errNoDeploymentKey), or it has no live row, such as an app in the Trash
// (errUnknownApp). A background walk skips such an app quietly and tries
// again next pass. Anything else (a store or registry read that failed, a
// placement naming a fleet that is not the account's) is a failure the walk
// reports.
func sealKeyAbsent(err error) bool {
	var keyless errFleetNoSecretsKey
	var unknown errUnknownApp
	return errors.As(err, &keyless) || errors.Is(err, errNoDeploymentKey) || errors.As(err, &unknown)
}

// sealChoice is sealKeyFor's reading of where an app's secrets go, before a
// sealer is built from it: the key, whether its envelopes are bound, and the
// fleet ("" for the deployment key).
type sealChoice struct {
	sqid  string
	pub   *ecdh.PublicKey
	bound bool
	fleet string
	// regions is the region keys every secret is sealed to as well, one
	// further envelope each (appSealRegions; region secrets key spec, R1).
	// Always empty for an app on a fleet: its boxes are the fleet's.
	regions []regionSecretsKey
}

// also is the public keys of c.regions, in order: NewSealer's further keys.
func (c sealChoice) also() []*ecdh.PublicKey {
	out := make([]*ecdh.PublicKey, 0, len(c.regions))
	for _, k := range c.regions {
		out = append(out, k.Pub)
	}
	return out
}

// sealKeyFor returns the sealer for every seal of acctSqid/app's config.
// See the file comment for the rules; chooseSealKey applies them.
func (s *Server) sealKeyFor(ctx context.Context, acctSqid, app string) (appconfig.Sealer, error) {
	c, err := s.chooseSealKey(ctx, acctSqid, app)
	if err != nil {
		return appconfig.Sealer{}, err
	}
	return appconfig.NewSealer(c.pub, appconfig.Binding{Account: c.sqid, App: app}, c.bound, c.also()...), nil
}

// chooseSealKey is sealKeyFor without the sealer: the config PUT, which
// checks what a client sealed and never seals itself, reads the fleet name
// for its refusals from here. sealKeyFor is this plus NewSealer, so the two
// cannot disagree.
func (s *Server) chooseSealKey(ctx context.Context, acctSqid, app string) (sealChoice, error) {
	acct, err := s.store.AccountBySqid(acctSqid)
	if err != nil {
		return sealChoice{}, fmt.Errorf("console: seal key: account %s: %w", acctSqid, err)
	}
	if acct == nil {
		return sealChoice{}, errUnknownAccount
	}
	found, err := s.store.HasAppIn(acct.ID, app)
	if err != nil {
		return sealChoice{}, fmt.Errorf("console: seal key: app %s/%s: %w", acct.Sqid, app, err)
	}
	if !found {
		return sealChoice{}, errUnknownApp{App: app}
	}
	name, row, err := s.placedFleet(acct, app)
	if err != nil {
		return sealChoice{}, err
	}
	if name == "" {
		pub, err := s.deploymentSealKey()
		if err != nil {
			return sealChoice{}, err
		}
		// The deployment key first, as ever, and a further envelope for
		// each region with a key of its own that the app's instances
		// manifest names. A manifest that cannot be read refuses the seal.
		regions, err := s.appSealRegions(ctx, acct.Sqid, app)
		if err != nil {
			return sealChoice{}, err
		}
		return sealChoice{sqid: acct.Sqid, pub: pub, bound: true, regions: regions}, nil
	}
	if row.SecretsPub == "" {
		return sealChoice{}, errFleetNoSecretsKey{Fleet: name}
	}
	pub, err := appconfig.ParsePublicKey(row.SecretsPub, "fleet "+name+" secrets key")
	if err != nil {
		return sealChoice{}, fmt.Errorf("console: seal key: %w", err)
	}
	if fp := appconfig.KeyFingerprint(pub); fp != row.SecretsKeyFP {
		// The door writes both from one parse; a row where they differ was
		// not written by it, and its key is not the one registered.
		return sealChoice{}, fmt.Errorf("console: seal key: fleet %s's key is %s but its row records %s", name, fp, row.SecretsKeyFP)
	}
	// Envelopes are always v2, fleet key or deployment key (hunt H3-M3).
	return sealChoice{sqid: acct.Sqid, pub: pub, bound: true, fleet: name}, nil
}

// placedFleet is the fleet acct's app is placed on, with its registry row,
// or "" and nil for an app placed nowhere. A placement that names no fleet,
// or a fleet that is not acct's own, is refused, never read as "not
// placed". chooseSealKey and relayConfigAcks (#966) both read it, so the
// fleet whose key seals an app's secrets is the fleet whose corner its
// config acks are read from.
func (s *Server) placedFleet(acct *Account, app string) (string, *registry.Fleet, error) {
	placement, reg, err := s.sealPlacement(acct, app)
	if err != nil {
		return "", nil, fmt.Errorf("console: seal key: placement of %s/%s: %w", acct.Sqid, app, err)
	}
	if placement == "" {
		return "", nil, nil
	}
	name, ok := registry.FleetPlacement(placement)
	if !ok {
		// Not a placement any door writes. Refused rather than read as
		// "not placed": the app may well run on a fleet.
		return "", nil, fmt.Errorf("console: seal key: %s/%s has placement %q, which names no fleet", acct.Sqid, app, placement)
	}
	row, err := reg.GetFleet(name)
	if err != nil {
		return "", nil, fmt.Errorf("console: seal key: fleet %s: %w", name, err)
	}
	if row == nil || row.Account != acct.Sqid {
		return "", nil, errFleetNotOwned{Fleet: name}
	}
	return name, row, nil
}

// sealPlacement is appPlacement (the store's column, then routes) with the
// registry it read. A console with no registry reads the column alone, and
// cannot resolve a fleet the column names: reg is nil then, and a fleet
// placement is an error.
func (s *Server) sealPlacement(acct *Account, app string) (string, consoleRegistry, error) {
	if s.cfg.Registry == "" {
		placement, err := s.store.AppPlacement(acct.ID, app)
		if err == nil && placement != "" {
			err = errors.New("this console has no registry to read the fleet from")
		}
		return placement, nil, err
	}
	reg, err := openRegistry(s.cfg.Registry)
	if err != nil {
		return "", nil, err
	}
	placement, err := s.appPlacement(reg, acct, app)
	return placement, reg, err
}

// deploymentSealKey parses the console's CARLOS_SECRETS_PUBKEY, with the two
// refusals the seal sites have always made.
func (s *Server) deploymentSealKey() (*ecdh.PublicKey, error) {
	if s.cfg.SecretsPub == "" {
		return nil, errNoDeploymentKey
	}
	pub, err := appconfig.ParsePublicKey(s.cfg.SecretsPub, "CARLOS_SECRETS_PUBKEY")
	if err != nil {
		return nil, fmt.Errorf("%w: %v", errDeploymentKeyUnreadable, err)
	}
	return pub, nil
}

// backfillAppPlacements writes the placement column from routes for every
// live app whose column is empty and whose routes say fleet/<f>
// (legacyFleetFromRoutes, which skips forward rows), so the column becomes
// the one authority (spec §5.2 step 2). It does not change any answer
// appPlacement gives: appPlacement already falls back to the same routes
// for those apps. That is why it need not finish before the first seal
// (plan ruling R-1).
//
// One route listing picks the candidates. Each candidate is then decided
// again under the account lock and its app lock, the lock placeAppTarget
// writes the column and the routes under, from a fresh read of both: a place
// or an unplace that committed after the listing is never overwritten, and a
// legacy app unplaced since never gets its old fleet back (backfillApp).
// Every app is tried, and the failures are joined.
func (s *Server) backfillAppPlacements(ctx context.Context) error {
	if s.cfg.Registry == "" {
		return nil
	}
	reg, err := openRegistry(s.cfg.Registry)
	if err != nil {
		return err
	}
	routes, err := reg.List()
	if err != nil {
		return err
	}
	accts, err := s.store.Accounts()
	if err != nil {
		return err
	}
	var errs []error
	for _, acct := range accts {
		apps, err := s.store.AppsIn(acct.ID)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", acct.Sqid, err))
			continue
		}
		for _, app := range apps {
			if err := ctx.Err(); err != nil {
				return errors.Join(append(errs, err)...)
			}
			placed, err := s.store.AppPlacement(acct.ID, app)
			if err != nil {
				errs = append(errs, fmt.Errorf("%s/%s: %w", acct.Sqid, app, err))
				continue
			}
			if placed != "" || legacyFleetFromRoutes(routes, acct.Sqid, app) == "" {
				continue
			}
			if backfillPlacementBeforeWrite != nil {
				backfillPlacementBeforeWrite(acct.Sqid, app)
			}
			target, err := s.backfillApp(ctx, reg, acct, app)
			if err != nil {
				errs = append(errs, fmt.Errorf("%s/%s: %w", acct.Sqid, app, err))
				continue
			}
			if target != "" {
				log.Printf("console: app placement backfill: %s/%s placed on %s, from its routes", acct.Sqid, app, target)
			}
		}
	}
	return errors.Join(errs...)
}

// backfillApp is one candidate of the backfill, decided under the account
// lock and then the app lock (the lock order of applocks.go), from the
// column and the routes as they are now. It writes, and returns, the fleet
// placement only if the column is still empty and the routes still say
// fleet/<f>; "" means it wrote nothing. The background goroutine holds no
// other lock, so neither is taken twice.
//
// The write is SetAppPlacementIfContext's (G6 Task 4): pinned to the
// incarnation read here, and never onto a born-HA app's row. Nothing
// deletes a purged app's routes, so a stale fleet/<f> route can outlive
// its app and name a born-HA app recreated under the same name; that app's
// region is its pool's, so the backfill leaves it unplaced and logs it.
func (s *Server) backfillApp(ctx context.Context, reg consoleRegistry, acct Account, app string) (string, error) {
	defer s.lockAccount(acct.Sqid)()
	defer s.lockApp(acct.Sqid, app)()
	placed, err := s.store.AppPlacement(acct.ID, app)
	if err != nil || placed != "" {
		return "", err
	}
	inc, live, err := s.store.AppIncarnationContext(ctx, acct.ID, app)
	if err != nil || !live {
		return "", err
	}
	routes, err := reg.List()
	if err != nil {
		return "", err
	}
	target := legacyFleetFromRoutes(routes, acct.Sqid, app)
	if target == "" {
		return "", nil
	}
	if backfillPlacementLocked != nil {
		backfillPlacementLocked(acct.Sqid, app)
	}
	ok, err := s.store.SetAppPlacementIfContext(ctx, acct.ID, app, inc, target)
	if err != nil {
		return "", err
	}
	if !ok {
		log.Printf("console: app placement backfill: %s/%s left unplaced: its routes say %s, but the app is born HA or changed meanwhile", acct.Sqid, app, target)
		return "", nil
	}
	return target, nil
}

// backfillPlacementBeforeWrite runs between the backfill's route listing
// and an app's locked decision. Test-only (TestBackfillAppPlacementsKeepsAConcurrentPlace);
// nil in production.
var backfillPlacementBeforeWrite func(sqid, app string)

// backfillPlacementLocked runs inside backfillApp's locks, after its reads
// and before its write. Test-only; nil in production.
var backfillPlacementLocked func(sqid, app string)

// RunAppPlacementBackfill is backfillAppPlacements for cmd/console, run in
// the goroutine that runs the fleet owner backfill, never holding up
// serving. It logs the outcome; the next start tries again.
func (s *Server) RunAppPlacementBackfill(ctx context.Context) {
	if err := s.backfillAppPlacements(ctx); err != nil {
		log.Printf("console: app placement backfill: %v", err)
	}
}
