//go:build linux && rootrunner

package host

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

type g2Response struct {
	Status  int
	Headers http.Header
	Body    []byte
	Elapsed time.Duration
	Err     error
}
type g2Delivery struct {
	Ref        string         `json:"ref"`
	PID        int            `json:"pid"`
	Cgroup     string         `json:"cgroup"`
	Deliveries map[string]int `json:"deliveries"`
}

func g2Request(client *http.Client, host, method, id, hop string) g2Response {
	return g2RequestContext(context.Background(), client, host, method, id, hop)
}
func g2RequestContext(ctx context.Context, client *http.Client, host, method, id, hop string) g2Response {
	start := time.Now()
	req, err := http.NewRequestWithContext(ctx, method, "https://"+host+"/", strings.NewReader(id))
	if err != nil {
		return g2Response{Err: err}
	}
	if hop != "" {
		req.Header.Set("X-Carlos-Hop", "1")
		req.Header.Set("X-Carlos-Hop-Auth", hop)
	}
	response, err := client.Do(req)
	if err != nil {
		return g2Response{Elapsed: time.Since(start), Err: err}
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	return g2Response{Status: response.StatusCode, Headers: response.Header.Clone(), Body: body, Elapsed: time.Since(start), Err: err}
}
func g2LogResponse(t *testing.T, name string, response g2Response) {
	t.Helper()
	t.Logf("HTTP case=%s status=%d elapsed=%s headers=%v body=%s error=%v", name, response.Status, response.Elapsed, response.Headers, response.Body, response.Err)
}

const g2C1Body = "This instance cannot wake right now. Please try again shortly.\n"

func g2C1(response g2Response) error {
	if response.Err != nil || response.Status != 503 ||
		!slices.Equal(response.Headers.Values("Retry-After"), []string{"10"}) ||
		!slices.Equal(response.Headers.Values("X-Carlos-Holder"), []string{"none"}) ||
		string(response.Body) != g2C1Body {
		return fmt.Errorf("%s: expected exact C1 refusal: %+v", g2PoolViolation, response)
	}
	return nil
}

func g2LeftoverResponse(response g2Response) error {
	if response.Err != nil || response.Status != 503 ||
		!slices.Equal(response.Headers.Values("Retry-After"), []string{"10"}) ||
		string(response.Body) != "instance failed to wake\n" {
		return fmt.Errorf("expected leftover-data refusal: %+v", response)
	}
	return nil
}

func g2ServedDelivery(response g2Response, ref string) (g2Delivery, error) {
	var delivery g2Delivery
	if response.Err != nil || response.Status != 200 {
		return delivery, fmt.Errorf("expected successful peer response: %+v", response)
	}
	if err := json.Unmarshal(response.Body, &delivery); err != nil {
		return delivery, err
	}
	if delivery.Ref != ref || delivery.PID <= 1 || !strings.Contains(delivery.Cgroup, "carlos-instance") {
		return delivery, fmt.Errorf("%s: wrong writer or missing nested cgroup: %+v", g2PoolViolation, delivery)
	}
	return delivery, nil
}

func g2PollOutcome(ctx context.Context, next func(context.Context) g2Response, expected func(g2Response) error, interim func() error, pause func(context.Context) error) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		response := next(ctx)
		wantErr := expected(response)
		if wantErr == nil {
			return ctx.Err()
		}
		if err := g2C1(response); err != nil {
			return fmt.Errorf("%v; %w", wantErr, err)
		}
		if err := interim(); err != nil {
			return err
		}
		if err := pause(ctx); err != nil {
			return err
		}
	}
}

func g2Outcome(t *testing.T, client *http.Client, name, host, method, id, hop string, expected func(g2Response) error, interim func()) {
	t.Helper()
	started := time.Now()
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	count := 0
	reached := false
	var timeToExpected time.Duration
	defer func() {
		t.Logf("readiness case=%s interim_count=%d time_to_expected=%s elapsed=%s expected_outcome=%t", name, count, timeToExpected, time.Since(started), reached)
	}()
	err := g2PollOutcome(ctx, func(ctx context.Context) g2Response {
		response := g2RequestContext(ctx, client, host, method, id, hop)
		g2LogResponse(t, name, response)
		return response
	}, expected, func() error {
		count++
		interim()
		return nil
	}, func(ctx context.Context) error {
		timer := time.NewTimer(250 * time.Millisecond)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			return nil
		}
	})
	g2Must(t, err)
	reached = true
	timeToExpected = time.Since(started)
}

