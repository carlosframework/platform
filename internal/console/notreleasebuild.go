package console

import (
	"fmt"

	"github.com/carlosframework/platform/internal/release"
)

// consoleNotReleaseBuild is the startup warning for a console whose build is
// not a release version (#1060): build. copy SR-6-C05
const consoleNotReleaseBuild = "console: build %s is not a release version. features that need a minimum release stay off. run a release build"

// NotReleaseBuildWarning is the warning cmd/console logs once at start when
// this console's build is set but is not a release version, such as a
// commit hash stamped by a build from source. Every release floor stays
// off for such a build (a commit cannot be ordered against a release);
// this only says so. ok is false for a release build and for none at all.
func (s *Server) NotReleaseBuildWarning() (msg string, ok bool) {
	build := s.replicaBuild()
	if !release.NotReleaseBuild(build) {
		return "", false
	}
	return fmt.Sprintf(consoleNotReleaseBuild, build), true
}
