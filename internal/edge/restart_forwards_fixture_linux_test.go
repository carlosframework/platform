package edge

import (
	"crypto/x509"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/signal"
	"syscall"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// The driver installs the enqueue signal. This file and the child test
// also compile on the pre-queue base, where no sender needs the signal.
var onRestartQueue func(*Edge, func())

type restartFixtureAct struct {
	Activator
	events *os.File
}

func (a restartFixtureAct) ServeHTTP(w http.ResponseWriter, r *http.Request, rt registry.Route, proxy http.Handler) bool {
	if !hopVerified(r.Context()) {
		http.Error(w, "missing verified hop", http.StatusBadRequest)
		return true
	}
	a.events.WriteString("I")
	return a.Activator.ServeHTTP(w, r, rt, proxy)
}

// RunRestartFixture serves the inherited loopback socket. The parent
// holds its own copy across SIGTERM, as the descriptor store would.
func RunRestartFixture(t *testing.T, act Activator, arm func()) {
	socket := os.NewFile(3, "listener")
	events := os.NewFile(4, "events")
	defer events.Close()
	ln, err := net.FileListener(socket)
	socket.Close()
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	if addr, ok := ln.Addr().(*net.TCPAddr); !ok || addr.IP.String() != "127.0.0.1" {
		t.Fatal("expected a loopback socket")
	}
	box := os.Getenv("TEST_BOX")
	store := release.NewDirStore(os.Getenv("TEST_STORE"))
	reg := openReg(t)
	defer reg.Close()
	if box == "home" {
		if err := reg.Upsert(registry.Route{Host: "example.com", Kind: "instance", Hibernate: true, Status: "ready", Addr: os.Getenv("TEST_APP"), App: "shop", Account: "abc"}); err != nil {
			t.Fatal(err)
		}
		act = restartFixtureAct{act, events}
	}
	e, err := New(reg, act)
	if err != nil {
		t.Fatal(err)
	}
	defer e.probers.Stop()
	if box != "home" && onRestartQueue != nil {
		onRestartQueue(e, func() { events.WriteString("Q") })
	}
	m := newHomeMap(store, box)
	refreshHomeMap(t, m)
	e.homes.Store(m)
	// The same example.com test certificate is built into both processes.
	cert := httptest.NewTLSServer(http.NotFoundHandler())
	cert.Close()
	backhaulRootCAs = x509.NewCertPool()
	backhaulRootCAs.AddCert(cert.Certificate())
	backhaulPort = os.Getenv("TEST_PORT")
	srv := &http.Server{Handler: e, IdleTimeout: 30 * time.Second, ReadHeaderTimeout: 5 * time.Second, TLSConfig: cert.TLS.Clone()}
	drain, gated := NewSigtermDrain([]*http.Server{srv}, ln)
	stop, cancel := signal.NotifyContext(t.Context(), syscall.SIGTERM)
	defer cancel()
	serving := make(chan error, 1)
	go func() {
		if box == "home" {
			serving <- srv.ServeTLS(gated[0], "", "")
		} else {
			serving <- srv.Serve(gated[0])
		}
	}()
	events.WriteString("R")
	if box == "home" {
		if _, err := io.ReadFull(os.Stdin, make([]byte, 1)); err != nil {
			t.Fatal(err)
		}
		arm()
	}
	select {
	case <-stop.Done():
		e.sigtermShutdown(drain)
		<-serving
	case err := <-serving:
		t.Fatal(err)
	}
}
