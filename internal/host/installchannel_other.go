//go:build !linux

package host

import "errors"

// errOwnNotLinux is every ownership handoff off Linux: carlos system
// install-channel runs only on a Linux box.
var errOwnNotLinux = errors.New("install-channel's ownership handoff requires Linux")

func ownByService(path string) error { return errOwnNotLinux }

func ownDir(path string, uid, gid int) error { return errOwnNotLinux }

func removeCacheEntry(dataDir, version string) error { return errOwnNotLinux }

func slotState(path, want string) (slotKind, error) { return slotAbsent, errOwnNotLinux }

func openChannelPolicy(path string, limit int64) ([]byte, error) { return nil, errOwnNotLinux }
