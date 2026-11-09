//go:build !linux

package execsandbox

func writeBundleFile(string, []byte) error            { return ErrUnsupported }
func readBundleFile(string) ([]byte, error)           { return nil, ErrUnsupported }
func writeRootfsDirectory(string, MountLayout) error  { return ErrUnsupported }
func verifyRootfsDirectory(string, MountLayout) error { return ErrUnsupported }
