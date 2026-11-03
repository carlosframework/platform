//go:build linux

package devbox

import (
	"net"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
	"golang.org/x/sys/unix"
)

func socketFixture(t *testing.T) (*fixture, string, net.Listener) {
	t.Helper()
	f := newFixture(t)
	dir, err := os.MkdirTemp(os.TempDir(), "sock-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	f.r.SocketsDir = dir
	path := filepath.Join(dir, "shop.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	t.Cleanup(func() { ln.Close(); <-done })
	return f, path, ln
}

func fakeSocketUIDs(t *testing.T, fileUID, peerUID uint32) {
	t.Helper()
	oldStat, oldPeer := socketFstat, socketPeerUID
	socketFstat = func(fd int, stat *unix.Stat_t) error {
		if err := unix.Fstat(fd, stat); err != nil {
			return err
		}
		stat.Uid = fileUID
		return nil
	}
	socketPeerUID = func(net.Conn) (uint32, error) { return peerUID, nil }
	t.Cleanup(func() { socketFstat, socketPeerUID = oldStat, oldPeer })
}

func noSocketWrite(t *testing.T, f *fixture) {
	t.Helper()
	if len(f.r.Links.All()) != 0 || f.row(t, "shop") != nil {
		t.Fatal("refused socket wrote state")
	}
	checkOwnedRoutes(t, f)
}

func TestShareSocketWritesSocketRoute(t *testing.T) {
	f, path, _ := socketFixture(t)
	uid := uint32(os.Getuid())
	wantOK(t, shareAllow(t, f, uid, KindSocket, "shop", path, []string{"Alice@GitHub"}))
	rt := f.row(t, "shop")
	if rt == nil {
		t.Fatal("no row")
	}
	got := registry.Route{Host: rt.Host, Kind: rt.Kind, Socket: rt.Socket, App: rt.App, Status: rt.Status}
	want := registry.Route{Host: "shop." + testDomain, Kind: "service", Socket: path, App: "shop", Status: "ready"}
	if got != want || rt.Addr != "" || rt.Addrs != "" || rt.Runtime != "" {
		t.Fatalf("row = %+v", rt)
	}
	k, ok := f.r.Links.Get("shop")
	if !ok || k.Kind != KindSocket || k.Socket != path || k.OwnerUID != uid || k.Port != 0 || k.Snapshot != "" || !equal(k.Allow, []string{"alice@github"}) {
		t.Fatalf("link = %+v", k)
	}
	again := checkOwnedRoutes(t, f)
	saved, _ := again.Get("shop")
	if !reflect.DeepEqual(k, saved) {
		t.Fatalf("saved = %+v", saved)
	}
	if DefaultSocketsDir != "/run/carlos-devbox/sockets" {
		t.Fatalf("default sockets dir = %q", DefaultSocketsDir)
	}
}

func TestShareSocketRefusesOtherOwner(t *testing.T) {
	f, path, _ := socketFixture(t)
	fakeSocketUIDs(t, 1002, 1001)
	wantCode(t, shareAllow(t, f, 1001, KindSocket, "shop", path, nil), CodeSocketNotYours)
	noSocketWrite(t, f)
}

func TestShareSocketRefusesPeerUIDMismatch(t *testing.T) {
	f, path, _ := socketFixture(t)
	fakeSocketUIDs(t, 1001, 1002)
	wantCode(t, shareAllow(t, f, 1001, KindSocket, "shop", path, nil), CodeSocketNotYours)
	noSocketWrite(t, f)
	socketPeerUID = func(net.Conn) (uint32, error) { return 1001, unix.EIO }
	wantCode(t, shareAllow(t, f, 1001, KindSocket, "shop", path, nil), CodeSocketNotYours)
	noSocketWrite(t, f)
}

func TestShareSocketRefusesSymlink(t *testing.T) {
	f, path, _ := socketFixture(t)
	link := filepath.Join(f.r.SocketsDir, "link.sock")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	wantCode(t, shareAllow(t, f, uint32(os.Getuid()), KindSocket, "shop", link, nil), CodeNotASocket)
	noSocketWrite(t, f)
}

func TestShareSocketRefusesOutsideDir(t *testing.T) {
	f, path, _ := socketFixture(t)
	f.r.SocketsDir = filepath.Join(f.r.SocketsDir, "inside")
	if got := wantCode(t, shareAllow(t, f, uint32(os.Getuid()), KindSocket, "shop", path, nil), CodeSocketPath); got.SocketsDir != f.r.SocketsDir {
		t.Fatalf("sockets directory = %q, want %q", got.SocketsDir, f.r.SocketsDir)
	}
	noSocketWrite(t, f)
}

func TestShareSocketRefusesBadPath(t *testing.T) {
	f, path, _ := socketFixture(t)
	for _, path := range []string{"", "relative.sock", "@abstract", f.r.SocketsDir, filepath.Join(f.r.SocketsDir, "missing"), filepath.Join(f.r.SocketsDir, "nested", "shop.sock"), f.r.SocketsDir + "/../shop.sock"} {
		if got := wantCode(t, shareAllow(t, f, uint32(os.Getuid()), KindSocket, "shop", path, nil), CodeSocketPath); got.SocketsDir != f.r.SocketsDir {
			t.Fatalf("sockets directory = %q, want %q", got.SocketsDir, f.r.SocketsDir)
		}
	}
	file := filepath.Join(f.r.SocketsDir, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	wantCode(t, shareAllow(t, f, uint32(os.Getuid()), KindSocket, "shop", file, nil), CodeNotASocket)
	dir := filepath.Join(f.r.SocketsDir, "dir")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	wantCode(t, shareAllow(t, f, uint32(os.Getuid()), KindSocket, "shop", dir, nil), CodeNotASocket)
	noSocketWrite(t, f)
	f.r.SocketsDir += "/."
	wantOK(t, shareAllow(t, f, uint32(os.Getuid()), KindSocket, "shop", filepath.Dir(path)+"/./shop.sock", nil))
	if row := f.row(t, "shop"); row.Socket != path {
		t.Fatalf("unclean socket = %q", row.Socket)
	}
}

func TestShareSocketUnreachable(t *testing.T) {
	f, path, ln := socketFixture(t)
	ln.(*net.UnixListener).SetUnlinkOnClose(false)
	ln.Close()
	wantCode(t, shareAllow(t, f, uint32(os.Getuid()), KindSocket, "shop", path, nil), CodeSocketUnreachable)
	noSocketWrite(t, f)
}

func TestSocketOwnerForLifecycle(t *testing.T) {
	f, path, _ := socketFixture(t)
	uid := uint32(os.Getuid())
	wantOK(t, shareAllow(t, f, uid, KindSocket, "shop", path, nil))
	host := "shop." + testDomain
	if gotPath, gotUID, ok := f.r.SocketOwnerFor(host); !ok || gotUID != uid || gotPath != path {
		t.Fatalf("SocketOwnerFor(%q) = %q, %d, %v", host, gotPath, gotUID, ok)
	}
	if _, _, ok := f.r.SocketOwnerFor("missing." + testDomain); ok {
		t.Fatal("unknown socket found")
	}

	wantOK(t, f.shareLive(t, uid, "shop", 8080))
	if _, _, ok := f.r.SocketOwnerFor(host); ok {
		t.Fatal("live link retained socket owner")
	}
	k, _ := f.r.Links.Get("shop")
	k.Socket = path
	if err := f.r.Links.Put(k); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := f.r.SocketOwnerFor(host); ok {
		t.Fatal("non-socket kind used as socket owner")
	}
	wantOK(t, shareAllow(t, f, uid, KindSocket, "shop", path, nil))
	wantOK(t, f.unshare(t, uid, "shop"))
	if _, _, ok := f.r.SocketOwnerFor(host); ok {
		t.Fatal("unshared socket found")
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("unshare removed caller's socket: %v", err)
	}
	if f.row(t, "shop") != nil {
		t.Fatal("unshare left row")
	}
}

func TestSocketReshareSwitchesKindAndAllow(t *testing.T) {
	f, path, _ := socketFixture(t)
	uid := uint32(os.Getuid())
	wantOK(t, shareAllow(t, f, uid, KindLive, "shop", "", []string{"alice@github"}))
	first, _ := f.r.Links.Get("shop")
	for _, kind := range []Kind{KindSocket, KindFolder, KindSocket, KindLive, KindFolder, KindSocket} {
		wantOK(t, shareAllow(t, f, uid, kind, "shop", path, []string{"bob@example.com"}))
		k, _ := f.r.Links.Get("shop")
		if !k.Created.Equal(first.Created) || !equal(k.Allow, []string{"bob@example.com"}) {
			t.Fatalf("reshare = %+v", k)
		}
		rt := f.row(t, "shop")
		switch kind {
		case KindSocket:
			if rt.Kind != "service" || rt.Socket != path || rt.Addr != "" || k.Port != 0 || k.Snapshot != "" {
				t.Fatalf("socket = %+v, %+v", rt, k)
			}
		case KindLive:
			if rt.Kind != "service" || rt.Socket != "" || rt.Addr != liveAddr(8080) || k.Socket != "" || k.Snapshot != "" {
				t.Fatalf("live = %+v, %+v", rt, k)
			}
		case KindFolder:
			if rt.Kind != "static" || rt.Socket != "" || rt.Addr != "" || k.Socket != "" || k.Port != 0 {
				t.Fatalf("folder = %+v, %+v", rt, k)
			}
		}
		if kind != KindFolder {
			if _, err := os.Stat(filepath.Join(f.spool, "shop")); !os.IsNotExist(err) {
				t.Fatalf("spool remains: %v", err)
			}
		}
	}
	for _, allow := range [][]string{{}, {"alice@github"}, nil} {
		wantOK(t, shareAllow(t, f, uid, KindSocket, "shop", path, allow))
		if got := f.r.AllowFor("shop." + testDomain); !equal(got, allow) {
			t.Fatalf("socket allow = %v", got)
		}
	}
	fakeSocketUIDs(t, uid+1, uid+1)
	wantCode(t, shareAllow(t, f, uid+1, KindSocket, "shop", path, []string{"other@example.com"}), CodeOwned)
	wantCode(t, f.unshare(t, uid+1, "shop"), CodeNotYours)
}

func TestListSocketAnsweringAndPrivacy(t *testing.T) {
	f, path, ln := socketFixture(t)
	uid := uint32(os.Getuid())
	wantOK(t, shareAllow(t, f, uid, KindSocket, "shop", path, []string{"alice@github"}))
	for _, caller := range []uint32{uid, uid + 1} {
		got := f.list(t, caller)
		if len(got) != 1 || got[0].Kind != KindSocket || got[0].Target != path || !got[0].Answering || !got[0].Private {
			t.Fatalf("list = %+v", got)
		}
		if caller != uid && got[0].Allow != nil {
			t.Fatalf("allow leaked: %+v", got)
		}
		if caller == uid && !equal(got[0].Allow, []string{"alice@github"}) {
			t.Fatalf("owner list = %+v", got)
		}
	}
	old := socketPeerUID
	socketPeerUID = func(net.Conn) (uint32, error) { t.Error("list checked peer uid"); return 0, unix.EIO }
	t.Cleanup(func() { socketPeerUID = old })
	if got := f.list(t, uid); !got[0].Answering {
		t.Fatal("list depended on peer uid")
	}
	ln.Close()
	if got := f.list(t, uid); got[0].Answering {
		t.Fatal("closed socket answering")
	}
}

func TestSocketShareRollback(t *testing.T) {
	for _, failure := range []string{"links-sync", "registry"} {
		t.Run(failure, func(t *testing.T) {
			f, path, _ := socketFixture(t)
			uid := uint32(os.Getuid())
			wantOK(t, shareAllow(t, f, uid, KindFolder, "shop", "", []string{"alice@github"}))
			before, _ := f.r.Links.Get("shop")
			if failure == "links-sync" {
				failLinksSyncOnce(t)
			} else {
				if err := f.reg.Upsert(registry.Route{Host: "shop." + testDomain, Kind: "instance", Runtime: registry.RuntimeRootfsV1, Status: "ready"}); err != nil {
					t.Fatal(err)
				}
			}
			wantCode(t, shareAllow(t, f, uid, KindSocket, "shop", path, []string{"bob@example.com"}), CodeInternal)
			after, _ := f.r.Links.Get("shop")
			if !reflect.DeepEqual(before, after) {
				t.Fatalf("rollback = %+v, want %+v", after, before)
			}
			if got := readCurrent(t, f.spool, "shop", "index.html"); got != "shop" {
				t.Fatalf("spool = %q", got)
			}
			checkOwnedRoutes(t, f)
		})
	}
}
