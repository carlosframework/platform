package edge

// SawWireEnd reports whether name is still registered and the hub has read
// the end of its wire (or its connection takes no new streams): for the
// external fleet tests.
func (h *TunnelHub) SawWireEnd(name string) bool {
	c := h.channel(name)
	return c != nil && tunnelConnLost(c)
}
