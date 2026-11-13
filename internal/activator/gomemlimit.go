package activator

import (
	"strconv"

	"github.com/carlosframework/platform/internal/cgroup"
)

// goMemLimitVar is the Go runtime's soft memory limit. An instance's cgroup
// caps it (memory.max from its size, memory.high at 90 percent), but a Go
// runtime that is not told the cap keeps GOGC's headroom and meets the
// throttle or the OOM killer before its collector works hard (#991).
const goMemLimitVar = "GOMEMLIMIT"

// withGoMemLimit is childVars with GOMEMLIMIT defaulted for a binary
// instance's run process whose cgroup memory.max is limit.MemoryMax:
// cgroup.GoMemLimitOf, 80 percent, in bytes.
//
// It is a DEFAULT, never agent-owned: when fileEnv (the app's own layers,
// the rendered config and the instance's <host>.env) names GOMEMLIMIT at
// all, childVars is returned as it is, so the app's value runs verbatim,
// an empty or unparsable one included. A zero limit is a child the agent
// does not know to be capped, and gets nothing. The agent's own process
// environment is not the app's: a GOMEMLIMIT inherited from it (childEnv)
// is overridden by the default.
//
// Only the binary instance run paths call it (spawnChildFrom,
// spawnUnitFrom). A co-spawned sidecar shares its instance's cgroup, and a
// rootfs instance runs several processes under one limit, so 80 percent
// of the cap for each process would overcommit it. Seeds, commands and
// sidecar members (StartWorkerStaged) are left as they were.
func withGoMemLimit(childVars, fileEnv map[string]string, limit cgroup.Limit) map[string]string {
	if limit.MemoryMax <= 0 {
		return childVars
	}
	if _, set := fileEnv[goMemLimitVar]; set {
		return childVars
	}
	return withVar(childVars, goMemLimitVar, strconv.FormatInt(cgroup.GoMemLimitOf(limit.MemoryMax), 10))
}
