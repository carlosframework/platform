package host

import (
	"strings"

	"github.com/carlosframework/platform/internal/status"
)

// resolveNameRegion reads STATUS_NAME_REGION, the region code a box's
// display name is themed for (status.DisplayName; spec
// 2026-10-25-regional-box-names-design.md). statusLoop calls it once.
//
// "" means no display name: the variable is unset, or this is a fleet box
// (CARLOS_FLEET set to anything, valid or not), whose operator already
// picked its name and whose report never reaches the shared fleet's page.
// An invalid code is logged once and also gives "", the degrade-don't-
// disable rule the status loop follows everywhere else.
func resolveNameRegion(getenv func(string) string, logf func(string, ...any)) string {
	code := strings.TrimSpace(getenv("STATUS_NAME_REGION"))
	if code == "" || strings.TrimSpace(getenv("CARLOS_FLEET")) != "" {
		return ""
	}
	if !status.ValidNameRegion(code) {
		logf("agent: STATUS_NAME_REGION=%q is not a region code (2 to 8 lowercase letters). this box shows no display name", code)
		return ""
	}
	return code
}
