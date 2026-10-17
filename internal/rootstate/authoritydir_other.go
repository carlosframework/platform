//go:build !linux

package rootstate

import "os"

func OpenAuthorityDirectory(string) (*os.File, error) { return nil, os.ErrPermission }
