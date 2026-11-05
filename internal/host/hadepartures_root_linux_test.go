//go:build linux && rootrunner

package host

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/boxchoice"
	"github.com/carlosframework/platform/internal/boxid"
	"github.com/carlosframework/platform/internal/boxid/boxidtest"
	"github.com/carlosframework/platform/internal/hadeparture"
	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/hostfiles"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/termfence"
	"golang.org/x/sys/unix"
)

type departureRootEC2 struct{}

func (departureRootEC2) DescribeInstances(ctx context.Context, in *ec2.DescribeInstancesInput, opts ...func(*ec2.Options)) (*ec2.DescribeInstancesOutput, error) {
	raw, _ := os.ReadFile(filepath.Join(lifecycleHome, "ec2-forgotten"))
	if strings.TrimSpace(string(raw)) == in.InstanceIds[0] {
		return nil, fmt.Errorf("fixture_ec2_forgotten")
	}
	return (coldRootEC2{dir: lifecycleHome}).DescribeInstances(ctx, in, opts...)
}
func departureRootSelf(ref string) hafresh.Self {
	ids := map[string]string{"leo": "i-0123456789abcdef0", "sophie": "i-1123456789abcdef0", "third": "i-2123456789abcdef0"}
	return hafresh.Self{Ref: ref, IID: ids[ref], Account: "111122223333", Region: "eu-west-1"}
}
func departureRootIdentities(t *testing.T, store release.Store) {
	s := boxidtest.NewSigner(t)
	for _, ref := range []string{"leo", "sophie", "third"} {
		self := departureRootSelf(ref)
		_, raw := s.Record(t, ref, self.Account, self.Region, self.IID)
		_, err := store.Put(t.Context(), boxid.Key(ref), raw, "")
		lifecycleCheck(t, "departure signed identity", err)
	}
	raw := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: s.Certs()["eu-west-1"].Raw})
	lifecycleCheck(t, "departure fixture CA", os.WriteFile(filepath.Join(lifecycleHome, "departure-ca.pem"), raw, 0644))
}

type departureRootState struct {
	Sidecar  *registry.Route
	Timers   map[string][]registry.Timer
	Owned    map[string]bool
	Pending  int
	Imported int
}

