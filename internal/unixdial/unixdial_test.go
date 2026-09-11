package unixdial

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"
)

// short returns a socket path short enough for sockaddr_un under the
// session's long TMPDIR (SDD lessons: run with TMPDIR=/tmp/g).
func short(t *testing.T, name string) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "ud")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return filepath.Join(dir, name)
}

func listen(t *testing.T, path string) net.Listener {
	t.Helper()
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Skipf("cannot bind a unix socket here (%v); run with TMPDIR=/tmp/g outside the sandbox", err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	return ln
}

func TestCheckedAcceptsTheListenerItDialled(t *testing.T) {
	path := short(t, "app.sock")
	listen(t, path)
	c, err := Checked(context.Background(), &net.Dialer{}, path)
	if err != nil {
		t.Fatalf("Checked: %v", err)
	}
	c.Close()
}

func TestCheckedRefusesASymlinkToAnotherListener(t *testing.T) {
	real := short(t, "other.sock")
	listen(t, real)
	link := short(t, "app.sock")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	c, err := Checked(context.Background(), &net.Dialer{}, link)
	if c != nil {
		c.Close()
	}
	if !errors.Is(err, ErrPeerMismatch) {
		t.Fatalf("err = %v, want ErrPeerMismatch", err)
	}
}

func TestCheckedRefusesTheControlEndpointBeforeDialling(t *testing.T) {
	// No listener exists; the refusal must come from the path check, not
	// from a connect error.
	_, err := Checked(context.Background(), &net.Dialer{}, "/run/carlos-control/control.sock")
	if !errors.Is(err, ErrControlEndpoint) {
		t.Fatalf("err = %v, want ErrControlEndpoint", err)
	}
}

func TestCheckedAcceptsAListenerCreatedByAnotherProcessShape(t *testing.T) {
	// The carlos-app@.socket shape: the listener's creator is not the
	// process that serves it. Credentials are never consulted, only the
	// bound path, so this passes as long as the path matches.
	path := short(t, "apps.sock")
	listen(t, path)
	c, err := Checked(context.Background(), &net.Dialer{}, path)
	if err != nil {
		t.Fatalf("Checked: %v", err)
	}
	c.Close()
}

func TestCheckedAcceptsACustomPathOutsideRunCarlos(t *testing.T) {
	// codex R5-1: an operator's --socket /run/titogo/example.sock keeps
	// working; only the control endpoint is refused by path.
	path := short(t, "example.sock")
	listen(t, path)
	c, err := Checked(context.Background(), &net.Dialer{}, path)
	if err != nil {
		t.Fatalf("Checked: %v", err)
	}
	c.Close()
}

func TestCheckedPassesConnectErrorsThrough(t *testing.T) {
	path := short(t, "absent.sock")
	_, err := Checked(context.Background(), &net.Dialer{}, path)
	if err == nil || errors.Is(err, ErrPeerMismatch) || errors.Is(err, ErrControlEndpoint) {
		t.Fatalf("err = %v, want the raw connect error (ENOENT) so retry logic still sees it", err)
	}
}
