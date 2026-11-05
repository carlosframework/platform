//go:build linux && rootrunner

package host

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/hostfiles"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

const departureSidecarHost = "bot.lifecycle.bab.sidecar.internal"

type departureSidecarDelivery struct {
	Starts         int
	Due, Delivered int64
}

func departureSidecarReceipt() string {
	return filepath.Join(provision.InstanceDir("/data", departureSidecarHost), departureSidecarHost, "delivery.json")
}

func init() {
	if len(os.Args) != 2 || os.Args[1] != "b6-sidecar" {
		return
	}
	if os.Getenv("CARLOS_SIDECAR_HOST") != departureSidecarHost {
		panic("wrong sidecar identity")
	}
	// This executable is the signed tenant payload, launched by the real worker unit.
	db, err := sql.Open("sqlite", provision.NestedDBPath("/data", departureSidecarHost))
	if err != nil {
		panic(err)
	}
	if _, err = db.Exec("PRAGMA journal_mode=WAL; CREATE TABLE IF NOT EXISTS delivery (at INTEGER)"); err != nil {
		panic(err)
	}
	path := departureSidecarReceipt()
	var receipt departureSidecarDelivery
	raw, err := os.ReadFile(path)
	if err == nil {
		if err = json.Unmarshal(raw, &receipt); err != nil {
			panic(err)
		}
	} else if !os.IsNotExist(err) {
		panic(err)
	}
	receipt.Starts++
	if receipt.Starts == 1 {
		receipt.Due = time.Now().Add(90 * time.Second).Unix()
	} else {
		if time.Now().Unix() < receipt.Due {
			panic("sidecar delivered before due")
		}
		receipt.Delivered = time.Now().Unix()
	}
	if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		panic(err)
	}
	raw, err = json.Marshal(receipt)
	if err != nil {
		panic(err)
	}
	if err = os.WriteFile(path, raw, 0600); err != nil {
		panic(err)
	}
	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", os.Getenv("CARLOS_AGENT_SOCKET"))
	}}
	client := &http.Client{Transport: tr, Timeout: 5 * time.Second}
	post := func(verb, body string) {
		req, err := http.NewRequest(http.MethodPost, "http://carlos/v1/"+verb, strings.NewReader(body))
		if err != nil {
			panic(err)
		}
		req.Header.Set("Carlos-Sidecar-Host", departureSidecarHost)
		req.Header.Set("Authorization", "Bearer "+os.Getenv("CARLOS_SIDECAR_TOKEN"))
		resp, err := client.Do(req)
		if err != nil {
			panic(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusNoContent {
			panic(fmt.Sprintf("worker %s: %d", verb, resp.StatusCode))
		}
	}
	post("ready", `{"version":"v1"}`)
	if receipt.Starts == 1 {
		post("next-due", fmt.Sprintf(`{"at":%d}`, receipt.Due))
	}
	for {
		time.Sleep(time.Hour)
	}
}

func departureSidecarCreate(t *testing.T, store release.Store, reg *registry.Registry, cfg provision.ReconcileConfig) {
	t.Helper()
	_, err := store.Put(t.Context(), "accounts/bab/account.json", []byte(`{"id":1,"sqid":"bab","name":"Shop","created_at":"2026-11-05T00:00:00Z"}`), "")
	lifecycleCheck(t, "sidecar account", err)
	lifecycleCheck(t, "sidecar manifest", provision.PutSidecarManifest(t.Context(), store, "bab", "lifecycle", provision.SidecarManifest{Schema: 1, App: "lifecycle", Args: []string{"b6-sidecar"}}))
	rec := provision.SidecarRecord{Schema: 1, Name: "bot", Host: departureSidecarHost, Account: "bab", App: "lifecycle", Channel: "stable", HA: true, CreatedAt: time.Now().UTC()}
	lifecycleCheck(t, "create born HA sidecar record", provision.CreateSidecarRecord(t.Context(), store, rec))
	stored, err := provision.GetSidecarRecord(t.Context(), store, rec.Account, rec.App, rec.Name)
	lifecycleCheck(t, "read created sidecar", err)
	if stored == nil || !stored.HA || stored.Region != "" {
		t.Fatal("sidecar birth stamp or home scope", stored)
	}
	lifecycleCheck(t, "reconcile born HA sidecar", provision.ReconcileSidecars(t.Context(), store, reg, cfg))
	row, err := reg.Get(departureSidecarHost)
	lifecycleCheck(t, "sidecar route", err)
	if row == nil || !row.HA || !row.IsSidecar() || !row.Provisioned || row.Socket != "" || row.Addr != "" {
		t.Fatal("sidecar route not derived from created record", row)
	}
}

func TestSidecarHADepartureRootLifecycle(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Fatal("rootrunner requires real root")
	}
	f := newColdRootHarness(t, "departure-sidecar")
	state := departureRootCall(t, "/data", "sidecar-start")
	if !state.Owned[departureSidecarHost] {
		t.Fatal("real source worker not acquired", state)
	}
	files, err := lease.NewFilesStore(t.Context(), "data", "eu-west-1")
	lifecycleCheck(t, "sidecar files store", err)
	prefix := "instances/" + departureSidecarHost + "/files/0/"
	var receipt departureSidecarDelivery
	var wake hostfiles.WakeState
	synced := false
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		raw, err := os.ReadFile(departureSidecarReceipt())
		if err == nil {
			lifecycleCheck(t, "worker receipt", json.Unmarshal(raw, &receipt))
		}
		m, found, err := hostfiles.Load(t.Context(), files, prefix)
		lifecycleCheck(t, "sidecar manifest", err)
		if found {
			var ok bool
			wake, ok, err = hostfiles.LoadWake(t.Context(), files, prefix, m, nil)
			lifecycleCheck(t, "sidecar wake", err)
			if ok && receipt.Starts == 1 && wake.NextDue == receipt.Due && receipt.Due > time.Now().Unix() {
				synced = true
				break
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !synced {
		t.Fatal("real worker's next_due did not sync while awake", receipt, wake)
	}
	departureRootCall(t, "/data", "shutdown")
	// As in T, the stopped service process stays only as the trusted control
	// transport relay for the independent survivor on this one-kernel runner.
	v, err := lease.ReadLock(t.Context(), "data", "instances/"+departureSidecarHost, "eu-west-1")
	lifecycleCheck(t, "sidecar sleep marker", err)
	if v.Lock.Release == nil || v.Lock.Release.Box != "leo" || v.Lock.Release.Lifetime == "" {
		t.Fatal("missing source release marker", v)
	}
	// Erase the local receipt: the survivor must restore it from published files.
	lifecycleCheck(t, "remove source receipt", os.Remove(departureSidecarReceipt()))
	lifecycleCheck(t, "confirmed fixture termination", os.WriteFile(filepath.Join(lifecycleHome, "ec2-state"), []byte("terminated"), 0644))
	lifecycleCheck(t, "retire fixed source publication", f.store.Delete(t.Context(), edgesFileKey("leo")))
	departureRootCall(t, f.ingress, "event?ref=leo")
	for i := 0; i < 5; i++ {
		state = departureRootCall(t, f.ingress, "scan")
		if state.Pending == 0 {
			break
		}
	}
	if state.Pending != 0 || state.Imported != 1 || state.Owned[departureSidecarHost] {
		t.Fatal("sidecar import/finalization", state)
	}
	if state.Sidecar == nil || state.Sidecar.NextDue != receipt.Due {
		t.Fatal("next_due not imported into survivor registry", state)
	}
	if _, err = os.Stat(departureSidecarReceipt()); !os.IsNotExist(err) {
		t.Fatal("adoption restored or started sidecar before due", err)
	}
	deadline = time.Now().Add(2 * time.Minute)
	for time.Now().Before(deadline) {
		raw, err := os.ReadFile(departureSidecarReceipt())
		var delivered departureSidecarDelivery
		if err == nil && json.Unmarshal(raw, &delivered) == nil && delivered.Starts == 2 && delivered.Delivered >= receipt.Due {
			state = departureRootCall(t, f.ingress, "state")
			if state.Owned[departureSidecarHost] && state.Sidecar != nil && state.Sidecar.NextDue == 0 {
				v, err = lease.ReadLock(t.Context(), "data", "instances/"+departureSidecarHost, "eu-west-1")
				lifecycleCheck(t, "survivor writer", err)
				owner, valid := hafresh.ParseOwner(v.Lock.Owner)
				if !valid || owner.Ref != "sophie" || owner.IID != departureRootSelf("sophie").IID {
					t.Fatal("survivor does not own lease", v)
				}
				t.Logf("sidecar timer delivered unattended: due=%d delivered=%d starts=%d imported=%d", receipt.Due, delivered.Delivered, delivered.Starts, state.Imported)
				departureRootCall(t, f.ingress, "shutdown")
				return
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatal("survivor did not restore and deliver the sidecar timer without a visitor", state)
}