func departureRootWire(t *testing.T, ref string, svc *activator.Service, eb *activator.ExecBackend, reg *registry.Registry, store release.Store) http.Handler {
	self := departureRootSelf(ref)
	lease.SetSelf(self)
	raw, err := os.ReadFile(filepath.Join(lifecycleHome, "departure-ca.pem"))
	lifecycleCheck(t, "departure CA", err)
	block, _ := pem.Decode(raw)
	if block == nil {
		t.Fatal("missing fixture certificate")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	lifecycleCheck(t, "departure CA parse", err)
	inv := &provision.DepartureInventory{}
	scope := hadeparture.Scope{CloudRegion: self.Region, DataBucket: eb.Cfg.Bucket, SecretsKeyFP: "fixture"}
	now := time.Now().UTC()
	if raw := os.Getenv("DEPARTURE_ROOT_TIME"); raw != "" {
		n, e := strconv.ParseInt(raw, 10, 64)
		lifecycleCheck(t, "virtual restart clock", e)
		now = time.Unix(n, 0).UTC()
	}
	var mu sync.Mutex
	clock := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	confirmer := &termfence.Confirmer{Self: func() boxid.Cloud {
		return boxid.Cloud{Provider: "aws", Account: self.Account, Region: self.Region, InstanceID: self.IID}
	}, Now: clock, API: func(context.Context, string) (termfence.EC2, error) { return departureRootEC2{}, nil }}
	q := &departureSQSTransport{queue: ref, body: ""}
	env := func(k string) string {
		switch k {
		case "CARLOS_REGION_HA":
			return "true"
		case "CARLOS_DEPLOYMENT_BUCKET":
			return "deployment"
		case departureBindingsEnv:
			return `{"leo":"i-0123456789abcdef0","sophie":"i-1123456789abcdef0","third":"i-2123456789abcdef0"}`
		}
		return ""
	}
	c, life, err := armHADepartures(t.Context(), departureArm{Getenv: env, Registry: reg, Service: svc, Backend: eb, Confirmer: confirmer, Inventory: inv, OpenStore: func(context.Context) (release.Store, error) { return store, nil }, MakeQueue: func(ctx context.Context) (hadeparture.Queue, error) {
		return q.open(ctx, departureCloud(hadeparture.Box{Ref: self.Ref, InstanceID: self.IID, Account: self.Account, Scope: scope}))
	}, Verifier: boxid.Verifier{Account: self.Account, Certs: map[string]*x509.Certificate{self.Region: cert}}, Self: hadeparture.Box{Ref: self.Ref, InstanceID: self.IID, Account: self.Account, Scope: scope}})
	lifecycleCheck(t, "departure arm", err)
	select {
	case <-life.Started():
	case <-time.After(30 * time.Second):
		t.Fatal("departure startup did not acknowledge real empty receive")
	}
	// Scheduling is controlled by the parent so death falls exactly after one
	// import. All effects below use the production callbacks and transports.
	lifecycleCheck(t, "join departure worker", life.Stop(context.Background()))
	c.cfg.Now = clock
	c.cfg.Cache.Now = clock
	svc.DutyStore = reg
	svc.SetDutyView(func(registry.Route) boxchoice.WakeSnapshot {
		return boxchoice.WakeSnapshot{Usable: true, Self: ref, Serving: []boxchoice.Candidate{{BoxID: ref}}}
	})
	for _, peer := range []string{"leo", "sophie", "third"} {
		_, err = c.cfg.Identities.Observe(t.Context(), hadeparture.BoxObservation{Known: true, Box: hadeparture.Box{Ref: peer, Scope: scope}, EdgesKey: "control/edges/" + peer + ".json", EdgesETag: "fixture-observed"})
		lifecycleCheck(t, "verified peer observation", err)
	}
	sd := newScheduleDeps(reg, store, svc, nil, eb.DataDir)
	sd.runner.Now = clock
	tick := departureTickHandler(t.Context(), sd.runner)
	var imported int
	actualAdopt := c.cfg.Adopt
	c.cfg.Adopt = func(ctx context.Context, h provision.DepartureHost, d registry.HADeparture, v hafresh.View) (activator.AdoptResult, error) {
		result, e := actualAdopt(ctx, h, d, v)
		if result == activator.Adopted && e == nil {
			imported++
		}
		return result, e
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fail := func(e error) bool {
			if e != nil {
				http.Error(w, e.Error(), 500)
				return true
			}
			return false
		}
		switch strings.TrimPrefix(r.URL.Path, "/departure/") {
		case "sidecar-start":
			row, e := reg.Get(departureSidecarHost)
			if fail(e) {
				return
			}
			if row == nil {
				http.Error(w, "sidecar absent", 500)
				return
			}
			if fail(svc.WakeWorker(*row)) {
				return
			}
		case "register":
			due, e := strconv.ParseInt(r.URL.Query().Get("due"), 10, 64)
			if fail(e) {
				return
			}
			for _, host := range []string{lifecycleHost, lifecycleSibling} {
				if fail(reg.UpsertTimer(registry.Timer{Host: host, Name: r.URL.Query().Get("name"), Kind: "once", Spec: fmt.Sprintf("at %d", due), Path: "/remind", NextAt: due, DueAt: due})) {
					return
				}
			}
		case "tick":
			if value := r.URL.Query().Get("at"); value != "" {
				n, e := strconv.ParseInt(value, 10, 64)
				if fail(e) {
					return
				}
				mu.Lock()
				now = time.Unix(n, 0).UTC()
				mu.Unlock()
			}
			tick(w, r)
		case "shutdown":
			ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
			defer cancel()
			svc.Shutdown(ctx)
		case "event":
			peer := departureRootSelf(r.URL.Query().Get("ref"))
			eventQueue := &departureSQSTransport{queue: ref, body: string(terminationHint(peer.IID))}
			adapter, e := eventQueue.open(r.Context(), boxid.Cloud{Provider: "aws", Account: self.Account, Region: self.Region, InstanceID: self.IID})
			if fail(e) {
				return
			}
			messages, e := adapter.Receive(r.Context(), hadeparture.LongPoll)
			if fail(e) {
				return
			}
			for _, message := range messages {
				if fail(c.record(r.Context(), message)) {
					return
				}
			}
			if fail(c.step(r.Context())) {
				return
			}
		case "scan":
			mu.Lock()
			now = now.Add(301 * time.Second)
			at := now
			mu.Unlock()
			cfg := provision.ReconcileConfig{DataDir: eb.DataDir, Departures: inv.Begin(fmt.Sprint(at.Unix()), at, at, true), Layout: func(context.Context, release.Store) (string, error) { return release.LayoutModeNested, nil }}
			if fail(provision.Reconcile(r.Context(), store, reg, cfg)) || fail(provision.ReconcileSidecars(r.Context(), store, reg, cfg)) {
				return
			}
			ctx, cancel := context.WithCancel(r.Context())
			defer cancel()
			before := c.cfg.Adopt
			if r.URL.Query().Get("partial") == "1" {
				c.cfg.Adopt = func(ctx context.Context, h provision.DepartureHost, d registry.HADeparture, v hafresh.View) (activator.AdoptResult, error) {
					result, e := before(ctx, h, d, v)
					if e == nil && result == activator.Adopted {
						cancel()
					}
					return result, e
				}
			}
			_, e := c.ScanPass(ctx)
			c.cfg.Adopt = before
			if e != nil && ctx.Err() == nil {
				if fail(e) {
					return
				}
			}
		}
		state := departureRootState{Timers: map[string][]registry.Timer{}, Owned: map[string]bool{}, Imported: imported}
		for _, host := range []string{lifecycleHost, lifecycleSibling} {
			state.Timers[host], err = reg.TimersFor(host)
			if fail(err) {
				return
			}
			state.Owned[host] = svc.Owns(host)
		}
		state.Sidecar, err = reg.Get(departureSidecarHost)
		if fail(err) {
			return
		}
		state.Owned[departureSidecarHost] = svc.Owns(departureSidecarHost)
		summary, e := reg.DepartureSummary(r.Context())
		if fail(e) {
			return
		}
		state.Pending = summary.Count
		_ = json.NewEncoder(w).Encode(state)
	})
}

