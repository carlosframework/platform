// Package rootstate opens local authority through root-owned directories.
package rootstate

import (
	"context"
	"os"
)

const MaxRecord = 1 << 20

// Store retains the directory descriptor. Close it after the last operation.
type Store interface {
	Read(string) ([]byte, error)
	Write(string, []byte) error
	Remove(string) error
	Names() ([]string, error)
	Lock(context.Context, string) (func(), error)
	Close() error
}

func component(s string) bool {
	if s == "" || s == "." || s == ".." || len(s) > 255 {
		return false
	}
	for _, r := range s {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '-' || r == '_') {
			return false
		}
	}
	return true
}

func fileMode(public bool) os.FileMode {
	if public {
		return 0644
	}
	return 0600
}

type FileIdentity struct {
	Device uint64
	Inode  uint64
}
