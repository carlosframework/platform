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
	return storageVars(rt, rootfsVars(b.cmdVars(rt, fileEnv, dbPath, runID, runDir), rt.Socket, dbPath))
}

// rootfsTTYVars is a session's environment on a rootfs row (Plan 6 Task
// 8): ttyVars over fileEnv, the file environment the session's generation
// launched with (no run id or directory; TERM and CARLOS_SESSION_ID set),
// then rootfsVars with the row's canonical socket and dbPath.
func (b *ExecBackend) rootfsTTYVars(rt registry.Route, fileEnv map[string]string, dbPath, sessionID, term string) map[string]string {
	return storageVars(rt, rootfsVars(b.ttyVars(rt, fileEnv, dbPath, sessionID, term), rt.Socket, dbPath))
}

// rootfsReleaseVars is a release command's environment on a rootfs row
// (Group R, D1): rootfsCmdVars over fileEnv, the environment the run role
// would launch with now (ReleaseEnv), without a run's id or directory: a
// release is no carlos run. The row's canonical socket and dbPath are set
// after the file environment, as for a run.
func (b *ExecBackend) rootfsReleaseVars(rt registry.Route, fileEnv map[string]string, dbPath string) map[string]string {
	return withoutVars(b.rootfsCmdVars(rt, fileEnv, dbPath, "", ""), "CARLOS_RUN_ID", "CARLOS_RUN_DIR")
}

// rootfsWorkerVars is a rootfs worker's environment (Group W, D1): the
// file environment genEnv its web generation g launched with (that
// handle's LaunchEnv), the agent-owned variables as web got them, with
// g's control socket only when web's listener bound (haveControl), then
// rootfsVars with the row's canonical socket and dbPath. So a worker's
// launch file is web's, CARLOS_SOCKET aside: a worker serves nothing, and
// names the instance's socket, never a generation's.
func (b *ExecBackend) rootfsWorkerVars(rt registry.Route, g Gen, dbPath string, genEnv map[string]string, haveControl bool) map[string]string {
	rt.Stateless = g.Stateless
	return storageVars(rt, rootfsVars(b.agentOwnedVars(rt, g.Control, genEnv, haveControl), rt.Socket, dbPath))
}
