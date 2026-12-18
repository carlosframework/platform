package console

import (
	"context"
	"errors"
	"log"
	"net/http"
	"time"

	"github.com/carlosframework/platform/internal/objstore"
)

// Provision spends the account approval, or the plan's self-serve storage
// (#1076, storeselfserve.go), on one app. Grant owns retry and repair: a
// grant block without provisioning must still run the walk.
func (s *Server) handleAPIStoreProvision(w http.ResponseWriter, r *http.Request) {
	actor, acct, app, ok := s.apiAccountApp(w, r)
	if !ok {
		return
	}
	if s.refuseTemporary(w, acct, app, "give it object storage") {
		return
	}
	if s.cfg.Releases == nil {
		storeNoBucket(w)
		return
	}
	preCtx, preCancel := context.WithTimeout(r.Context(), storeTimeout)
	defer preCancel()
	if _, ok := s.storeProvisionAuthority(preCtx, w, acct, actor); !ok {
		return
	}
	p, _ := principalFrom(r.Context())
	if !s.storeWalkGates(w, p) {
		return
	}
	// The account lock from the key choice through the delivery (fleet
	// secrets key spec §5.2.1): a key replacement or a move cannot land
	// between them. Taken before the store walk lock and any app lock.
	defer s.lockAccount(acct.Sqid)()
	sealer, ok := s.storeSealKey(w, preCtx, acct, app)
	if !ok {
		return
	}
	// Region repeats the store's region exactly (objstore
	// GrantPlace.Named): the walk refuses a declaration elsewhere that it
	// does not name, or one that has since moved. Unscanned acknowledges
	// that a store in another region is not virus scanned. `{}` is the
	// ordinary request for a store in the deployment's own region.
	var req struct {
		Region    storeField `json:"region"`
		Unscanned storeAck   `json:"unscanned"`
	}
	if !readJSONStrictOne(w, r, &req, 8<<10) {
		return
	}
	region, _, ok := s.storeRegionParam(w, req.Region, true)
	if !ok {
		return
	}
	env, ok := s.storeEnvParam(w, r)
	if !ok {
		return
	}
	defer s.storeWalks.lock(acct.Sqid, app, env)()
	// The walk's deadline starts HERE rather than at the top of the handler.
	// This is the door that queues in ordinary use, and a request that waited
	// out a full-length walk ahead of it would otherwise reach the lock
	// holding a spent context and fail its first Get for no reason at all.
	ctx, cancel := context.WithTimeout(r.Context(), storeGrantTimeout)
	defer cancel()
	// A queued request may have waited while an operator revoked approval,
	// or the plan changed. An already-running walk completes; decline does
	// not tear down estate.
	auth, ok := s.storeProvisionAuthority(ctx, w, acct, actor)
	if !ok {
		return
	}
	if auth, ok = s.storeScanPreflight(ctx, w, acct, app, auth, env); !ok {
		return
	}
	rec, err := claimAppCall(s, ctx, acct, app, "store-provision", func(ctx context.Context) (*objstore.Record, error) {
		return objstore.GrantInRegion(ctx, s.cfg.Releases, s.cfg.StoreProvisioner, s.cfg.StoreDeployment,
			sealer, acct.Sqid, app, env, objstore.GrantPlace{Region: region, Unscanned: req.Unscanned.Value, ScanRequired: auth.scanRequired, Named: true},
			auth.by, auth.source, "", "", time.Now())
	})
	switch {
	case s.storeRegionWalkError(w, err):
		log.Printf("console: api store provision %s/%s: %v", acct.Sqid, app, err)
		return
	case errors.Is(err, objstore.ErrNotDeclared):
		jsonError(w, http.StatusConflict, "no store is declared for this app. run `carlos store create` first")
		return
	case errors.Is(err, objstore.ErrStoreNameTaken):
		log.Printf("console: api store provision %s/%s: %v", acct.Sqid, app, err)
		jsonError(w, http.StatusConflict, storeNameTakenMsg)
		return
	case err != nil:
		log.Printf("console: api store provision %s/%s: %v", acct.Sqid, app, err)
		jsonError(w, http.StatusBadGateway, "could not provision the store. re-run `carlos store create` to resume; after destroying a store, its bucket name may take time to become available again")
		return
	}
	s.audit(acct, app, actor, "store-provision", "provisioned a store in bucket "+storeBucketName(rec)+storeRegionSuffix(storeGrantRegion(rec))+storeEnvSuffix(env)+" (cli)")
	if auth.scanRequired {
		// The plan requires the store scanned (#1076). The store exists
		// now; if scanning does not come on, the member is told and
		// re-running `carlos store create` resumes here.
		if err := s.forceStoreScanning(ctx, sealer, acct, app, actor); err != nil {
			log.Printf("console: api store provision %s/%s: force scanning: %v", acct.Sqid, app, err)
			s.bumpSerial(ctx)
			if errors.Is(err, errScanRequiredEncrypted) {
				jsonError(w, http.StatusConflict, freeStorageCopy["store.scan_required.encrypted"])
				return
			}
			jsonError(w, http.StatusBadGateway, freeStorageCopy["store.scan_required.unfinished"])
			return
		}
		s.audit(acct, app, actor, "store-scan-grant", "the plan requires scanning: enabled scanning and enforcement on the store")
		if r, _, err := objstore.GetIn(ctx, s.cfg.Releases, acct.Sqid, app, env); err == nil && r != nil {
			rec = r
		}
	}
	s.bumpSerial(ctx)
	s.storeWalkReply(ctx, w, acct, app, env, rec)
}

func (s *Server) storeProvisionApproval(ctx context.Context, w http.ResponseWriter, acct *Account) (*objstore.Entitlement, bool) {
	e, _, err := objstore.GetEntitlement(ctx, s.cfg.Releases, acct.Sqid)
	if err != nil {
		log.Printf("console: api store provision %s: read entitlement: %v", acct.Sqid, err)
		jsonError(w, http.StatusBadGateway, "could not read the storage application. try again")
		return nil, false
	}
	if !e.Approved() {
		jsonError(w, http.StatusForbidden, "this account is not approved for object storage. run `carlos store apply` to ask for it")
		return nil, false
	}
	// Per-instance stores are environment stores, which are not scanned:
	// a plan that requires scanning gets none, approval or not (Paul, #1086
	// decision 8). This is the instance and seed create paths' gate, both
	// before the walk and again under its lock.
	if !s.refuseInstanceStoresIfScanned(w, acct) {
		return nil, false
	}
	return e, true
}

// refuseInstanceStoresIfScanned answers false, having refused on w, when
// acct's plan requires its stores scanned (storeScanRequired).
func (s *Server) refuseInstanceStoresIfScanned(w http.ResponseWriter, acct *Account) bool {
	scan, err := s.storeScanRequired(acct)
	if err != nil {
		log.Printf("console: instance store %s: plan limits: %v", acct.Sqid, err)
		jsonError(w, http.StatusBadGateway, "could not read the storage application. try again")
		return false
	}
	if scan {
		jsonError(w, http.StatusConflict, freeStorageCopy["store.scan_required.instance"])
		return false
	}
	return true
}
