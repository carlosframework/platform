//go:build !linux

package hostfloor

func EnsureControllerDir(string, int, int) error { return ErrFloor }
