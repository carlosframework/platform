package console

import (
	"context"
	"errors"
	"net/http"
	"os"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/hostclaim"
	"github.com/carlosframework/platform/internal/hostops"
	"github.com/carlosframework/platform/internal/provision"
)

func (s *Server) attachClaimFirstRoute(ctx context.Context, v namespaceView, acct *Account, app, host, channel, principal string) (attachResult, *doorRefusal) {
	// A regional claim of this app (#447, spec §6.3) never gains a
	// first-route record: read the claim before anything else, as the
	// claims-off paths do through AttachClaimProven. Only the caller's own
	// claim is answered here, so the refusal names no one else's hostname.
	switch c, err := domains.GetClaim(ctx, s.cfg.Releases, host); {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return attachResult{}, claimRefusal(host, err)
	case c.Account == acct.Sqid && c.App == app && c.Regional():
		return attachResult{}, claimRefusal(host, domains.ErrRegionalClaim)
	}
	if !s.domainProver(ctx, v, host, acct.Sqid)() {
		return attachResult{}, &doorRefusal{Status: http.StatusConflict, Msg: verifyGuidance(s.domainChallenge(host, acct.Sqid))}
	}
	request, err := s.beginClaimCreate(ctx, acct, app, host, principal, func(now time.Time, acquisition string) (hostops.Record, error) {
		rec := provision.Record{Schema: 1, Host: host, App: app, Account: acct.Sqid, Channel: channel, Kind: "static", CreatedBy: principal, Acquisition: acquisition}
		record, err := hostops.PrepareInstance(rec, now, s.cfg.claimPlacementRegion(rec.Region))
		record.VerifiedOwnership = true
		return record, err
	})
	if err != nil {
		return attachResult{}, claimResponseRefusal(err)
	}
	defer request.Close()
	err = request.Authority.RecordEffects(request.Context, request.Observed, request.Record)
	if err == nil {
		_, err = s.cfg.HostClaimOps.Complete(request.Context, host, request.Observed.Claim.Op.ID)
	}
	h := request.Observed.Claim.Holder
	result := attachResult{Claim: domains.Claim{Schema: 1, Host: host, Account: acct.Sqid, App: app, Acquisition: h.Acquisition, RecordIncarnation: h.Incarnation, OwnershipState: "active"}, Created: true, FirstRoute: true, Channel: channel}
	if err != nil {
		fresh, readErr := hostclaim.Read(context.WithoutCancel(ctx), s.cfg.Releases, host)
		if readErr != nil || fresh.Absent || fresh.Claim.Holder == nil || fresh.Claim.Holder.Incarnation != h.Incarnation || fresh.Claim.Op.ID != request.Observed.Claim.Op.ID {
			return attachResult{}, claimResponseRefusal(hostops.ErrPending)
		}
		result.OperationID = fresh.Claim.Op.ID
		result.OperationPhase = fresh.Claim.Op.Phase
		if result.OperationPhase == "" {
			result.OperationPhase = fresh.Claim.Op.Kind
		}
	}
	s.bumpSerial(ctx)
	return result, nil
}
