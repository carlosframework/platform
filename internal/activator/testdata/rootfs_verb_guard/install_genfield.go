// A write into the entry's generation through one of its fields, inside a
// closure.
package activator

func (a *Service) installGuardGenField(e *actEntry) {
	func() { e.gen.StagedPath = "/opt/x" }()
}
