// A negative fixture of TestOnlySealKeyForBuildsSealers. Its declarations
// are appended to the real internal/console/sealkey.go: a second NewSealer
// in that file, outside sealKeyFor.
package console

import (
	"context"

	"github.com/carlosframework/platform/internal/appconfig"
)

// sealKeyForOtherApp reuses the app's choice for another app's binding.
func (s *Server) sealKeyForOtherApp(ctx context.Context, acctSqid, app, other string) (appconfig.Sealer, error) {
	c, err := s.chooseSealKey(ctx, acctSqid, app)
	if err != nil {
		return appconfig.Sealer{}, err
	}
	return appconfig.NewSealer(c.pub, appconfig.Binding{Account: c.sqid, App: other}, c.bound), nil
}