func departureRootCall(t *testing.T, data, command string) departureRootState {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(data, "cold-root-admin"))
	lifecycleCheck(t, "departure admin address", err)
	client := &http.Client{Timeout: 45 * time.Second}
	defer client.CloseIdleConnections()
	resp, err := client.Post(string(raw)+"/departure/"+command, "application/json", nil)
	lifecycleCheck(t, "departure callback "+command, err)
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	lifecycleCheck(t, "departure response", err)
	if resp.StatusCode != 200 {
		t.Fatalf("departure %s: %d %s", command, resp.StatusCode, body)
	}
	var state departureRootState
	lifecycleCheck(t, "departure state", json.Unmarshal(body, &state))
	return state
}
func departureRootWait(t *testing.T, data, name string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Minute)
	var state departureRootState
	for time.Now().Before(deadline) {
		state = departureRootCall(t, data, "state")
		delivered := 0
		for _, timers := range state.Timers {
			for _, timer := range timers {
				if timer.Name == name && timer.NextAt == 0 && timer.LastStatus == "200" {
					delivered++
				}
			}
		}
		if delivered == 2 {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("schedule did not deliver both durable registrations without visitors: %+v", state)
}
func departureRootSecrets(t *testing.T) [32]byte {
	var all strings.Builder
	for _, host := range []string{lifecycleHost, lifecycleSibling} {
		raw, err := os.ReadFile(filepath.Join(provision.InstanceDir("/data", host), host+".env"))
		lifecycleCheck(t, "instance secrets", err)
		found := map[string]bool{}
		for _, line := range strings.Split(string(raw), "\n") {
			if strings.HasPrefix(line, "CARLOS_ADMIN_TOKEN=") || strings.HasPrefix(line, "CARLOS_INSTANCE_KEY=") {
				key, value, _ := strings.Cut(line, "=")
				found[key] = value != ""
				all.WriteString(line)
			}
		}
		if !found["CARLOS_ADMIN_TOKEN"] || !found["CARLOS_INSTANCE_KEY"] {
			t.Fatal("missing token or instance key", host)
		}
	}
	if all.Len() == 0 {
		t.Fatal("no instance token/key identity")
	}
	return sha256.Sum256([]byte(all.String()))
}
func departureRootThird(t *testing.T, f *coldRootHarness) string {
	data := "/data/cold-third"
	uid, gid := generationRunnerRegistryUser(t)
	lifecycleCheck(t, "third registry directory", os.Mkdir(data, 0755))
	reg, err := registry.Open(filepath.Join(data, "registry.db"))
	lifecycleCheck(t, "third registry", err)
	for _, host := range []string{lifecycleHost, lifecycleSibling} {
		rt, e := f.reg.Get(host)
		lifecycleCheck(t, "source route", e)
		if rt == nil {
			t.Fatal("source route absent")
		}
		lifecycleCheck(t, "third route", reg.Upsert(*rt))
	}
	reg.Close()
	lifecycleCheck(t, "third registry ownership", filepath.Walk(data, func(path string, _ os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		return os.Chown(path, uid, gid)
	}))
	cmd := exec.Command("/opt/carlos/carlos", "-test.run=^TestColdPlacementRootAgent$", "-test.v", "-test.timeout=15m")
	cmd.Dir = data
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid)}, AmbientCaps: []uintptr{unix.CAP_NET_BIND_SERVICE}}
	for k, v := range f.env {
		switch k {
		case "COLD_ROOT_BOX":
			v = "third"
		case "COLD_ROOT_HTTPS":
			v = "127.0.0.3:443"
		case "CARLOS_DATA_DIR", "TMPDIR":
			v = data
		}
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	log, err := os.Create(filepath.Join(data, "edge.log"))
	lifecycleCheck(t, "third log", err)
	cmd.Stdout = log
	cmd.Stderr = log
	lifecycleCheck(t, "third process", cmd.Start())
	t.Cleanup(func() {
		_ = cmd.Process.Signal(os.Interrupt)
		timer := time.AfterFunc(10*time.Second, func() { _ = cmd.Process.Kill() })
		_ = cmd.Wait()
		timer.Stop()
		log.Close()
	})
	deadline := time.Now().Add(time.Minute)
	for time.Now().Before(deadline) {
		if _, e := os.Stat(filepath.Join(data, "cold-root-admin")); e == nil {
			return data
		}
		time.Sleep(100 * time.Millisecond)
	}
	raw, _ := os.ReadFile(log.Name())
	t.Fatalf("third process did not arm: %s", raw)
	return ""
}

