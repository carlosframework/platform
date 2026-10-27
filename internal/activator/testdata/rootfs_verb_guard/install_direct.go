// A direct write of an entry's process, around installProcLocked.
package activator

func (a *Service) installGuardDirect(e *actEntry, p Proc) {
	e.proc = p
}
