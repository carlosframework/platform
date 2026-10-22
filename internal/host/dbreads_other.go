//go:build !linux

package host

import (
	"context"
	"errors"
	"net"
)

var errDBReadsUnsupported = errors.New("db reads run only on Linux")

func dialDBReadWorker(context.Context) (net.Conn, error) { return nil, errDBReadsUnsupported }

func dbReadUnits(context.Context) (int, error) { return 0, errDBReadsUnsupported }

func varTmpFree() (uint64, uint64, error) { return 0, 0, errDBReadsUnsupported }
