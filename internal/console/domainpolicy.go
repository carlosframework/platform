// Attach-door host policy (#82). #151 exports the shared validation spot
// for the domains door; when the branches merge these checks land there
// (Task 8) — the rules themselves are this file's contract:
//   - hostname shape only (ValidHostShape — apexes allowed, lowercase),
//   - never platform space: an attached domain is a foreign domain by
//     definition, so anything equal to or under the deployment's apps
//     domain is refused before any claim is written.
//
// First-writer-wins is NOT here: the claim's create-only write is the
// entire uniqueness check, and its refusal is the door's neutral
// "host unavailable".
package console

import (
	"strings"

	"github.com/carlosframework/platform/internal/provision"
)

func attachHostRefusal(host, appsDomain string) string {
	if !provision.ValidHostShape(host) {
		return "not a valid hostname"
	}
	if appsDomain != "" {
		if host == appsDomain || strings.HasSuffix(host, "."+appsDomain) {
			return "hosts under the platform's apps domain are assigned by the platform, not attached"
		}
	}
	return ""
}