func g2Served(t *testing.T, client *http.Client, name, host, ref string, interim func()) g2Delivery {
	t.Helper()
	var delivery g2Delivery
	g2Outcome(t, client, name, host, "GET", "", "", func(response g2Response) error {
		var err error
		delivery, err = g2ServedDelivery(response, ref)
		return err
	}, interim)
	return delivery
}
func g2Refused(t *testing.T, client *http.Client, name, host, hop string) {
	t.Helper()
	g2Outcome(t, client, name, host, "POST", name, hop, g2C1, func() {
		t.Fatal("C1 is already the expected refusal outcome")
	})
}
func g2Lock(t *testing.T, store release.Store, host string) hafresh.View {
	t.Helper()
	raw, etag, err := store.Get(t.Context(), "instances/"+host+"/lock.json")
	if errors.Is(err, os.ErrNotExist) {
		return hafresh.View{Absent: true}
	}
	g2Must(t, err)
	view, err := hafresh.DecodeLock(raw, etag)
	g2Must(t, err)
	return view
}
func g2Put(t *testing.T, store release.Store, key string, value []byte) {
	t.Helper()
	_, etag, err := store.Get(t.Context(), key)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	_, err = store.Put(t.Context(), key, value, etag)
	g2Must(t, err)
}
func g2Serial(t *testing.T, store release.Store) {
	g2Must(t, release.BumpSerial(t.Context(), store, time.Now()))
}
func g2WaitRemintedRow(t *testing.T, a *g2Box, store release.Store, name string) {
	t.Helper()
	g2Serial(t, store)
	remintStarted := time.Now()
	nextSerial := remintStarted.Add(20 * time.Second)
	g2Wait(t, "A reminted eligible row for "+name, 180*time.Second, func() bool {
		row, err := a.reg.Get(g2Host)
		if err == nil && row != nil {
			return true
		}
		if !time.Now().Before(nextSerial) {
			g2Serial(t, store)
			nextSerial = time.Now().Add(20 * time.Second)
		}
		return false
	})
	t.Logf("%s time_to_remint=%s", name, time.Since(remintStarted))
}
func g2ZeroAcquire(events []g2S3Event, ip, host string) error {
	for _, event := range events {
		if event.Source == ip && event.Method == "PUT" && event.Path == "/"+g2Data+"/instances/"+host+"/lock.json" && !event.Release {
			return fmt.Errorf("%s: ineligible box attempted lock PUT: %+v", g2PoolViolation, event)
		}
	}
	return nil
}
func g2NoLocal(t *testing.T, box *g2Box, storage *g2Storage, since int) {
	t.Helper()
	g2NoLocalHost(t, box, storage, since, g2Host)
}
func g2Stopped(t *testing.T, state g2State, host string) {
	t.Helper()
	pid, ok := state.TenantPIDs[host]
	if !ok || (pid != "0" && pid != "") || strings.Contains(state.TenantCgroups[host], "populated 1") {
		t.Fatalf("%s: host %s has live or missing process evidence: %+v", g2PoolViolation, host, state)
	}
}
func g2NoLocalHost(t *testing.T, box *g2Box, storage *g2Storage, since int, host string) {
	t.Helper()
	state := box.state()
	t.Logf("A evidence %s", g2JSON(t, state))
	g2Stopped(t, state, host)
	g2Must(t, g2ZeroAcquire(storage.snapshot()[since:], box.ip, host))
	view := g2Lock(t, storage.data, host)
	t.Logf("lock evidence %s", g2JSON(t, view))
	if owner, ok := hafresh.ParseOwner(view.Lock.Owner); ok && owner.IID == box.iid && !view.Absent {
		t.Fatalf("%s: A holds lock", g2PoolViolation)
	}
}
func g2WaitReleased(t *testing.T, storage *g2Storage, iid string) hafresh.View {
	t.Helper()
	return g2WaitReleasedHost(t, storage, iid, g2Host)
}
func g2WaitReleasedHost(t *testing.T, storage *g2Storage, iid, host string) hafresh.View {
	t.Helper()
	var view hafresh.View
	g2Wait(t, "real idle sleep and release", 100*time.Second, func() bool {
		view = g2Lock(t, storage.data, host)
		return view.Lock.Release != nil && view.Lock.Release.IID == iid
	})
	t.Logf("release evidence %s", g2JSON(t, view))
	return view
}
func g2WaitPeer(t *testing.T, store release.Store, ref string, pools []string) {
	t.Helper()
	g2Wait(t, "production peer publication "+ref, 100*time.Second, func() bool {
		raw, _, err := store.Get(t.Context(), "control/edges/"+ref+".json")
		if err != nil {
			return false
		}
		var file struct {
			Pools      []string       `json:"served_pools"`
			Generation string         `json:"generation"`
			Hosts      map[string]any `json:"hosts"`
		}
		return json.Unmarshal(raw, &file) == nil && slices.Equal(file.Pools, pools) && file.Generation != ""
	})
	// The real edge polls its peer view; no in-process refresh seam.
	time.Sleep(35 * time.Second)
}
func g2PoolRecords() []provision.Record {
	var records []provision.Record
	for _, host := range []string{g2Host, g2AbsentOldHost, g2AbsentRowHost} {
		records = append(records, provision.Record{Schema: 1, Host: host, Slug: strings.SplitN(host, ".", 2)[0], Account: g2Account, App: g2App, Pool: "ha", Region: "ie", Channel: "stable", HA: true, CreatedAt: time.Now().Add(-time.Hour).UTC()})
	}
	return records
}
func g2AbsentPrefix(ctx context.Context, store release.Store, host string, leftover bool) error {
	prefix := "instances/" + host + "/"
	keys, err := store.List(ctx, prefix)
	if err != nil {
		return err
	}
	if slices.Contains(keys, prefix+"lock.json") || (len(keys) > 0) != leftover {
		return fmt.Errorf("absent-lock precondition host=%s leftover=%t keys=%v", host, leftover, keys)
	}
	return nil
}
func g2HeldBy(t *testing.T, storage *g2Storage, host, iid string) {
	t.Helper()
	view := g2Lock(t, storage.data, host)
	owner, ok := hafresh.ParseOwner(view.Lock.Owner)
	if view.Absent || !ok || owner.IID != iid || view.Lock.Generation <= 0 || view.Lock.Release != nil {
		t.Fatalf("expected %s held by %s: %+v", host, iid, view)
	}
}

