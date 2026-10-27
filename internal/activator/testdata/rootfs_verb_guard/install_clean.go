// The resident install guard's clean fixture (Plan 3 Task 8): an install
// through installProcLocked, writes to a member's and a wake's own fields
// of the same names, and reads of the entry's.
package activator

func (a *Service) installGuardClean(e *actEntry, m *genMember, w *wokenInstance, p Proc, g Gen) Gen {
	a.installProcLocked(e, nil, p, g)
	m.proc, m.gen = p, g
	w.proc, w.gen = p, g
	if e.proc != nil && e.rep != nil {
		return e.gen
	}
	return Gen{N: e.gen.N}
}
