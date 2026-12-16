package console

import (
	"context"
	"log"
	"net/http"
	"strings"

	"github.com/carlosframework/platform/internal/provision"
)

// The zone stays reserved while admission is disabled; that switch is not a
// transfer of ownership to customer accounts.
func (s *Server) demoDomainReserved(host string) bool {
	domain := s.cfg.Demo.Domain
	host = strings.TrimPrefix(strings.ToLower(host), "*.")
	return domain != "" && (host == domain || strings.HasSuffix(host, "."+domain))
}

func (s *Server) demoMutationRefusal(ctx context.Context, acct *Account, app string) *doorRefusal {
	if ref := s.demoClaimMutationRefusal(ctx, acct.ID, app); ref != nil {
		return ref
	}
	life, err := s.store.AppLifeContext(ctx, acct.ID, app)
	if err != nil {
		log.Printf("console: demo mutation %s/%s: app life: %v", acct.Sqid, app, err)
		return &doorRefusal{Status: http.StatusServiceUnavailable, Msg: demoCopy["DEMO-CHECK-FAILED"]}
	}
	if life != nil && life.DemoID != "" {
		return &doorRefusal{Status: http.StatusConflict, Msg: demoCopy["DEMO-POLICY"]}
	}
	return nil
}

// demoDoorRefusal is demoMutationRefusal at the app doors' shared entry. It
// refuses exactly what that does; at the sign-in gate's doors a demo app is
// told so in their own words (copy: set.demo).
func (s *Server) demoDoorRefusal(r *http.Request, acct *Account, app string) *doorRefusal {
	ref := s.demoMutationRefusal(r.Context(), acct, app)
	if ref != nil && ref.Msg == demoCopy["DEMO-POLICY"] && strings.HasSuffix(r.Pattern, "/{app}/signin-gate") {
		ref.Msg = signinDemoMsg
	}
	return ref
}

// Only the private publisher carries this authority through the create cores.
// A descriptor supplied to an ordinary create does not grant it.
type demoRecordCreateKey struct{}

func (s *Server) demoRecordReservation(ctx context.Context, rec provision.Record) error {
	acct, err := s.store.AccountBySqid(rec.Account)
	if err != nil {
		return err
	}
	if acct != nil {
		if ref := s.demoClaimMutationRefusal(ctx, acct.ID, rec.App); ref != nil {
			return &hostsUsedError{*ref}
		}
	}

	if !s.demoDomainReserved(rec.Host) {
		return nil
	}
	if rec.Demo != nil && ctx.Value(demoRecordCreateKey{}) == rec.Demo.ID &&
		s.cfg.Demo.ValidateBinding(*rec.Demo, rec.Account, rec.App, rec.Host, rec.Demo.Lifetime, strings.TrimPrefix(rec.Region, "fleet/")) == nil &&
		rec.Region == "fleet/"+s.cfg.Demo.Fleet {
		return nil
	}
	return &hostsUsedError{doorRefusal{Status: http.StatusConflict, Msg: demoCopy["DEMO-POLICY"]}}
}
