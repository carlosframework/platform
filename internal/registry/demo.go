package registry

// IsDemo treats any partial descriptor as marked, so malformed data cannot
// select ordinary activation. Full validation belongs to the policy gate.
func (t Route) IsDemo() bool {
	return t.DemoID != "" || t.DemoHost != "" || t.DemoLifetime != "" || t.DemoExpiresAt != 0
}
