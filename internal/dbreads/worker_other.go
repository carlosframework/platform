//go:build !linux

package dbreads

import (
	"errors"
	"fmt"
	"net"
	"os"
)

var errUnsupported = errors.New("db-worker runs only on Linux")

func RunWorker([]string) {
	fmt.Fprintln(os.Stderr, "db-worker:", errUnsupported)
	os.Exit(2)
}

func RunWorkerWith(WorkerOptions) { RunWorker(nil) }

func CarlosUID() (uint32, error) { return 0, errUnsupported }

func StdinConn(*os.File, func() (uint32, error)) (net.Conn, error) { return nil, errUnsupported }
