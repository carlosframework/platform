package console

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/objstore"
	"github.com/carlosframework/platform/internal/release"
)

// Self-serve object storage from the plan (#1076). Until then an account
// provisioned a store only once an operator approved it (store
// entitlements, #381), whatever its plan's storage_self_serve said; that
// flag was printed and never read. Now a plan that sets it lets the
// member's own `carlos store create` provision the app's store, and a plan
// that also sets storage_scan_required gets virus scanning and its
// enforcement turned on as the store is made (forceStoreScanning).
//
// Two kinds of account keep needing an operator:
//   - a sponsored row (an operator's sponsorship, or the launch's): its
//     limits are "no limits", storage included, and approval was the one
//     gate on that spend. Sponsorship stays a reason to be generous with
//     caps, not a way round the approval queue.
//   - every account, for per-instance stores (instanceprivatestore.go):
//     those are many buckets per app, and stay an operator's call.
//
// An approved account keeps the approval path, and its stores are scanned
// only on request, as before.

// storeAuthority is why a store may be provisioned: who authorised the
// spend, under which grant source, and whether its scanning is required.
type storeAuthority struct {
	by           string
	source       string
	scanRequired bool
}

// storeSelfServe reports whether acct's plan lets it provision object
// storage itself, and whether the plan requires the stores scanned. Plans
// off, the exempt account and a sponsored row are never self-serve.
func (s *Server) storeSelfServe(acct *Account) (selfServe, scanRequired bool, err error) {
	l, err := s.EffectiveLimits(acct)
	if err != nil || l == nil || !l.StorageSelfServe {
		return false, false, err
	}
	if sp, err := s.planSponsored(acct); err != nil || sp {
		return false, false, err
	}
	return true, l.StorageScanRequired, nil
}

// storeScanRequired reports whether acct's plan requires its stores
// scanned (#1076), whatever authorised them (Astra #1076 R1 finding 1): an
// approved Free account's stores are scanned as a self-serve one's are. A
// sponsored row is not held to it, as it is not offered self-serve: its
// stores keep the behaviour they had before #1076.
func (s *Server) storeScanRequired(acct *Account) (bool, error) {
	l, err := s.EffectiveLimits(acct)
	if err != nil || l == nil || !l.StorageScanRequired {
		return false, err
	}
	sp, err := s.planSponsored(acct)
	return err == nil && !sp, err
}

// storeProvisionAuthority answers the provision door: the account's
// approval when it has one, else its plan's self-serve storage, else the
// existing refusal. actor is the member asking. Either way the plan
// decides whether the store must be scanned.
func (s *Server) storeProvisionAuthority(ctx context.Context, w http.ResponseWriter, acct *Account, actor string) (storeAuthority, bool) {
	e, _, err := objstore.GetEntitlement(ctx, s.cfg.Releases, acct.Sqid)
	if err != nil {
		log.Printf("console: api store provision %s: read entitlement: %v", acct.Sqid, err)
		jsonError(w, http.StatusBadGateway, "could not read the storage application. try again")
		return storeAuthority{}, false
	}
	if e.Approved() {
		scan, err := s.storeScanRequired(acct)
		if err != nil {
			log.Printf("console: api store provision %s: plan limits: %v", acct.Sqid, err)
			jsonError(w, http.StatusBadGateway, "could not read the storage application. try again")
			return storeAuthority{}, false
		}
		return storeAuthority{by: e.Decision.By, source: objstore.GrantSourceAccountApproval, scanRequired: scan}, true
	}
	selfServe, scan, err := s.storeSelfServe(acct)
	if err != nil {
		log.Printf("console: api store provision %s: plan limits: %v", acct.Sqid, err)
		jsonError(w, http.StatusBadGateway, "could not read the storage application. try again")
		return storeAuthority{}, false
	}
	if !selfServe {
		jsonError(w, http.StatusForbidden, "this account is not approved for object storage. run `carlos store apply` to ask for it")
		return storeAuthority{}, false
	}
	return storeAuthority{by: actor, source: objstore.GrantSourcePlan, scanRequired: scan}, true
}

