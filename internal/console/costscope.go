package console

import (
	"time"

	"github.com/carlosframework/platform/internal/economics"
)

// CostScope is what the operator has declared about the deployment's AWS
// account (Config.CostScope). The zero value declares nothing: the account
// may hold non-CARLOS resources, so a pulled bill is stored BasisUnstated.
type CostScope struct {
	// AccountCarlosOnly (CONSOLE_COST_ACCOUNT_CARLOS_ONLY) says the AWS
	// account runs CARLOS and nothing else, so a Cost Explorer pull of the
	// whole account is CARLOS platform cost and is stamped BasisAccount.
	AccountCarlosOnly bool
}

// ceQuery is one Cost Explorer request through the ceCosts seam: the
// billing period, Start inclusive and End exclusive, as CE takes it.
type ceQuery struct {
	Start, End time.Time
}

// billBasisFor decides, for one bill period, what to ask Cost Explorer and
// which basis the resulting bill is stamped with. The query is the whole
// account either way; only the declared scope decides the basis.
func (s *Server) billBasisFor(start, end time.Time) (q ceQuery, basis string) {
	q = ceQuery{Start: start, End: end}
	if s.cfg.CostScope.AccountCarlosOnly {
		return q, economics.BasisAccount
	}
	return q, economics.BasisUnstated
}
