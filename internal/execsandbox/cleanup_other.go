//go:build !linux

package execsandbox

func RemoveRunFiles(string) error { return ErrUnsupported }
