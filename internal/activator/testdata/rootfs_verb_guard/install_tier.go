// The two owners are named with their receivers: a Tier write anywhere
// else is refused, a namesake of the tier helper on another receiver is
// not the helper (neither its Tier write nor any other is licensed), and
// neither is a namesake of installProcLocked on another receiver.
package activator

func (a *Service) installGuardTier(e *actEntry, g Gen) {
	e.gen.Tier = g.Tier
}

func (m *genMember) recordCurrentTierLocked(e *actEntry, p Proc) {
	e.gen.Tier = m.gen.Tier
	e.proc = p
}

func (s *shedChild) installProcLocked(e *actEntry, p Proc) {
	e.proc = p
}
