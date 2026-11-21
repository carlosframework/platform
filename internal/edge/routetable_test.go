package edge

// storeHosts publishes m as the routing table with no remote map: a test's
// stand-in for Reload. Here, in a _test.go file, because Reload is the only
// publisher of the table in the package's code (TestReloadIsTheOnlyPublisher).
func (e *Edge) storeHosts(m map[string]upstream) {
	e.upstreams.Store(&routeTable{hosts: m})
}