func g2Seed(t *testing.T, storage *g2Storage) (g2Config, []byte) {
	cert, key, ca := g2Certificates(t)
	secret, _, err := appconfig.GenerateKey()
	g2Must(t, err)
	config := g2Config{Certificate: cert, CertificateKey: key, CA: ca, SecretsKey: secret, Records: g2PoolRecords()}
	_, err = storage.deploy.Put(t.Context(), provision.ManifestKey(g2Account, g2App), g2JSON(t, provision.Manifest{Schema: 1, App: g2App, Domain: "g2fix.test", Pool: "ha", Channel: "stable", Regions: []string{"ie"}}), "")
	g2Must(t, err)
	for _, rec := range config.Records {
		g2Must(t, provision.CreateRecord(t.Context(), storage.deploy, rec))
	}
	for _, host := range []string{g2Alias, g2Regional} {
		claim := domains.Claim{Schema: 1, Host: host, Account: g2Account, App: g2App, Route: g2Host, CreatedAt: time.Now().UTC().Format(time.RFC3339)}
		if host == g2Regional {
			claim.Schema = 2
			claim.Placements = []domains.Placement{{Region: "ie", Host: g2Host}}
		}
		_, err := storage.deploy.Put(t.Context(), domains.ClaimKey(host), g2JSON(t, claim), "")
		g2Must(t, err)
	}
	mesh := make([]byte, 32)
	_, err = rand.Read(mesh)
	g2Must(t, err)
	_, err = storage.deploy.Put(t.Context(), "control/edge-mesh-key", []byte(hex.EncodeToString(mesh)), "")
	g2Must(t, err)
	for _, host := range []string{g2Host, g2Alias, g2Regional, g2AbsentOldHost, g2AbsentRowHost} {
		_, err = storage.deploy.Put(t.Context(), "control/certs/"+host, []byte(key+cert), "")
		g2Must(t, err)
	}
	// A real signed channel and canonical manifest allow before-exec policy to
	// record the exact staged build. There is no build-state bypass.
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	g2Must(t, err)
	config.ReleasePub = base64.StdEncoding.EncodeToString(pub)
	image, err := os.ReadFile(g2Root + "/g2.test")
	g2Must(t, err)
	sum := sha256.Sum256(image)
	manifest := release.Manifest{Schema: 1, App: g2App, Version: g2Version, Kind: "binary", Artifacts: map[string]release.Artifact{"linux-arm64": {File: "g2.test", SHA256: hex.EncodeToString(sum[:]), Size: int64(len(image))}}}
	_, err = storage.deploy.Put(t.Context(), release.ManifestKey(g2Account, g2App, g2Version), g2JSON(t, manifest), "")
	g2Must(t, err)
	_, err = storage.deploy.Put(t.Context(), release.ReleasesPrefix(g2Account, g2App)+g2Version+"/g2.test", image, "")
	g2Must(t, err)
	g2Must(t, release.RootSigner(priv).Promote(t.Context(), storage.deploy, g2Account, g2App, "stable", g2Version))
	g2Serial(t, storage.deploy)
	return config, mesh
}