// storeScanPreflight refuses, before anything is created, a self-serve
// store whose plan requires scanning that this deployment could not scan:
// an environment store (the scan doors cover the app's own store only), or
// a deployment with no engine or with scanning switched off. A store made
// anyway would be exactly the unscanned store the plan rules out.
//
// A store its member already attested client-encrypted is refused too: a
// scanner cannot read ciphertext, and the attestation is the member's to
// make, never this door's to overwrite.
//
// Every environment store is refused on such a plan, a re-run that would
// repair one made earlier (under a paid plan or an approval) included
// (Paul, #1086 decision 5): the scan doors cover the app's own store only,
// so a repaired environment store would be an unscanned store the plan
// rules out. A refused repair is logged with the store it names, so an
// operator can see which stores are affected.
func (s *Server) storeScanPreflight(ctx context.Context, w http.ResponseWriter, acct *Account, app string, a storeAuthority, env string) (storeAuthority, bool) {
	if !a.scanRequired {
		return a, true
	}
	if env != "" {
		if cur, _, err := objstore.GetIn(ctx, s.cfg.Releases, acct.Sqid, app, env); err == nil && cur != nil && cur.Provisioned != nil {
			log.Printf("console: store %s/%s environment %s: provision refused, the account's plan requires scanning and environment stores are not scanned; the existing store (bucket %s) is left as it is",
				acct.Sqid, app, env, cur.Provisioned.Bucket)
		}
		jsonError(w, http.StatusConflict, freeStorageCopy["store.scan_required.environment"])
		return a, false
	}
	rec, _, err := objstore.Get(ctx, s.cfg.Releases, acct.Sqid, app)
	if err != nil {
		log.Printf("console: api store provision %s/%s: read record: %v", acct.Sqid, app, err)
		jsonError(w, http.StatusBadGateway, "could not read the store record — try again")
		return a, false
	}
	if rec != nil && rec.Scanning != nil && rec.Scanning.Requested != nil && rec.Scanning.Requested.Encrypted {
		jsonError(w, http.StatusConflict, freeStorageCopy["store.scan_required.encrypted"])
		return a, false
	}
	// A plan that requires its stores scanned cannot have one outside the
	// scanner's region: refused before the walk, so no bucket is made there.
	if s.refuseForeignScan(w, rec) {
		return a, false
	}
	if s.cfg.StoreScanner == nil {
		jsonError(w, http.StatusServiceUnavailable, freeStorageCopy["store.scan_required.no_engine"])
		return a, false
	}
	on, err := release.AntivirusEnabled(ctx, s.cfg.Releases)
	if err != nil {
		log.Printf("console: api store provision: read antivirus record: %v", err)
		jsonError(w, http.StatusBadGateway, "could not read the scanning state — try again")
		return a, false
	}
	if !on {
		jsonError(w, http.StatusServiceUnavailable, freeStorageCopy["store.scan_required.no_engine"])
		return a, false
	}
	return a, true
}

var (
	errScanRequiredNoEngine  = errors.New("console: scanning required, but no engine is configured")
	errScanRequiredEncrypted = errors.New("console: scanning required on a store attested client-encrypted")
)

// forceStoreScanning turns virus scanning and its enforcement on for the
// app's own store, on the plan's authority rather than a member's request
// and an operator's grant (#1076): the member chose a plan whose storage is
// always scanned, and creating the store is the consent. It does what
// `carlos store scan request --plaintext`, `scan grant` and `scan enforce
// on` do together, in their order: the backend first, then the record, then
// the policy that carries the Deny. Idempotent: re-running the provision
// door resumes a store whose scanning did not finish.
//
// The caller holds the account lock (the grant door's rule, fleet secrets
// key spec §5.2.1) and passes the app's sealer.
func (s *Server) forceStoreScanning(ctx context.Context, sealer appconfig.Sealer, acct *Account, app, actor string) error {
	if s.cfg.StoreScanner == nil {
		return errScanRequiredNoEngine
	}
	rec, _, err := objstore.Get(ctx, s.cfg.Releases, acct.Sqid, app)
	if err != nil {
		return err
	}
	if rec == nil || rec.Provisioned == nil {
		return fmt.Errorf("console: force scanning %s/%s: the store is not provisioned", acct.Sqid, app)
	}
	if _, foreign := objstore.ForeignRegion(rec, s.cfg.StoreDeployment); foreign {
		return errScanForeignRegion
	}
	engine, _, err := s.cfg.StoreScanner.Provenance(ctx)
	if err != nil {
		return fmt.Errorf("scanning engine: %w", err)
	}
	deny := s.cfg.StoreScanner.Enforcement()
	bucket := rec.Provisioned.Bucket
	err = s.appMutation(ctx, acct, app, "store-scan-grant", func(ctx context.Context) error {
		if err := s.cfg.StoreScanner.EnsureEnabled(ctx, bucket); err != nil {
			return err
		}
		_, err := s.writeScanRecord(ctx, acct, app, func(rec *objstore.Record) error {
			now := time.Now().UTC()
			if rec.Scanning == nil {
				rec.Scanning = &objstore.ScanBlock{}
			}
			sc := rec.Scanning
			if sc.Requested != nil && sc.Requested.Encrypted {
				return errScanRequiredEncrypted
			}
			if sc.Requested == nil {
				sc.Requested = &objstore.ScanRequested{At: now, By: actor, Encrypted: false}
			}
			if sc.Enabled == nil {
				sc.Enabled = &objstore.ScanEnabled{Engine: engine, At: now, By: actor}
			}
			if s.cfg.CallbackSigner != nil && sc.WebhookGen == 0 {
				gen, err := randomWebhookGeneration()
				if err != nil {
					return err
				}
				sc.WebhookGen = gen
			}
			d := deny
			sc.Enforce = &d
			return nil
		})
		return err
	})
	if err != nil {
		return err
	}
	return s.appMutation(ctx, acct, app, "scan-regrant", func(ctx context.Context) error {
		if err := s.regrantForScanning(ctx, sealer, acct, app, actor); err != nil {
			return err
		}
		if s.cfg.CallbackSigner == nil {
			return nil
		}
		_, _, err := s.convergeCallbackKey(ctx, acct, app)
		return err
	})
}

// storeScanRequiredFor reports whether rec's account's plan requires its
// stores scanned, whatever authorised rec: such a store may not be attested
// client-encrypted, which would leave the plan's scanning nothing to read.
func (s *Server) storeScanRequiredFor(acct *Account, rec *objstore.Record) (bool, error) {
	if rec == nil {
		return false, nil
	}
	return s.storeScanRequired(acct)
}
