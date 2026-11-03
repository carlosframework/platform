//go:build linux

package main

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"sync/atomic"
	"testing"

	"github.com/carlosframework/platform/internal/devbox"
	"github.com/carlosframework/platform/internal/edge"
)

func TestDevboxServeIdentityWiring(t *testing.T) {
	dir := t.TempDir()
	sockets := filepath.Join(dir, "sockets")
	t.Setenv("CARLOS_DEVBOX_SOCKETS_DIR", sockets)
	t.Setenv("CARLOS_DEVBOX_SHARED_NODES", " , shared-one,shared-two , ,")
	sock := filepath.Join(dir, "ts.sock")
	t.Setenv("CARLOS_DEVBOX_TAILSCALED_SOCKET", sock)
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/localapi/v0/whois" || r.URL.Query().Get("addr") != "100.64.0.2:1234" {
			t.Errorf("whois request = %s", r.URL)
		}
		_, _ = w.Write([]byte(`{"Node":{"ComputedName":"laptop"},"UserProfile":{"LoginName":"alice@github","DisplayName":"Alice"}}`))
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	links, err := devbox.OpenLinks(filepath.Join(dir, "links.json"))
	if err != nil {
		t.Fatal(err)
	}
	r := &devbox.Registrar{Links: links, Domain: "devbox.example.com"}
	cfg := edge.DevboxConfig{ListenAddr: "127.0.0.1:8443"}
	if err := configureDevboxIdentity("linux", r, &cfg); err != nil {
		t.Fatal(err)
	}
	if r.SocketsDir != sockets || cfg.Identity == nil || cfg.AllowFor == nil || cfg.SocketOwnerFor == nil {
		t.Fatalf("incomplete wiring: registrar %+v, config %+v", r, cfg)
	}
	if !reflect.DeepEqual(cfg.SharedNodes, []string{"shared-one", "shared-two"}) || cfg.ListenAddr != "127.0.0.1:8443" {
		t.Fatalf("config = %+v", cfg)
	}
	for _, port := range []uint16{1234, 5678} {
		visitor, ok, err := cfg.Identity.Who(context.Background(), netip.AddrPortFrom(netip.MustParseAddr("100.64.0.2"), port))
		if err != nil || !ok || visitor != (edge.Visitor{Login: "alice@github", Name: "Alice", Node: "laptop"}) {
			t.Fatalf("Who = %+v, %v, %v", visitor, ok, err)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("LocalAPI calls = %d, want cached answer", calls.Load())
	}
	link := devbox.Link{Name: "shop", Kind: devbox.KindSocket, OwnerUID: 1234, Socket: filepath.Join(sockets, "shop.sock"), Allow: []string{"alice@github"}}
	for _, allow := range [][]string{{"alice@github"}, {"bob@github"}} {
		link.Allow = allow
		if err := links.Put(link); err != nil {
			t.Fatal(err)
		}
		if got := cfg.AllowFor("shop.devbox.example.com"); !reflect.DeepEqual(got, allow) {
			t.Fatalf("AllowFor = %v, want %v", got, allow)
		}
		path, uid, ok := cfg.SocketOwnerFor("shop.devbox.example.com")
		if !ok || path != link.Socket || uid != link.OwnerUID {
			t.Fatalf("SocketOwnerFor = %q, %d, %v", path, uid, ok)
		}
	}
}

func TestDevboxServeDarwinIdentityUnchanged(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sockets")
	t.Setenv("CARLOS_DEVBOX_SOCKETS_DIR", path)
	t.Setenv("CARLOS_DEVBOX_SHARED_NODES", "shared-one")
	t.Setenv("CARLOS_DEVBOX_TAILSCALED_SOCKET", "/nonexistent")
	links, err := devbox.OpenLinks(filepath.Join(dir, "links.json"))
	if err != nil {
		t.Fatal(err)
	}
	r := &devbox.Registrar{Links: links, Domain: "devbox.example.com"}
	cfg := edge.DevboxConfig{}
	if err := configureDevboxIdentity("darwin", r, &cfg); err != nil {
		t.Fatal(err)
	}
	if r.SocketsDir != "" || cfg.Identity != nil || cfg.SharedNodes != nil || cfg.AllowFor == nil || cfg.SocketOwnerFor != nil {
		t.Fatalf("darwin identity configuration: %+v, %+v", r, cfg)
	}
	for _, kind := range []devbox.Kind{devbox.KindLive, devbox.KindFolder} {
		for _, allow := range [][]string{{"alice@github"}, {"bob@github"}, nil} {
			if err := links.Put(devbox.Link{Name: "shop", Kind: kind, Allow: allow}); err != nil {
				t.Fatal(err)
			}
			if got := cfg.AllowFor("shop.devbox.example.com"); !reflect.DeepEqual(got, allow) {
				t.Fatalf("darwin AllowFor for %s = %v, want %v", kind, got, allow)
			}
		}
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("darwin sockets directory: %v", err)
	}
}

func TestDevboxSocketsDir(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sockets")
	for _, mode := range []os.FileMode{0, 0o755, 0o777 | os.ModeSetgid, 0o733 | os.ModeSticky} {
		if mode != 0 {
			if err := os.Chmod(path, mode); err != nil {
				t.Fatal(err)
			}
		}
		if err := prepareDevboxSocketsDir(path, os.Geteuid()); err != nil {
			t.Fatal(err)
		}
		fi, err := os.Lstat(path)
		if err != nil || fi.Mode() != os.ModeDir|os.ModeSticky|0o733 {
			t.Fatalf("sockets directory = %v, %v", fi, err)
		}
	}
}

func TestDevboxSocketsDirRefuses(t *testing.T) {
	for _, kind := range []string{"file", "symlink", "dangling", "owner"} {
		t.Run(kind, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "sockets")
			uid := os.Geteuid()
			var err error
			switch kind {
			case "file":
				err = os.WriteFile(path, nil, 0o600)
			case "symlink":
				err = os.Symlink(dir, path)
			case "dangling":
				err = os.Symlink(filepath.Join(dir, "missing"), path)
			case "owner":
				err = os.Mkdir(path, 0o700)
				uid++
			}
			if err != nil {
				t.Fatal(err)
			}
			before, err := os.Lstat(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := prepareDevboxSocketsDir(path, uid); err == nil {
				t.Fatal("unsafe sockets directory accepted")
			}
			after, err := os.Lstat(path)
			if err != nil || before.Mode() != after.Mode() {
				t.Fatalf("refused path changed: %v, %v", after, err)
			}
		})
	}
}

func TestDevboxServeSocketsDirFailure(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sockets")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for key, value := range map[string]string{
		"CARLOS_DEVBOX_LISTEN":         "127.0.0.1:8443",
		"CARLOS_DEVBOX_DOMAIN":         "devbox.example.com",
		"CARLOS_WILDCARD_DOMAINS":      "devbox.example.com",
		"CARLOS_DATA_DIR":              dir,
		"CARLOS_DEVBOX_LAUNCHD_SOCKET": "",
		"CARLOS_DEVBOX_SOCKETS_DIR":    path,
	} {
		t.Setenv(key, value)
	}
	err := runDevboxServe(nil)
	var pe *os.PathError
	if !errors.As(err, &pe) || pe.Path != path || err.Error() != "devbox serve: "+pe.Error() {
		t.Fatalf("serve = %v, want wrapped path error", err)
	}
}
