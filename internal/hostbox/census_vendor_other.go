//go:build !linux

package hostbox

func censusVendorUnitLink(string, string) bool { return false }
