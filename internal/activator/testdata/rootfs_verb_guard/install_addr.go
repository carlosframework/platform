// The address of an entry's process taken, so a write needs no selector.
package activator

func (a *Service) installGuardAddr(e *actEntry, p Proc) {
	q := &e.proc
	*q = p
}
