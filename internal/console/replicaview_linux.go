//go:build linux

package console

// The console's side of Plan 3's private snapshot socket.
//
// ACCESS DECISION (D6, Plan 3 Q7): the socket stays private. The agent
// creates /run/carlos/.replicas 0700 and health.sock 0600, both owned by the
// agent's user (internal/host/replicahealth_linux.go), and this change does
// not widen either mode or add a group. The console reads it because it runs
// as that same user (console.service, User=carlos, like carlos-edge), and it
// checks that before trusting a byte: the directory and the socket must be
// owned by the console's own effective uid, the directory must admit no
// group or other access, and the process at the other end of the connection
// must be that uid too (SO_PEERCRED). A console that runs as any other user
// gets no reading, and every copy then shows as unknown, never healthy.
//
// A console running as root (controller ruling, fix round 1) may read it
// too. Root's own uid owns nothing here, so the expected owner is then the
// agent's user, carlos, looked up by name: the directory, the socket and
// the SO_PEERCRED peer must all be that uid, exactly as above.

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/carlosframework/platform/internal/replicas"
)

// replicaHealthTimeout bounds one read (Plan 3: one second).
const replicaHealthTimeout = time.Second

// replicaHealthMaxBytes bounds the reply. A hub's table is a few hundred
// bytes per copy; a reply this large is not one.
const replicaHealthMaxBytes = 8 << 20

// replicaAgentUser is the agent's user (units/carlos-edge.service).
const replicaAgentUser = "carlos"

// Seams for the uid rule: the console's own euid, and the agent user's uid
// as the system resolves it. Tests replace both.
var (
	consoleEUID       = os.Geteuid
	replicaAgentUIDOf = func(name string) (uint32, error) {
		u, err := user.Lookup(name)
		if err != nil {
			return 0, err
		}
		id, err := strconv.ParseUint(u.Uid, 10, 32)
		return uint32(id), err
	}
)

// replicaSocketOwner is the uid the socket, its directory and its peer must
// have: the console's own, or for a root console the agent user's.
func replicaSocketOwner() (uint32, error) {
	euid := consoleEUID()
	if euid != 0 {
		return uint32(euid), nil
	}
	uid, err := replicaAgentUIDOf(replicaAgentUser)
	if err != nil {
		return 0, errors.Join(errNoHubReading, err)
	}
	if uid == 0 {
		return 0, errors.Join(errNoHubReading, errors.New("the agent user resolves to root"))
	}
	return uid, nil
}

func readReplicaHealthSocket(ctx context.Context, path string) (map[string]replicas.Snapshot, error) {
	owner, err := replicaSocketOwner()
	if err != nil {
		return nil, err
	}
	if err := ownedPrivate(filepath.Dir(path), owner, true); err != nil {
		return nil, err
	}
	if err := ownedPrivate(path, owner, false); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, replicaHealthTimeout)
	defer cancel()
	client := &http.Client{Transport: &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			conn, err := d.DialContext(ctx, "unix", path)
			if err != nil {
				return nil, errors.Join(errNoHubReading, err)
			}
			if err := peerIs(conn, owner); err != nil {
				conn.Close()
				return nil, err
			}
			return conn, nil
		},
	}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://replica-health/replica-health", nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, errors.Join(errNoHubReading, errors.New(resp.Status))
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, replicaHealthMaxBytes+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > replicaHealthMaxBytes {
		return nil, errors.Join(errNoHubReading, errors.New("reply too large"))
	}
	var out map[string]replicas.Snapshot
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, errors.Join(errNoHubReading, err)
	}
	return out, nil
}

// ownedPrivate checks that path is owned by uid, is a directory (dir) or a
// socket, and, for the directory, admits no group or other access.
func ownedPrivate(path string, uid uint32, dir bool) error {
	info, err := os.Lstat(path)
	if err != nil {
		return errors.Join(errNoHubReading, err)
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	switch {
	case !ok || st.Uid != uid:
		return errors.Join(errNoHubReading, errors.New(path+": not owned by this console's user"))
	case dir && (!info.IsDir() || info.Mode().Perm()&0o077 != 0):
		return errors.Join(errNoHubReading, errors.New(path+": not a private directory"))
	case !dir && info.Mode()&os.ModeSocket == 0:
		return errors.Join(errNoHubReading, errors.New(path+": not a socket"))
	}
	return nil
}

// peerIs checks the connected process's uid with SO_PEERCRED.
func peerIs(conn net.Conn, uid uint32) error {
	uc, ok := conn.(*net.UnixConn)
	if !ok {
		return errNoHubReading
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return errors.Join(errNoHubReading, err)
	}
	var cred *syscall.Ucred
	var credErr error
	if err := raw.Control(func(fd uintptr) {
		cred, credErr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	}); err != nil {
		return errors.Join(errNoHubReading, err)
	}
	if credErr != nil {
		return errors.Join(errNoHubReading, credErr)
	}
	if cred.Uid != uid {
		return errors.Join(errNoHubReading, errors.New("the snapshot socket is served by another user"))
	}
	return nil
}
