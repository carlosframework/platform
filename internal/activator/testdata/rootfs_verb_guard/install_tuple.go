// The wake's old shape: replica and process in one assignment.
package activator

func (a *Service) installGuardTuple(e *actEntry, r Rep, p Proc) {
	e.rep, e.proc = r, p
}
