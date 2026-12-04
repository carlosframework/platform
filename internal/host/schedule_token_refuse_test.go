//go:build unix

package host

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/schedule"
)

// bearerDeliverer records each delivery's host and bearer and signals it.
type bearerDeliverer struct {
	mu      sync.Mutex
	bearers map[string][]string
	sent    chan string
}

func (d *bearerDeliverer) Deliver(_ context.Context, rt registry.Route, req *http.Request) (int, error) {
	d.mu.Lock()
	d.bearers[rt.Host] = append(d.bearers[rt.Host], strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer "))
	d.mu.Unlock()
	d.sent <- rt.Host
	return http.StatusNoContent, nil
}

func (d *bearerDeliverer) of(host string) []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.bearers[host]...)
}

// scheduleTokenFixture is a registry with flat hibernating rows for hosts
// and a runner whose Token is the production scheduleToken wrapper.
func scheduleTokenFixture(t *testing.T, hosts ...string) (string, *registry.Registry, *schedule.Runner, *bearerDeliverer, chan string) {
	t.Helper()
	dd := t.TempDir()
	reg, err := registry.Open(filepath.Join(dd, "r.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	for _, h := range hosts {
		if err := reg.Upsert(registry.Route{Host: h, Kind: "instance", Account: "bab", App: "app", Status: "ready",
			Hibernate: true, DBPath: provision.DefaultDBPath(dd, h), Socket: provision.DefaultSocket(h)}); err != nil {
			t.Fatal(err)
		}
	}
	d := &bearerDeliverer{bearers: map[string][]string{}, sent: make(chan string, 16)}
	reported := make(chan string, 16)
	now := time.Unix(1_800_000_000, 0)
	r := &schedule.Runner{Reg: reg, Deliver: d, Token: scheduleToken(dd, &activator.Service{}, reg),
		Now: func() time.Time { return now }, Timeout: 10 * time.Second,
		Report: func(rt registry.Route, _ schedule.Status) { reported <- rt.Host }}
	for i, h := range hosts {
		if err := reg.UpsertTimer(registry.Timer{Host: h, Name: "j", Kind: schedule.KindSchedule, Spec: "every 1h0m0s",
			Path: "/j", NextAt: now.Unix() - 100 + int64(i)}); err != nil {
			t.Fatal(err)
		}
	}
	return dd, reg, r, d, reported
}

// Round 2 (Astra P1-1), through the production wrapper: scheduleToken
// ensures the token (EnsureAdminToken, under the activator's process-wide
// mint mutex) before it reads it. A FIFO at one tenant's <host>.env parked
// that ensure with the mutex held, so another tenant's tick never got its
// token. Now the FIFO host is refused and the good host is delivered.
func TestScheduleTokenFIFOHostDoesNotStopAGoodHost(t *testing.T) {
	const bad, good = "fifo.bab.oncarlos.com", "good.bab.oncarlos.com"
	dd, _, r, d, _ := scheduleTokenFixture(t, bad, good)
	fifo := filepath.Join(dd, bad+".env")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatalf("mkfifo: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		if w, err := os.OpenFile(fifo, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			w.Close()
		}
	})
	r.Tick(ctx)
	select {
	case h := <-d.sent:
		if h != good {
			t.Fatalf("delivered to %s, want %s", h, good)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the good host was not delivered within 5s while another tenant had a FIFO at its env file")
	}
}

// Fable R1: the symlink case was cross-tenant token disclosure. A tenant
// that pointed its own <host>.env at another tenant's env file had the
// agent read the victim's admin token as its own and send it as the
// Bearer of the planter's tick. Now the planter's token read is refused
// and no delivery to it carries the victim's token.
func TestScheduleTokenSymlinkDoesNotDiscloseAnotherTenantsToken(t *testing.T) {
	const victim, planter = "victim.bab.oncarlos.com", "planter.bab.oncarlos.com"
	dd, reg, r, d, reported := scheduleTokenFixture(t, planter)
	const victimTok = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	victimEnv := filepath.Join(dd, victim+".env")
	if err := os.WriteFile(victimEnv, []byte("CARLOS_ADMIN_TOKEN="+victimTok+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victimEnv, filepath.Join(dd, planter+".env")); err != nil {
		t.Fatal(err)
	}
	if tok, err := scheduleToken(dd, &activator.Service{}, reg)(planter); err == nil || tok == victimTok {
		t.Fatalf("the planter's token read answered %q, %v: the victim's token through a symlink", tok, err)
	}
	r.Tick(context.Background())
	select {
	case <-reported:
	case <-time.After(5 * time.Second):
		t.Fatal("the planter's tick did not finish within 5s")
	}
	for _, b := range d.of(planter) {
		if b == victimTok {
			t.Fatal("the planter's tick carried the victim's admin token as its Bearer")
		}
	}
	if tm, _ := reg.GetTimer(planter, "j"); tm == nil || !strings.HasPrefix(tm.LastStatus, "no instance token: ") || strings.Contains(tm.LastStatus, dd) {
		t.Fatalf("planter row = %+v, want a no-instance-token retry with no box path", tm)
	}
}
