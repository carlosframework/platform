// Installs through package-level function literals, no FuncDecl in sight:
// a plain var, and one in a var block named like the owner's helper.
package activator

var installResident = func(e *actEntry, p Proc) { e.proc = p }

var (
	installResidentGen = func(e *actEntry, g Gen) {
		func() { e.gen = g }()
	}
)
