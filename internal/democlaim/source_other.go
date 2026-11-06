//go:build !linux

package democlaim

import (
	"errors"
	"os"
)

type Source struct {
	DB, WAL           *os.File
	DBBytes, WALBytes int64
}

func OpenSource(string, string) (*Source, error)       { return nil, errors.ErrUnsupported }
func OpenWorkerSource(string, string) (*Source, error) { return nil, errors.ErrUnsupported }
func (*Source) VerifyUnchanged() error                 { return errors.ErrUnsupported }
func (*Source) Close() error                           { return nil }
