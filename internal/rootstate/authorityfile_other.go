//go:build !linux

package rootstate

import "os"

func OpenAuthorityFile(string) (*os.File, error) { return nil, os.ErrPermission }
