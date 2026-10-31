//go:build linux

package devbox

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestSocketCallerIdentity runs the registrar behind a real http.Server on a
// Unix socket: ConnContext stamps the peer's SO_PEERCRED uid, and a request
// from this process is attributed to this process's uid. Needs a short
// TMPDIR (the socket path limit is 108 bytes).
func TestSocketCallerIdentity(t *testing.T) {
	f := newFixture(t)
	f.r.LookupUser = func(uint32) string { return "" }
	sock := filepath.Join(t.TempDir(), "r.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen %s: %v", sock, err)
	}
	srv := &http.Server{Handler: f.r.Handler(), ConnContext: ConnContext}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })

	client := &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", sock)
		},
	}}
	t.Cleanup(client.CloseIdleConnections)

	// The body claims another uid; the socket decides.
	resp, err := client.Post("http://devbox/share/live", "application/json",
		strings.NewReader(`{"name":"shop","port":8080,"ownerUID":0}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("share = %d", resp.StatusCode)
	}
	me := uint32(os.Getuid())
	k, ok := f.r.Links.Get("shop")
	if !ok || k.OwnerUID != me {
		t.Fatalf("link = %+v, want owner uid %d", k, me)
	}

	resp, err = client.Get("http://devbox/list")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var got []ListEntry
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].OwnerUID != me {
		t.Fatalf("list = %+v", got)
	}

	// PeerUID on the server side of a real socket reads this uid too.
	a, b, err := unixPair(t)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	defer b.Close()
	uid, err := PeerUID(a)
	if err != nil || uid != me {
		t.Fatalf("PeerUID = %d, %v; want %d", uid, err, me)
	}
}

// unixPair returns the two ends of a connected Unix socket.
func unixPair(t *testing.T) (net.Conn, net.Conn, error) {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "p.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		return nil, nil, err
	}
	defer ln.Close()
	ch := make(chan net.Conn, 1)
	go func() {
		c, _ := ln.Accept()
		ch <- c
	}()
	client, err := net.Dial("unix", sock)
	if err != nil {
		return nil, nil, err
	}
	return <-ch, client, nil
}
