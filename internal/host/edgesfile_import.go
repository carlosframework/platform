package host

import (
	"time"

	"github.com/carlosframework/platform/internal/domains"
)

// importBoundTo reports whether acmeDir holds an imported certificate for
// alias (#1429) that would serve right now and whose binding names both the
// alias row's account AND its app: the edges-file writer's test for
// publishing an alias before its DNS points here.
//
// One read: domains.ReadImportedCert opens <acmeDir>/<alias>+import once
// (no symlink followed, no blocking on a FIFO, a regular file of at most 64
// KiB) and checks the key, the name and the dates on the bytes it read; the
// account and the app are checked here on the binding that same read
// returned, never on a second read of the file.
func importBoundTo(acmeDir, alias, account, app string, now time.Time) bool {
	if account == "" || app == "" {
		return false
	}
	b, _, ok := domains.ReadImportedCert(acmeDir, alias, now)
	return ok && b.Account == account && b.App == app
}
