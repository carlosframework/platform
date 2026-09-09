//go:build !linux

package privatefile

func read(string, int) ([]byte, error) { return nil, ErrUnsupported }
func create(string, []byte, int) error { return ErrUnsupported }
