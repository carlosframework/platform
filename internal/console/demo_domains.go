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

func (s *Server) demoMutationRefusal(acct *Account, app string) *doorRefusal {
	life, err := s.store.AppLife(acct.ID, app)
	if err != nil {
		log.Printf("console: demo mutation %s/%s: app life: %v", acct.Sqid, app, err)
		return &doorRefusal{Status: http.StatusServiceUnavailable, Msg: demoCopy["DEMO-CHECK-FAILED"]}
	}
	if life != nil && life.DemoID != "" {
		return &doorRefusal{Status: http.StatusConflict, Msg: demoCopy["DEMO-POLICY"]}
	}
	return nil
}

// Only the private publisher carries this authority through the create cores.
// A descriptor supplied to an ordinary create does not grant it.
type demoRecordCreateKey struct{}

func (s *Server) demoRecordReservation(ctx context.Context, rec provision.Record) error {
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
