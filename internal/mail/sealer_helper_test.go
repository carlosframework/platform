package mail

import (
	"crypto/ecdh"

	"github.com/carlosframework/platform/internal/appconfig"
)

// mailTestSealer is the sealer the walks now take (fleet secrets key, Task
// 6): pub for acct/app, bound or not as the deployment switch says, which is
// what appconfig.Seal chose before the walks took a sealer.
func mailTestSealer(pub *ecdh.PublicKey, acct, app string) appconfig.Sealer {
	return appconfig.NewSealer(pub, appconfig.Binding{Account: acct, App: app}, appconfig.BoundSealing())
}