func g2BoxSnapshotsReady(ctx context.Context, s release.Store, refs []string, now time.Time) error {
	boxes, complete, err := status.LoadBoxesComplete(ctx, s)
	if err != nil {
		return err
	}
	if !complete {
		return errors.New("box snapshot listing is incomplete")
	}
	for _, ref := range refs {
		found := false
		for _, box := range boxes {
			if box.Label == ref && !status.BoxStale(box, now, status.SnapshotPeriod) {
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("no fresh agent snapshot at status/boxes/%s.json", ref)
		}
	}
	return nil
}

func g2WaitBoxSnapshots(t *testing.T, s release.Store, refs ...string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	evidence, err := g2WaitIsolation(ctx, time.Second, func(ctx context.Context) error {
		probeCtx, probeCancel := context.WithTimeout(ctx, 5*time.Second)
		defer probeCancel()
		return g2BoxSnapshotsReady(probeCtx, s, refs, time.Now())
	})
	t.Logf("BOX_SNAPSHOT_READINESS refs=%v %s", refs, g2JSON(t, evidence))
	g2Must(t, err)
}

func TestRootG2PoolIngress(t *testing.T) {
	g2Prereqs(t, "A")
	// Local helpers never call this test: it requires the two driver-owned IIDs.
	g2Wait(t, "peer fixture control", 30*time.Second, func() bool {
		req, _ := http.NewRequest("POST", "http://"+os.Getenv("G2_B_IP")+":9444/", strings.NewReader(`{"Action":"ready"}`))
		req.Header.Set("Authorization", "Bearer "+os.Getenv("G2_TOKEN"))
		r, err := (&http.Client{Timeout: time.Second}).Do(req)
		if err != nil {
			return false
		}
		r.Body.Close()
		return r.StatusCode == 200
	})
	storage := g2MinIO(t)
	config, mesh := g2Seed(t, storage)
	a := g2NewBox(t, "A", config)
	b := g2Peer(t, g2RPC{Action: "configure", Config: config})
	t.Cleanup(func() {
		t.Logf("S3 request census %s", g2JSON(t, storage.snapshot()))
		// B's teardown is also run by SIGTERM if this request is interrupted.
		req, _ := http.NewRequest("POST", "http://"+os.Getenv("G2_B_IP")+":9444/", strings.NewReader(`{"Action":"shutdown"}`))
		req.Header.Set("Authorization", "Bearer "+os.Getenv("G2_TOKEN"))
		r, err := (&http.Client{Timeout: 90 * time.Second}).Do(req)
		if err == nil {
			r.Body.Close()
		} else {
			t.Error(err)
		}
	})
	if a.iid == b.IID || a.state().Ref == b.Ref {
		t.Fatal("distinct IMDS and box references required")
	}
	client := g2Client(t, config.CA)
	b = g2Peer(t, g2RPC{Action: "start"})
	g2Must(t, a.start())
	g2WaitBoxSnapshots(t, storage.deploy, a.state().Ref, b.Ref)
	g2Serial(t, storage.deploy)
	g2WaitPeer(t, storage.deploy, b.Ref, []string{"ha"})
	// Any changed guard is observed at the first ineligible local service,
	// acquisition attempt, or signed-hop acceptance, not at a setup failure.
	start := len(storage.snapshot())
	served := func(name, host, ref string) g2Delivery {
		return g2Served(t, client, name, host, ref, func() { g2NoLocal(t, a, storage, start) })
	}
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	mac := hmac.New(sha256.New, mesh)
	mac.Write([]byte(g2Host + "\n" + ts))
	g2Refused(t, client, "signed-hop-ineligible", g2Host, ts+":"+hex.EncodeToString(mac.Sum(nil)))
	g2NoLocal(t, a, storage, start)
	t.Log("CASE signed-hop-ineligible PASS")

	// Run all lease shapes with the old-row startup and again after explicit
	// row removal. No fake local row replaces the production ingress projection.
	for _, projection := range []string{"old-row-startup", "row-absent"} {
		if projection == "row-absent" {
			g2Must(t, a.reg.Delete(g2Host))
			g2Serial(t, storage.deploy)
			time.Sleep(3 * time.Second)
		}
		start = len(storage.snapshot())
		first := served(projection+"/initial", g2Host, b.Ref)
		held := g2Lock(t, storage.data, g2Host)
		owner, ok := hafresh.ParseOwner(held.Lock.Owner)
		if !ok || owner.IID != b.IID || held.Lock.Generation <= 0 || held.Lock.Release != nil {
			t.Fatalf("expected B live holder: %+v", held)
		}
		second := served(projection+"/held", g2Host, b.Ref)
		if first.PID != second.PID {
			t.Fatal("held request replaced the writer")
		}
		t.Logf("CASE %s/held PASS", projection)
		livePeer := g2Peer(t, g2RPC{Action: "state"})
		t.Logf("B live evidence %s", g2JSON(t, livePeer))
		if livePeer.TenantPIDs[g2Host] == "0" || !strings.Contains(livePeer.TenantCgroups[g2Host], "populated 1") {
			t.Fatal("B has no live nested tenant cgroup")
		}
		for _, kind := range []string{"clean", "unclean"} {
			released := g2WaitReleased(t, storage, b.IID)
			if kind == "clean" && !released.Lock.Release.Clean {
				t.Fatal("real clean release was not clean")
			}
			stoppedPeer := g2Peer(t, g2RPC{Action: "state"})
			t.Logf("B release evidence %s", g2JSON(t, stoppedPeer))
			if stoppedPeer.TenantPIDs[g2Host] != "0" && stoppedPeer.TenantPIDs[g2Host] != "" {
				t.Fatal("B released with a live tenant PID")
			}
			if strings.Contains(stoppedPeer.TenantCgroups[g2Host], "populated 1") {
				t.Fatal("B released with a populated tenant cgroup")
			}
			if kind == "unclean" {
				marker := *released.Lock.Release
				marker.Clean = false
				raw, err := hafresh.MarkerBody(released.Lock.Generation, marker)
				g2Must(t, err)
				_, err = storage.data.Put(t.Context(), "instances/"+g2Host+"/lock.json", raw, released.ETag)
				g2Must(t, err)
			}
			// Restart A through its supported startup path to clear holder-cache
			// history. Its pool remains 'other' and no membership seam is used.
			g2Must(t, a.pools("other"))
			served(projection+"/"+kind, g2Host, b.Ref)
			g2NoLocal(t, a, storage, start)
			t.Logf("CASE %s/%s PASS", projection, kind)
		}
		// Each projection gets its own first-wake host. No previous case can
		// have put a lock or replica object under this prefix.
		fresh := g2AbsentOldHost
		if projection == "row-absent" {
			fresh = g2AbsentRowHost
		}
		g2Must(t, a.pools("other"))
		if projection == "row-absent" {
			g2Must(t, a.reg.Delete(fresh))
			g2Serial(t, storage.deploy)
		}
		g2Must(t, g2AbsentPrefix(t.Context(), storage.data, fresh, false))
		g2Stopped(t, a.state(), fresh)
		g2Stopped(t, g2Peer(t, g2RPC{Action: "state"}), fresh)
		freshStart := len(storage.snapshot())
		g2Served(t, client, projection+"/absent", fresh, b.Ref, func() {
			g2NoLocalHost(t, a, storage, freshStart, fresh)
		})
		g2NoLocalHost(t, a, storage, freshStart, fresh)
		g2HeldBy(t, storage, fresh, b.IID)
		liveFresh := g2Peer(t, g2RPC{Action: "state"})
		if liveFresh.TenantPIDs[fresh] == "" || liveFresh.TenantPIDs[fresh] == "0" || !strings.Contains(liveFresh.TenantCgroups[fresh], "populated 1") {
			t.Fatal("fresh host has no live B tenant", liveFresh)
		}
		t.Logf("CASE %s/absent PASS", projection)

		// Keep the failed run's shape as a refusal witness. Only this host's
		// released lock is deleted; its replica objects remain untouched.
		g2WaitReleasedHost(t, storage, b.IID, fresh)
		g2Stopped(t, g2Peer(t, g2RPC{Action: "state"}), fresh)
		negativeStart := len(storage.snapshot())
		journalCursor := g2Peer(t, g2RPC{Action: "journal-cursor"}).AgentJournal
		g2Must(t, storage.data.Delete(t.Context(), "instances/"+fresh+"/lock.json"))
		g2Must(t, g2AbsentPrefix(t.Context(), storage.data, fresh, true))
		g2Must(t, a.pools("other"))
		if projection == "row-absent" {
			g2Must(t, a.reg.Delete(fresh))
		}
		checkNegative := func() {
			g2NoLocalHost(t, a, storage, negativeStart, fresh)
			g2Stopped(t, g2Peer(t, g2RPC{Action: "state"}), fresh)
			g2Must(t, g2ZeroAcquire(storage.snapshot()[negativeStart:], os.Getenv("G2_B_IP"), fresh))
			g2Must(t, g2AbsentPrefix(t.Context(), storage.data, fresh, true))
		}
		g2Outcome(t, client, projection+"/absent-leftover", fresh, "GET", "", "", func(response g2Response) error {
			if err := g2LeftoverResponse(response); err != nil {
				return err
			}
			var journal string
			g2Wait(t, "B leftover-data journal evidence", 10*time.Second, func() bool {
				checkNegative()
				journal = g2Peer(t, g2RPC{Action: "journal", Value: journalCursor}).AgentJournal
				return strings.Contains(journal, "activator: wake "+fresh+": instance lease refused: leftover data")
			})
			t.Logf("B leftover-data evidence host=%s journal=%s", fresh, journal)
			return nil
		}, checkNegative)
		checkNegative()
		t.Logf("CASE %s/absent-leftover PASS", projection)

		// Aliases still resolve the ordinary host, whose release marker was
		// never deleted. Establish a live B writer before testing each name.
		served(projection+"/alias-precondition", g2Host, b.Ref)
		g2HeldBy(t, storage, g2Host, b.IID)
		served(projection+"/alias", g2Alias, b.Ref)
		t.Logf("CASE %s/alias PASS", projection)
		g2HeldBy(t, storage, g2Host, b.IID)
		served(projection+"/regional", g2Regional, b.Ref)
		t.Logf("CASE %s/regional PASS", projection)
		g2NoLocal(t, a, storage, start)
	}

	// Every POST has a unique receipt ID; replay increments a count rather
	// than being hidden by an application's idempotency response.
	start = len(storage.snapshot())
	served("concurrent-posts/precondition", g2Host, b.Ref)
	g2HeldBy(t, storage, g2Host, b.IID)
	const count = 16
	responses := make([]g2Response, count)
	var wg sync.WaitGroup
	for i := range count {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			responses[i] = g2Request(client, g2Host, "POST", fmt.Sprintf("concurrent-%02d", i), "")
		}(i)
	}
	wg.Wait()
	for i, response := range responses {
		g2LogResponse(t, fmt.Sprintf("concurrent-%02d", i), response)
		if response.Err != nil || response.Status != 200 {
			t.Fatal("concurrent POST failed")
		}
	}
	delivered := served("receipt-counts", g2Host, b.Ref)
	for i := range count {
		if delivered.Deliveries[fmt.Sprintf("concurrent-%02d", i)] != 1 {
			t.Fatal("duplicate or missing delivery", delivered.Deliveries)
		}
	}
	if delivered.Deliveries["signed-hop-ineligible"] != 0 {
		t.Fatalf("%s: refused signed hop went onward", g2PoolViolation)
	}
	g2NoLocal(t, a, storage, start)
	t.Log("CASE concurrent-posts PASS")

	// Freeze only the publisher's S3 writes while retaining its real pool
	// evidence. The peer still serves through its real agent.
	g2WaitReleased(t, storage, b.IID)
	g2Stopped(t, g2Peer(t, g2RPC{Action: "state"}), g2Host)
	start = len(storage.snapshot())
	g2PeerEvidence(t, storage, b.Ref, true, false)
	g2Must(t, a.pools("other"))
	served("eligible-low-headroom", g2Host, b.Ref)
	g2NoLocal(t, a, storage, start)
	storage.holdPeer("")
	t.Log("CASE eligible-low-headroom PASS")
	g2WaitReleased(t, storage, b.IID)
	b = g2Peer(t, g2RPC{Action: "pools", Value: "other"})
	g2Serial(t, storage.deploy)
	g2WaitPeer(t, storage.deploy, b.Ref, []string{"other"})
	g2Stopped(t, g2Peer(t, g2RPC{Action: "state"}), g2Host)
	if g2Lock(t, storage.data, g2Host).Lock.Release == nil {
		t.Fatal("no-eligible-peer needs a released ordinary host")
	}
	start = len(storage.snapshot())
	g2Must(t, a.pools("other"))
	g2Refused(t, client, "no-eligible-peer", g2Host, "")
	g2NoLocal(t, a, storage, start)
	t.Log("CASE no-eligible-peer PASS")
	g2Stopped(t, g2Peer(t, g2RPC{Action: "state"}), g2Host)
	start = len(storage.snapshot())
	g2PeerEvidence(t, storage, b.Ref, false, true)
	g2Must(t, a.pools("other"))
	g2Refused(t, client, "host-advertised-wrong-pool", g2Host, "")
	g2NoLocal(t, a, storage, start)
	storage.holdPeer("")
	t.Log("CASE host-advertised-wrong-pool PASS")

	// Previously awake A, first clean withdrawal, then a stop whose root
	// control channel cannot complete, then a durable owed release.
	for _, fault := range []string{"clean", "blocked-stop", "pending-release"} {
		g2Stopped(t, g2Peer(t, g2RPC{Action: "state"}), g2Host)
		if g2Lock(t, storage.data, g2Host).Lock.Release == nil {
			t.Fatal("withdrawal needs a released ordinary host")
		}
		start = len(storage.snapshot())
		g2Must(t, a.pools("ha"))
		g2Must(t, a.isolationReady("withdrawal/"+fault+"/eligible"))
		g2WaitRemintedRow(t, a, storage.deploy, "withdrawal/"+fault)
		aRef := a.state().Ref
		g2Served(t, client, "withdrawal/"+fault+"/awake", g2Host, aRef, func() {
			g2Stopped(t, g2Peer(t, g2RPC{Action: "state"}), g2Host)
			g2Must(t, g2ZeroAcquire(storage.snapshot()[start:], os.Getenv("G2_B_IP"), g2Host))
		})
		awake := a.state()
		if awake.TenantPIDs[g2Host] == "" || awake.TenantPIDs[g2Host] == "0" || !strings.Contains(awake.TenantCgroups[g2Host], "populated 1") {
			t.Fatal("withdrawal fixture never woke")
		}
		if fault == "blocked-stop" {
			g2Command(t, "systemctl", "kill", "--kill-whom=main", "--signal=STOP", "carlos-instance-control.service")
		}
		if fault == "pending-release" {
			storage.block(true)
		}
		boundary := len(storage.snapshot())
		g2Must(t, a.pools("other"))
		g2Serial(t, storage.deploy)
		g2Refused(t, client, "withdrawal/"+fault+"/fenced", g2Host, "")
		if fault != "clean" {
			g2Wait(t, "withdrawal fault evidence "+fault, 60*time.Second, func() bool {
				state := a.state()
				found := false
				for _, row := range state.Rows {
					if row.Host == g2Host {
						found = true
					}
				}
				if !found {
					t.Fatal("row removed before stop/duties were proven", fault)
				}
				g2Must(t, g2ZeroAcquire(storage.snapshot()[boundary:], a.ip, g2Host))
				return fault != "pending-release" || len(state.Owed) > 0
			})
			if fault == "blocked-stop" {
				g2Command(t, "systemctl", "kill", "--kill-whom=main", "--signal=CONT", "carlos-instance-control.service")
			}
			storage.block(false)
			g2Serial(t, storage.deploy)
		}
		// Observe the release before permitting row disappearance to count as a pass.
		g2WaitPoolWithdrawal(t, func() bool {
			row, err := a.reg.Get(g2Host)
			g2Must(t, err)
			if row != nil {
				g2Serial(t, storage.deploy)
				return false
			}
			view := g2Lock(t, storage.data, g2Host)
			if view.Lock.Release == nil || view.Lock.Release.IID != a.iid {
				t.Fatal("row removed without A release marker", view)
			}
			var deletedAt float64
			g2Must(t, a.audit.QueryRow("SELECT max(at) FROM g2_deletions WHERE host=?", g2Host).Scan(&deletedAt))
			ordered := false
			for _, event := range storage.snapshot()[boundary:] {
				if event.Source == a.ip && event.Release && event.Status == 200 &&
					event.Path == "/"+g2Data+"/instances/"+g2Host+"/lock.json" &&
					!event.AcceptedAt.IsZero() && float64(event.AcceptedAt.UnixMilli()) <= deletedAt*1000+1 {
					ordered = true
					t.Logf("withdrawal order: release accepted %s, registry delete %.3f", event.AcceptedAt, deletedAt)
				}
			}
			if !ordered {
				t.Fatal("registry deletion preceded acknowledged release")
			}
			state := a.state()
			g2Stopped(t, state, g2Host)
			return true
		})
		g2Must(t, g2ZeroAcquire(storage.snapshot()[boundary:], a.ip, g2Host))
		t.Logf("CASE withdrawal/%s PASS", fault)
	}
	t.Log("PASS TestRootG2PoolIngress")
}

