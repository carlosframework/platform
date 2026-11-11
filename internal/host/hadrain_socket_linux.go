//go:build linux

package host

import (
	"context"
	"errors"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// drainPeerSeam replaces the peer rule in tests; nil in production.
var drainPeerSeam atomic.Pointer[func(uint32) bool]

// drainPeerAllowed is whether the drain socket serves uid: the agent's own
// user only. The root verbs reach it through a child that has dropped to
// that user (hadrain_call.go); root itself never dials it. A process of
// the agent's user gains nothing here it could not do as the agent.
func drainPeerAllowed(uid uint32) bool {
	if f := drainPeerSeam.Load(); f != nil {
		return (*f)(uid)
	}
	return uid == uint32(os.Geteuid())
}

type drainPeerKey struct{}

// serveHADrainSocket serves d on path until ctx ends. Errors are logged:
// a box without the socket cannot be drained, and the verb says so.
func serveHADrainSocket(ctx context.Context, path string, d drainSocketServer) {
	if err := serveHADrain(ctx, path, d.handler()); err != nil && ctx.Err() == nil {
		log.Printf("agent: drain socket %s: %v", path, err)
	}
}

func serveHADrain(ctx context.Context, path string, h http.Handler) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if st, ok := info.Sys().(*syscall.Stat_t); !ok || !info.IsDir() || st.Uid != uint32(os.Geteuid()) {
		return os.ErrPermission
	}
	if err := os.Chmod(dir, 0700); err != nil {
		return err
	}
	lock, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return err
	}
	defer ln.Close()
	if err := os.Chmod(path, 0600); err != nil {
		return err
	}
	srv := &http.Server{ReadHeaderTimeout: time.Second, MaxHeaderBytes: 4096,
		ConnContext: func(ctx context.Context, c net.Conn) context.Context {
			ok := false
			if uc, isUnix := c.(*net.UnixConn); isUnix {
				if raw, err := uc.SyscallConn(); err == nil {
					_ = raw.Control(func(fd uintptr) {
						cred, err := unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
						ok = err == nil && drainPeerAllowed(cred.Uid)
					})
				}
			}
			return context.WithValue(ctx, drainPeerKey{}, ok)
		},
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if ok, _ := r.Context().Value(drainPeerKey{}).(bool); !ok {
				http.Error(w, "", http.StatusForbidden)
				return
			}
			h.ServeHTTP(w, r)
		})}
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ln) }()
	select {
	case err := <-done:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
		_ = srv.Close()
		<-done
		return nil
	}
}
