//go:build linux

package instanceexec

import (
	"errors"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/instancefs"
	"golang.org/x/sys/unix"
)

func runGVisorProbeChecks() instancectl.ProbeReport {
	nonce := os.Getenv("CARLOS_GVISOR_PROBE_NONCE")
	socket, abstract, fixture, err := instancectl.GVisorProbePaths(nonce)
	if err != nil {
		return instancectl.ProbeReport{Nonce: nonce, Lines: []instancectl.VerdictLine{{Check: "nonce", Verdict: "fail", Detail: err.Error()}}}
	}
	f := gvisorProbeFacts{UID: os.Getuid(), GID: os.Getgid()}
	f.WantUID, err = strconv.Atoi(os.Getenv("CARLOS_GVISOR_PROBE_UID"))
	f.Err = errors.Join(f.Err, err)
	f.WantGID, err = strconv.Atoi(os.Getenv("CARLOS_GVISOR_PROBE_GID"))
	f.Err = errors.Join(f.Err, err)
	raw, err := os.ReadFile("/proc/self/status")
	f.Err = errors.Join(f.Err, err)
	for _, line := range strings.Split(string(raw), "\n") {
		key, value, _ := strings.Cut(line, ":")
		switch key {
		case "CapInh":
			f.CapInh = strings.TrimSpace(value)
		case "CapPrm":
			f.CapPrm = strings.TrimSpace(value)
		case "CapBnd":
			f.CapBnd = strings.TrimSpace(value)
		case "CapAmb":
			f.CapAmb = strings.TrimSpace(value)
		case "CapEff":
			f.CapEff = strings.TrimSpace(value)
		case "NoNewPrivs":
			f.NoNewPrivs = strings.TrimSpace(value)
		}
	}
	var uname unix.Utsname
	err = unix.Uname(&uname)
	f.Err = errors.Join(f.Err, err)
	f.Release = unix.ByteSliceToString(uname.Release[:])
	raw, err = os.ReadFile("/proc/version")
	f.Err = errors.Join(f.Err, err)
	f.Version = strings.TrimSpace(string(raw))
	f.UringENOSYS = errors.Is(realIOUringSetup(), unix.ENOSYS)
	raw, err = os.ReadFile("/proc/net/dev")
	f.Err = errors.Join(f.Err, err)
	f.LoopbackOnly = err == nil && gvisorLoopbackOnly(raw)
	connect := func(network, address string) error {
		c, err := net.DialTimeout(network, address, time.Second)
		if err == nil {
			c.Close()
		}
		return err
	}
	err = connect("tcp", "1.1.1.1:443")
	f.TCPRefused = errors.Is(err, unix.ENETUNREACH) || errors.Is(err, unix.EHOSTUNREACH) || errors.Is(err, unix.EPERM) || errors.Is(err, unix.EACCES) || errors.Is(err, unix.EAFNOSUPPORT)
	err = connect("unix", abstract)
	f.AbstractRefused = errors.Is(err, unix.ECONNREFUSED) || errors.Is(err, unix.ENOENT)
	_, err = os.Lstat(fixture)
	f.FixtureAbsent = errors.Is(err, os.ErrNotExist)
	f.Openat2 = instancefs.SelfCheck("/data/instances/_probe") == nil
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	if err == nil {
		defer listener.Close()
		listener.SetDeadline(time.Now().Add(20 * time.Second))
		conn, err := listener.AcceptUnix()
		if err == nil {
			defer conn.Close()
			conn.SetDeadline(time.Now().Add(20 * time.Second))
			_, err = io.WriteString(conn, nonce+"\n")
			if err == nil {
				ack := make([]byte, len(nonce)+1)
				_, err = io.ReadFull(conn, ack)
				f.SocketConnected = err == nil && string(ack) == nonce+"\n"
			}
		}
	}
	rep := checkGVisorFacts(f)
	rep.Nonce = nonce
	return rep
}
