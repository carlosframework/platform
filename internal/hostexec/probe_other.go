//go:build !unix

package hostexec

func probeLifetime(string, string) (func(), error) { return nil, ErrUnsupported }
func probeLive(string, string) (func(), error)     { return nil, ErrUnsupported }