// Permits only loopback HTTP/TLS storage and the local control relay. No cloud
// call escapes the EC2/SQS/storage fixtures. Run only on the designated runner.
func TestHADepartureRootLifecycle(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Fatal("rootrunner requires real root")
	}
	for _, mode := range []string{"partial-scanner-death", "completed-adopter-death"} {
		t.Run(mode, func(t *testing.T) {
			f := newColdRootHarness(t, "departure-"+mode)
			due := time.Now().Unix() - 1
			departureRootCall(t, "/data", fmt.Sprintf("register?name=bootstrap&due=%d", due))
			departureRootCall(t, "/data", "tick")
			departureRootWait(t, "/data", "bootstrap")
			identity := departureRootSecrets(t)
			future := time.Now().Add(48 * time.Hour).Unix()
			departureRootCall(t, "/data", fmt.Sprintf("register?name=reminder&due=%d", future))
			departureRootCall(t, "/data", "shutdown")
			for _, host := range []string{lifecycleHost, lifecycleSibling} {
				files, err := lease.NewFilesStore(t.Context(), "data", "eu-west-1")
				lifecycleCheck(t, "wake storage", err)
				prefix := "instances/" + host + "/files/0/"
				m, found, err := hostfiles.Load(t.Context(), files, prefix)
				lifecycleCheck(t, "synced manifest", err)
				if !found {
					t.Fatal("no synced manifest")
				}
				wake, found, err := hostfiles.LoadWake(t.Context(), files, prefix, m, nil)
				lifecycleCheck(t, "synced wake", err)
				if !found || len(wake.Timers) != 1 || wake.Timers[0].Name != "reminder" {
					t.Fatal("shutdown did not sync future timer", wake)
				}
			}
			lifecycleCheck(t, "mock termination", os.WriteFile(filepath.Join(lifecycleHome, "ec2-state"), []byte("terminated"), 0644))
			// P18's operator cleanup is explicit. Neither fixed-ref receiver deletes it.
			lifecycleCheck(t, "retire source edges", f.store.Delete(t.Context(), edgesFileKey("leo")))
			departureRootCall(t, f.ingress, "event?ref=leo")
			var state departureRootState
			if mode == "partial-scanner-death" {
				state = departureRootCall(t, f.ingress, "scan?partial=1")
				if state.Imported != 1 || state.Pending == 0 {
					t.Fatal("partial scanner boundary", state)
				}
			} else {
				state = departureRootCall(t, f.ingress, "scan")
				for i := 0; i < 4 && state.Pending != 0; i++ {
					state = departureRootCall(t, f.ingress, "scan")
				}
				if state.Pending != 0 || state.Imported != 2 {
					t.Fatal("first adopter not complete", state)
				}
			}
			for _, owned := range state.Owned {
				if owned {
					t.Fatal("adoption woke a future timer")
				}
			}
			lifecycleCheck(t, "kill scanner process", f.cmd.Process.Kill())
			lifecycleCheck(t, "retire scanner edges", f.store.Delete(t.Context(), edgesFileKey("sophie")))
			lifecycleCheck(t, "original EC2 observation forgotten", os.WriteFile(filepath.Join(lifecycleHome, "ec2-forgotten"), []byte(departureRootSelf("leo").IID), 0644))
			f.env["DEPARTURE_ROOT_TIME"] = strconv.FormatInt(future+1, 10)
			third := departureRootThird(t, f)
			departureRootCall(t, third, "event?ref=leo")
			departureRootCall(t, third, "event?ref=sophie")
			state = departureRootCall(t, third, "scan")
			for i := 0; i < 10 && state.Pending != 0; i++ {
				state = departureRootCall(t, third, "scan")
			}
			if state.Pending != 0 {
				t.Fatal("new registry did not finish both departures", state)
			}
			for _, owned := range state.Owned {
				if owned {
					t.Fatal("finalization woke sleeping host")
				}
			}
			// All later authority comes from the new unclean markers and durable proof;
			// no old cloud observation is available when the due clock jumps forward.
			lifecycleCheck(t, "EC2 forgot", os.WriteFile(filepath.Join(lifecycleHome, "ec2-state"), []byte("error"), 0644))
			departureRootCall(t, third, fmt.Sprintf("tick?at=%d", future+1))
			departureRootWait(t, third, "reminder")
			if after := departureRootSecrets(t); after != identity {
				t.Fatal("token/key identity changed after restore")
			}
			for _, host := range []string{lifecycleHost, lifecycleSibling} {
				v, err := lease.ReadLock(t.Context(), "data", "instances/"+host, "eu-west-1")
				lifecycleCheck(t, "final writer readback", err)
				owner, ok := hafresh.ParseOwner(v.Lock.Owner)
				if !ok || owner.Ref != "third" {
					t.Fatal("wrong final writer", v)
				}
			}
			departureRootCall(t, third, "shutdown")
		})
	}
}
