// The worker install guard's clean fixture (Group W, W1.11): an install
// through installRootfsWorkerLocked, a literal without a handle, and reads
// of the handle.
package activator

func (a *Service) installGuardWorkerClean(e *actEntry, p Proc) bool {
	wk := &rootfsWorker{name: "jobs", gen: 3}
	if !a.installRootfsWorkerLocked(e, wk, p) {
		return false
	}
	return wk.proc != nil && !wk.proc.Exited()
}