func g2PeerEvidence(t *testing.T, storage *g2Storage, ref string, low, advertise bool) {
	t.Helper()
	key := "control/edges/" + ref + ".json"
	storage.holdPeer(key)
	raw, _, err := storage.deploy.Get(t.Context(), key)
	g2Must(t, err)
	var doc map[string]json.RawMessage
	g2Must(t, json.Unmarshal(raw, &doc))
	if low {
		doc["headroom"] = json.RawMessage(`{"mem_free_mib":1,"mem_total_mib":2048,"disk_free_mib":1,"disk_total_mib":30000,"awake":0}`)
	}
	if advertise {
		doc["hosts"] = g2JSON(t, map[string]any{g2Host: map[string]any{"role": "home", "account": g2Account, "app": g2App, "platform": true}})
	}
	// Controller fixture writes use the direct MinIO client, bypassing the
	// publication fault, and never edit served_pools.
	target := &release.S3Store{Client: storage.direct, Bucket: g2Deploy}
	g2Put(t, target, key, g2JSON(t, doc))
	time.Sleep(35 * time.Second)
}

func TestG2PoolEvidenceHelpers(t *testing.T) {
	valid := g2S3Event{Source: "10.0.0.1", Method: "PUT", Path: "/" + g2Data + "/instances/" + g2Host + "/lock.json", Release: true}
	if err := g2ZeroAcquire([]g2S3Event{valid}, "10.0.0.1", g2Host); err != nil {
		t.Fatal(err)
	}
	for _, status := range []int{200, 412, 503} {
		bad := valid
		bad.Release = false
		bad.Status = status
		if err := g2ZeroAcquire([]g2S3Event{bad}, "10.0.0.1", g2Host); err == nil {
			t.Fatal("missed attempted acquisition", status)
		}
	}
	other := valid
	other.Release = false
	other.Source = "10.0.0.2"
	if err := g2ZeroAcquire([]g2S3Event{other}, "10.0.0.1", g2Host); err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(g2JSON(t, g2Response{Status: 200}), g2JSON(t, g2Response{Status: 503})) {
		t.Fatal("evidence collapses status")
	}
}

