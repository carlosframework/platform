// A rootfs worker's handle written around installRootfsWorkerLocked (Group
// W, W1.11): directly, in a tuple, through its address, in a literal, and
// by a namesake of the owner on another receiver.
package activator

func (a *Service) installGuardWorker(wk *rootfsWorker, p Proc) {
	wk.proc = p
}

func (a *Service) installGuardWorkerTuple(wk *rootfsWorker, p Proc) {
	wk.name, wk.proc = "jobs", p
}

func (a *Service) installGuardWorkerAddr(wk *rootfsWorker) *Proc {
	return &wk.proc
}

func (a *Service) installGuardWorkerLiteral(p Proc) *rootfsWorker {
	return &rootfsWorker{name: "jobs", proc: p}
}

func (s *shedChild) installRootfsWorkerLocked(wk *rootfsWorker, p Proc) {
	wk.proc = p
}
