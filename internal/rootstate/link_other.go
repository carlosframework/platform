//go:build !linux

package rootstate

import "os"

func ReadTrustedLink(string) (string, error) { return "", os.ErrPermission }
