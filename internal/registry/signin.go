package registry

// Gated reports whether the route is behind a gate of either kind: a
// password gate (Gate) or a sign-in gate (SignIn; spec
// docs/superpowers/specs/2026-12-07-signin-gate-design.md §5.2). It is the
// one answer to "is this route gated" in the edge, the host and the
// converge (cacheability, asset and page publication, prefix targets);
// only the sites that must tell the two gates apart test the fields
// themselves, and TestSigninGateTestsUseGated names them. A row carrying
// SignIn with no Gate is never written by the converge; it is still gated
// here, so it fails closed.
func (t Route) Gated() bool {
	return t.Gate != "" || t.SignIn != ""
}