type g2RoundTripFunc func(*http.Request) (*http.Response, error)

func (f g2RoundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestG2PoolRestartReadiness(t *testing.T) {
	calls := 0
	client := &http.Client{Transport: g2RoundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		if calls > 3 {
			t.Fatal("retried after expected outcome")
		}
		if deadline, ok := req.Context().Deadline(); !ok || time.Until(deadline) > 60*time.Second {
			t.Fatal("request has no bounded readiness deadline")
		}
		status := 503
		body := "This instance cannot wake right now. Please try again shortly.\n"
		if calls == 3 {
			status = 200
			body = `{"ref":"peer-B","pid":42,"cgroup":"/carlos-instance-test"}`
		}
		return &http.Response{StatusCode: status, Header: http.Header{"Retry-After": {"10"}, "X-Carlos-Holder": {"none"}}, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
	})}
	checks := 0
	delivery := g2Served(t, client, "restart-readiness", g2Host, "peer-B", func() {
		checks++
		if calls != checks {
			t.Fatalf("interim evidence not checked before next request: calls=%d checks=%d", calls, checks)
		}
	})
	if checks != 2 {
		t.Fatalf("interim evidence checks=%d, want 2", checks)
	}
	if calls != 3 || delivery.Ref != "peer-B" {
		t.Fatalf("requests=%d delivery=%+v", calls, delivery)
	}
}

