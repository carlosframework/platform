// An entry built with a process already on it.
package activator

func (a *Service) installGuardLiteral(p Proc, g Gen) *actEntry {
	return &actEntry{host: "shop.example.com", proc: p, gen: g}
}
