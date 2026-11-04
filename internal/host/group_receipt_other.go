//go:build !linux

package host

func withGroupReceiptLock(string, func() error) error { return errGroupLaunch }
func readGroupReceiptFile(string, string, any) error  { return errGroupLaunch }
func writeGroupReceiptFile(string, string, any) error { return errGroupLaunch }