func TestG2PoolReadinessRejectsUnexpectedResponses(t *testing.T) {
	c1 := func() g2Response {
		return g2Response{Status: 503, Headers: http.Header{"Retry-After": {"10"}, "X-Carlos-Holder": {"none"}}, Body: []byte(g2C1Body)}
	}
	for _, tc := range []struct {
		name string
		edit func(*g2Response)
	}{
		{"transport-error", func(r *g2Response) { r.Err = errors.New("connection reset") }},
		{"missing-retry", func(r *g2Response) { r.Headers.Del("Retry-After") }},
		{"wrong-retry", func(r *g2Response) { r.Headers.Set("Retry-After", "1") }},
		{"duplicate-retry", func(r *g2Response) { r.Headers.Add("Retry-After", "10") }},
		{"missing-holder", func(r *g2Response) { r.Headers.Del("X-Carlos-Holder") }},
		{"wrong-holder", func(r *g2Response) { r.Headers.Set("X-Carlos-Holder", "peer-B") }},
		{"duplicate-holder", func(r *g2Response) { r.Headers.Add("X-Carlos-Holder", "none") }},
		{"wrong-body", func(r *g2Response) { r.Body = []byte("another 503\n") }},
		{"body-without-newline", func(r *g2Response) { r.Body = []byte(strings.TrimSuffix(g2C1Body, "\n")) }},
		{"local-writer", func(r *g2Response) {
			r.Status, r.Body = 200, []byte(`{"ref":"local-A","pid":42,"cgroup":"/carlos-instance-test"}`)
		}},
		{"invalid-delivery", func(r *g2Response) { r.Status, r.Body = 200, []byte("invalid JSON") }},
		{"missing-pid", func(r *g2Response) {
			r.Status, r.Body = 200, []byte(`{"ref":"peer-B","pid":0,"cgroup":"/carlos-instance-test"}`)
		}},
		{"missing-cgroup", func(r *g2Response) {
			r.Status, r.Body = 200, []byte(`{"ref":"peer-B","pid":42,"cgroup":"/wrong"}`)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bad := c1()
			tc.edit(&bad)
			for _, wantRefusal := range []bool{false, true} {
				calls, checks, pauses := 0, 0, 0
				err := g2PollOutcome(t.Context(), func(context.Context) g2Response {
					calls++
					if calls > 1 {
						t.Fatal("retried an unexpected response")
					}
					return bad
				}, func(r g2Response) error {
					if wantRefusal {
						return g2C1(r)
					}
					_, err := g2ServedDelivery(r, "peer-B")
					return err
				}, func() error { checks++; return nil }, func(context.Context) error { pauses++; return nil })
				if err == nil || calls != 1 || checks != 0 || pauses != 0 {
					t.Fatalf("refusal=%t calls=%d checks=%d pauses=%d err=%v", wantRefusal, calls, checks, pauses, err)
				}
			}
		})
	}
	for _, status := range []int{0, 201, 204, 301, 302, 400, 401, 403, 404, 429, 500, 502, 504} {
		t.Run(fmt.Sprintf("status-%d", status), func(t *testing.T) {
			bad := c1()
			bad.Status = status
			err := g2PollOutcome(t.Context(), func(context.Context) g2Response { return bad }, g2C1,
				func() error { t.Fatal("unexpected status accepted as interim"); return nil },
				func(context.Context) error { t.Fatal("unexpected status retried"); return nil })
			if err == nil {
				t.Fatal("accepted unexpected status")
			}
		})
	}
}

