// rootfsenv.go is the environment contract of a rootfs row's commands
// (rootfs apps Plan 3, D1). The web process's half is spawnRootfs's:
// rootfsVars over agentOwnedVars, with the generation's own socket. A
// rootfs process has no argv of the agent's, so its socket and database
// reach it as environment (rootfsVars), set after the file environment so
// a tenant's file cannot point either elsewhere. A launch file built from
// these variables goes through rootfsLaunchEnv, never childEnv, which
// starts from the agent's own environment (INV-5). Binary rows never come
// here: their argv carries --socket and --db. The environment is never
// logged.
package activator

import "github.com/carlosframework/platform/internal/registry"

// rootfsCmdVars is a carlos run's environment on a rootfs row: cmdVars over
// fileEnv, the file environment the run's generation launched with (no
// control or purge channel; CARLOS_HOST, CARLOS_REGION, CARLOS_DB and the
// run's id and directory set), then rootfsVars with the row's canonical
// socket and dbPath.
func (b *ExecBackend) rootfsCmdVars(rt registry.Route, fileEnv map[string]string, dbPath, runID, runDir string) map[string]string {
	return rootfsVars(b.cmdVars(rt, fileEnv, dbPath, runID, runDir), rt.Socket, dbPath)
}

// rootfsReleaseVars is a release command's environment on a rootfs row
// (Group R, D1): rootfsCmdVars over fileEnv, the environment the run role
// would launch with now (ReleaseEnv), without a run's id or directory: a
// release is no carlos run. The row's canonical socket and dbPath are set
// after the file environment, as for a run.
func (b *ExecBackend) rootfsReleaseVars(rt registry.Route, fileEnv map[string]string, dbPath string) map[string]string {
	return withoutVars(b.rootfsCmdVars(rt, fileEnv, dbPath, "", ""), "CARLOS_RUN_ID", "CARLOS_RUN_DIR")
}
