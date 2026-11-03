package console

import (
	"net/http"
	"strings"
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
		return &doorRefusal{http.StatusServiceUnavailable, demoCopy["DEMO-POLICY"]}
	}
	if life != nil && life.DemoID != "" {
		return &doorRefusal{http.StatusConflict, demoCopy["DEMO-POLICY"]}
	}
	return nil
}
