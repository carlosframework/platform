//go:build !linux

package rootstate

import "os"

func PersistentIdentity(*os.File) (FileIdentity, error) { return FileIdentity{}, os.ErrPermission }

func ObjectIdentity(*os.File) (FileIdentity, error) { return FileIdentity{}, os.ErrPermission }
