//go:build !linux

package rootstate

import "os"

func Open(string, bool, bool) (Store, error) { return nil, os.ErrPermission }

func EnsurePublicDir(string) error { return os.ErrPermission }
