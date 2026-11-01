//go:build !darwin

package fileacl

import "os"

// Extended reports no ACL: see the package comment.
func Extended(f *os.File) (bool, error) { return false, nil }