func TestG2PoolReadinessEvidenceAndDeadline(t *testing.T) {
	c1 := g2Response{Status: 503, Headers: http.Header{"Retry-After": {"10"}, "X-Carlos-Holder": {"none"}}, Body: []byte(g2C1Body)}
	served := func(r g2Response) error { _, err := g2ServedDelivery(r, "peer-B"); return err }
	t.Run("evidence-fails-before-retry", func(t *testing.T) {
		violation := errors.New("local PID, cgroup or lock violation")
		calls := 0
		err := g2PollOutcome(t.Context(), func(context.Context) g2Response { calls++; return c1 }, served,
			func() error { return violation },
			func(context.Context) error { t.Fatal("waited after evidence failure"); return nil })
		if !errors.Is(err, violation) || calls != 1 {
			t.Fatalf("calls=%d err=%v", calls, err)
		}
	})
	t.Run("bounded-refusals", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
		defer cancel()
		calls, checks := 0, 0
		err := g2PollOutcome(ctx, func(got context.Context) g2Response {
			if got != ctx {
				t.Fatal("request lost overall deadline")
			}
			calls++
			return c1
		}, served, func() error { checks++; return nil }, func(ctx context.Context) error {
			<-ctx.Done()
			return ctx.Err()
		})
		if !errors.Is(err, context.DeadlineExceeded) || calls != 1 || checks != 1 {
			t.Fatalf("calls=%d checks=%d err=%v", calls, checks, err)
		}
	})
	t.Run("refusal-is-final", func(t *testing.T) {
		err := g2PollOutcome(t.Context(), func(context.Context) g2Response { return c1 }, g2C1,
			func() error { t.Fatal("final refusal classified as interim"); return nil },
			func(context.Context) error { t.Fatal("final refusal retried"); return nil })
		if err != nil {
			t.Fatal(err)
		}
	})
	t.Run("late-success-rejected", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
		defer cancel()
		err := g2PollOutcome(ctx, func(context.Context) g2Response {
			<-ctx.Done()
			return g2Response{Status: 200, Body: []byte(`{"ref":"peer-B","pid":42,"cgroup":"/carlos-instance-test"}`)}
		}, served, func() error { t.Fatal("late success is not interim"); return nil },
			func(context.Context) error { t.Fatal("late success retried"); return nil })
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal(err)
		}
	})
}

func TestG2PoolAbsentFixture(t *testing.T) {
	records := g2PoolRecords()
	if len(records) != 3 || records[0].Host != g2Host {
		t.Fatalf("need the ordinary host and two fresh hosts: %+v", records)
	}
	seen := map[string]bool{}
	for _, rec := range records {
		if seen[rec.Host] || rec.Pool != "ha" || !rec.HA || rec.Region != "ie" {
			t.Fatalf("fresh host is reused or outside the HA pool: %+v", rec)
		}
		seen[rec.Host] = true
	}
	for _, host := range []string{g2AbsentOldHost, g2AbsentRowHost} {
		if !seen[host] {
			t.Fatalf("unseeded absent host %s", host)
		}
	}
	cert, _, _ := g2Certificates(t)
	block, _ := pem.Decode([]byte(cert))
	if block == nil {
		t.Fatal("missing fixture certificate")
	}
	leaf, err := x509.ParseCertificate(block.Bytes)
	g2Must(t, err)
	for host := range seen {
		g2Must(t, leaf.VerifyHostname(host))
	}
	store := release.NewDirStore(t.TempDir())
	host := records[1].Host
	g2Must(t, g2AbsentPrefix(t.Context(), store, host, false))
	if err := g2AbsentPrefix(t.Context(), store, host, true); err == nil {
		t.Fatal("empty prefix accepted as leftover-data fixture")
	}
	_, err = store.Put(t.Context(), "instances/"+host+"/db/generation/replica.ltx", []byte("replica"), "")
	g2Must(t, err)
	if err := g2AbsentPrefix(t.Context(), store, host, false); err == nil {
		t.Fatal("replica data accepted as never-woken fixture")
	}
	g2Must(t, g2AbsentPrefix(t.Context(), store, host, true))
	_, err = store.Put(t.Context(), "instances/"+host+"/lock.json", []byte("lock"), "")
	g2Must(t, err)
	for _, leftover := range []bool{false, true} {
		if err := g2AbsentPrefix(t.Context(), store, host, leftover); err == nil {
			t.Fatal("existing lock accepted as absent fixture")
		}
	}
}

func g2WaitPoolWithdrawal(t *testing.T, fn func() bool) {
	t.Helper()
	complete := false
	defer func() {
		if complete {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		out, err := exec.CommandContext(ctx, "journalctl", "-u", "carlos-edge.service", "--no-pager", "--all", "-n", "80", "--grep=ha_pool_withdrawal_|ha_pool_withdrawn").CombinedOutput()
		t.Logf("A withdrawal and proof-worker journal (last 80 matching lines): error=%v\n%s", err, out)
	}()
	g2Wait(t, "withdrawal stop-release-remove ordering", 100*time.Second, fn)
	complete = true
}
