// A negative fixture of TestOnlySealKeyForBuildsSealers, laid over
// internal/console: chooseSealKey read outside sealKeyFor and the config
// PUT's check.
package console

import "context"

func (s *Server) sealGuardChoose(ctx context.Context, acctSqid, app string) (string, error) {
	c, err := s.chooseSealKey(ctx, acctSqid, app)
	return c.fleet, err
}
