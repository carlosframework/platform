//go:build linux && rootrunner

package host

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/hostfiles"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// Only EC2's response is substituted. Confirmer still validates the account,
// region, instance ID, state and cache before AcquireHA can use the proof.
type coldRootEC2 struct{ dir string }

func (f coldRootEC2) DescribeInstances(_ context.Context, in *ec2.DescribeInstancesInput, _ ...func(*ec2.Options)) (*ec2.DescribeInstancesOutput, error) {
	count, err := os.OpenFile(filepath.Join(f.dir, "ec2-describes"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0666)
	if err != nil {
		return nil, err
	}
	_, err = count.WriteString(in.InstanceIds[0] + "\n")
	count.Close()
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(filepath.Join(f.dir, "ec2-state"))
	if os.IsNotExist(err) {
		raw = []byte("running")
	} else if err != nil {
		return nil, err
	}
	if strings.TrimSpace(string(raw)) == "error" {
		return nil, fmt.Errorf("fixture describe unavailable")
	}
	return &ec2.DescribeInstancesOutput{Reservations: []types.Reservation{{OwnerId: aws.String("111122223333"), Instances: []types.Instance{{InstanceId: aws.String(in.InstanceIds[0]), State: &types.InstanceState{Name: types.InstanceStateName(strings.TrimSpace(string(raw)))}}}}}}, nil
}

//go:linkname coldRootHomeRefreshKeys github.com/carlosframework/platform/internal/edge.(*homeMap).refreshKeys
func coldRootHomeRefreshKeys(unsafe.Pointer, context.Context) error

//go:linkname coldRootDial github.com/carlosframework/platform/internal/edge.forwardDial
var coldRootDial func(context.Context, string, string) (net.Conn, error)

func coldRootIP(ref string) string {
	if ref == "leo" {
		return "127.0.0.1"
	}
	return "127.0.0.2"
}
func coldRootIdentity(ref string, free int64) edgesFile {
	return edgesFile{Box: ref, Region: "eu-west-1", Placement: "ie", DataBucket: "data", SecretsKeyFP: "shared", HibernationConfigured: true, Capabilities: []string{capRegionHA1}, Headroom: &edgeHeadroom{MemFreeMiB: free, MemTotalMiB: 1000, DiskFreeMiB: 500, DiskTotalMiB: 1000}}
}
func coldRootPrepareView(t *testing.T, store release.Store, mode string) {
	for _, ref := range []string{"leo", "sophie"} {
		raw, etag, err := store.Get(t.Context(), edgesFileKey(ref))
		lifecycleCheck(t, "published view", err)
		var view map[string]json.RawMessage
		lifecycleCheck(t, "decode view", json.Unmarshal(raw, &view))
		switch mode {
		case "production":
			var hr edgeHeadroom
			lifecycleCheck(t, "headroom", json.Unmarshal(view["headroom"], &hr))
			hr.MemFreeMiB /= 10
			view["headroom"], _ = json.Marshal(hr)
		case "switch-off":
			view["capabilities"] = json.RawMessage(`[]`)
		case "new-host":
			view["hosts"] = json.RawMessage(`[]`)
		case "stale-own":
			if ref == "sophie" {
				view["generation"], _ = json.Marshal(time.Now().Add(-16 * time.Minute).UTC().Format(time.RFC3339))
			}
		case "competing":
			// Leo's immutable fold chooses sophie; sophie's independent fold below
			// chooses leo. Both receivers must still race the same conditional lock.
			if ref == "leo" {
				var hr edgeHeadroom
				lifecycleCheck(t, "headroom", json.Unmarshal(view["headroom"], &hr))
				hr.MemFreeMiB = 200
				view["headroom"], _ = json.Marshal(hr)
			}
		case "no-key":
		}
		raw, err = json.Marshal(view)
		lifecycleCheck(t, "encode view", err)
		_, err = store.Put(t.Context(), edgesFileKey(ref), raw, etag)
		lifecycleCheck(t, "scenario publication", err)
	}
	if mode == "no-key" {
		lifecycleCheck(t, "remove mirrored key", store.Delete(t.Context(), "control/edge-mesh-key"))
	}
}
func coldRootDivergentView(t *testing.T, root string) string {
	dst := filepath.Join(root, "view")
	src := lifecycleHome + "/deployment"
	lifecycleCheck(t, "independent fold", filepath.Walk(src, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(target, 0755)
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(target, raw, 0644)
	}))
	ds := release.NewDirStore(dst)
	raw, etag, err := ds.Get(t.Context(), edgesFileKey("leo"))
	lifecycleCheck(t, "divergent file", err)
	var view edgesFile
	lifecycleCheck(t, "divergent decode", json.Unmarshal(raw, &view))
	view.Headroom.MemFreeMiB = 900
	raw, err = json.Marshal(view)
	lifecycleCheck(t, "divergent encode", err)
	_, err = ds.Put(t.Context(), edgesFileKey("leo"), raw, etag)
	lifecycleCheck(t, "divergent put", err)
	return dst
}
func (f *coldRootHarness) request(ref, host string) (int, string, http.Header) {
	f.t.Helper()
	client := f.client
	if ref == "leo" {
		client = coldRootClient(f.t, "127.0.0.1:443")
		defer client.CloseIdleConnections()
	}
	req, err := http.NewRequest("GET", "https://"+host+"/", nil)
	lifecycleCheck(f.t, "request", err)
	coldRootAuthorize(f.t, req)
	response, err := client.Do(req)
	lifecycleCheck(f.t, "request "+ref, err)
	defer response.Body.Close()
	raw, err := io.ReadAll(response.Body)
	lifecycleCheck(f.t, "response", err)
	return response.StatusCode, string(raw), response.Header
}
func (f *coldRootHarness) served(ref string) {
	f.t.Helper()
	code, body, _ := f.request(ref, lifecycleHost)
	if code != 200 || body != "lifecycle tenant" {
		f.t.Fatalf("%s: %d %q", ref, code, body)
	}
}
func (f *coldRootHarness) refused(ref string) {
	f.t.Helper()
	code, body, h := f.request(ref, lifecycleHost)
	if code != 503 || h.Get("Retry-After") == "" {
		f.t.Fatalf("%s: expected retryable refusal, got %d %q %v", ref, code, body, h)
	}
}
func (f *coldRootHarness) owner() string {
	f.t.Helper()
	v, err := lease.ReadLock(f.t.Context(), "data", "instances/"+lifecycleHost, "eu-west-1")
	lifecycleCheck(f.t, "owner read", err)
	o, ok := hafresh.ParseOwner(v.Lock.Owner)
	if !ok || !o.HA {
		f.t.Fatalf("not an HA writer: %+v", v)
	}
	return o.Ref
}
func (f *coldRootHarness) admin(ref, path string) {
	f.t.Helper()
	dir := "/data"
	if ref == "sophie" {
		dir = f.ingress
	}
	raw, err := os.ReadFile(filepath.Join(dir, "cold-root-admin"))
	lifecycleCheck(f.t, "admin address", err)
	client := &http.Client{Timeout: 40 * time.Second}
	defer client.CloseIdleConnections()
	response, err := client.Get(string(raw) + path)
	lifecycleCheck(f.t, "admin "+path, err)
	defer response.Body.Close()
	if response.StatusCode != 204 {
		body, _ := io.ReadAll(response.Body)
		f.t.Fatalf("admin %s: %d %s", path, response.StatusCode, body)
	}
}
func coldRootAssertAccounting(t *testing.T, selected, ingress coldRootStats) {
	t.Helper()
	selectedChecks, ingressChecks := int64(0), int64(0)
	for _, g := range selected.Meter.Guard {
		selectedChecks += g.Checked
	}
	for _, g := range ingress.Meter.Guard {
		ingressChecks += g.Checked
	}
	if row := selected.Meter.Rows[lifecycleHost]; row.Requests != 1 || row.HopRequests != 1 || ingress.Meter.Rows[lifecycleHost].Requests != 0 || selectedChecks != 1 || ingressChecks != 0 || selected.Analytics != 1 || ingress.Analytics != 0 {
		t.Fatalf("accounting selected=%+v ingress=%+v", selected, ingress)
	}
}

func coldRootProductionWiring(t *testing.T) {
	f := newColdRootHarness(t, "production")
	f.served("sophie")
	if got := f.sophieS3.values(); got != [4]int64{1, 0, 0, 0} {
		t.Fatalf("ingress placement S3: %v", got)
	}
	if got := f.leoS3.values(); got != [4]int64{1, 1, 1, 0} {
		t.Fatalf("selected absent acquire S3: %v", got)
	}
	selected, ingress := coldRootReadStats(t, "/data"), coldRootReadStats(t, f.ingress)
	if !selected.Owned || ingress.Owned || selected.Apps["bab/lifecycle"] != 1 {
		t.Fatalf("writer/arming selected=%+v ingress=%+v", selected, ingress)
	}
	coldRootAssertAccounting(t, selected, ingress)
	deadline := time.Now().Add(5 * time.Second)
	for len(ingress.Pages) == 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
		ingress = coldRootReadStats(t, f.ingress)
	}
	want := coldRootPage{"warning", "Region eu-west-1 needs more capacity", "Region eu-west-1 is short on spare capacity. Instance " + lifecycleHost + " is waking on leo. Add capacity to the region."}
	if len(ingress.Pages) != 1 || ingress.Pages[0] != want {
		t.Fatalf("capacity page: %+v, want %+v", ingress.Pages, want)
	}
	f.admin("leo", "/publish")
	raw, _, err := f.store.Get(t.Context(), edgesFileKey("leo"))
	lifecycleCheck(t, "owned Apps publication", err)
	var published edgesFile
	lifecycleCheck(t, "Apps decode", json.Unmarshal(raw, &published))
	if published.Headroom == nil || published.Headroom.Apps["bab/lifecycle"] != 1 {
		t.Fatalf("published Apps: %s", raw)
	}
	if f.owner() != "leo" {
		t.Fatal("non-choice ingress acquired")
	}
	beforeA, beforeB := f.leoS3.values(), f.sophieS3.values()
	f.served("sophie")
	f.served("leo")
	if f.leoS3.values() != beforeA || f.sophieS3.values() != beforeB {
		t.Fatal("awake or positive-holder request added lease calls")
	}
}
func coldRootCompetingViews(t *testing.T) {
	f := newColdRootHarness(t, "competing")
	journal := filepath.Join(provision.InstanceDir("/data", lifecycleHost), "cold-starts")
	uid, gid := generationRunnerRegistryUser(t)
	lifecycleCheck(t, "journal directory", os.MkdirAll(filepath.Dir(journal), 0755))
	lifecycleCheck(t, "journal directory owner", os.Chown(filepath.Dir(journal), uid, gid))
	lifecycleCheck(t, "start journal", os.WriteFile(journal, nil, 0600))
	lifecycleCheck(t, "start journal owner", os.Chown(journal, uid, gid))
	start := make(chan struct{})
	var wg sync.WaitGroup
	codes := make(chan int, 2)
	for _, ref := range []string{"leo", "sophie"} {
		wg.Add(1)
		go func(ref string) {
			defer wg.Done()
			<-start
			code, _, h := f.request(ref, lifecycleHost)
			if code != 200 && (code != 503 || h.Get("Retry-After") == "") {
				t.Errorf("loser %d %v", code, h)
			}
			codes <- code
		}(ref)
	}
	close(start)
	wg.Wait()
	close(codes)
	wins, losses := 0, 0
	for code := range codes {
		if code == 200 {
			wins++
		} else if code == 503 {
			losses++
		}
	}
	if wins != 1 || losses != 1 {
		t.Fatalf("competing choices: successes=%d retryable=%d", wins, losses)
	}
	a, b := coldRootReadStats(t, "/data"), coldRootReadStats(t, f.ingress)
	if a.Dials != 1 || b.Dials != 1 {
		t.Fatalf("receiver forwarded onward: dials=%d/%d", a.Dials, b.Dials)
	}
	starts, err := os.ReadFile(filepath.Join(provision.InstanceDir("/data", lifecycleHost), "cold-starts"))
	lifecycleCheck(t, "actual starts", err)
	if string(starts) != "start\n" {
		t.Fatalf("conditional race launched more than once: %q", starts)
	}
	if a.Owned == b.Owned {
		t.Fatalf("expected one started owner: %+v %+v", a, b)
	}
	for _, s := range []coldRootStats{a, b} {
		for _, row := range s.Meter.Rows {
			if row.HopRequests > row.Requests || row.HopRequests > 1 {
				t.Fatalf("onward hop/accounting: %+v", s)
			}
		}
	}
}
func coldRootSwitchOff(t *testing.T) {
	f := newColdRootHarness(t, "switch-off")
	f.served("leo")
	if f.owner() != "leo" {
		t.Fatal("switch-off did not use local HA acquire")
	}
	f.served("sophie")
	if coldRootReadStats(t, f.ingress).Owned {
		t.Fatal("switch-off stopped following the true holder")
	}
}
func coldRootNewHost(t *testing.T) {
	for _, mode := range []string{"new-host", "stale-own"} {
		t.Run(mode, func(t *testing.T) {
			f := newColdRootHarness(t, mode)
			f.served("sophie")
			if f.owner() != "sophie" {
				t.Fatal("missing/stale placement forced peer instead of Base")
			}
		})
	}
}
func (f *coldRootHarness) crashLeo() {
	out, err := f.ctl("kill", "--kill-whom=main", "--signal=KILL", "carlos-edge.service")
	lifecycleCheck(f.t, "crash: "+out, err)
	out, err = f.ctl("stop", "carlos-edge.service")
	lifecycleCheck(f.t, "stop-and-prove: "+out, err)
	if state, _ := f.ctl("show", instancectl.UnitName(instancectl.RoleRun, lifecycleHost), "-p", "ActiveState", "--value"); strings.TrimSpace(state) == "active" {
		f.t.Fatal("writer survived stop-and-prove")
	}
	v, err := lease.ReadLock(f.t.Context(), "data", "instances/"+lifecycleHost, "eu-west-1")
	lifecycleCheck(f.t, "crash lock", err)
	if v.Lock.Release != nil {
		f.t.Fatal("crash fabricated marker")
	}
}
func (f *coldRootHarness) expireOwner() {
	v, err := lease.ReadLock(f.t.Context(), "data", "instances/"+lifecycleHost, "eu-west-1")
	lifecycleCheck(f.t, "expired fixture", err)
	v.Lock.ExpiresAt = time.Now().Add(-time.Minute)
	raw, err := json.Marshal(v.Lock)
	lifecycleCheck(f.t, "expired encode", err)
	f.model.Put("data", "instances/"+lifecycleHost+"/lock.json", raw)
}
func coldRootExpiredOwner(t *testing.T) {
	t.Run("expiry-equality", testColdPlacementExpiryEquality)
	t.Run("pre-expiry", func(t *testing.T) {
		f := newColdRootHarness(t, "normal")
		f.served("sophie")
		f.crashLeo()
		f.restartLeo()
		f.refused("leo")
		f.refused("sophie")
	})
	t.Run("two-ingresses", func(t *testing.T) {
		for _, ingress := range []string{"leo", "sophie"} {
			t.Run(ingress, func(t *testing.T) {
				f := newColdRootHarness(t, "normal")
				f.served("sophie")
				f.crashLeo()
				f.expireOwner()
				// Sophie has more published memory, but neither ingress may place around
				// a living expired owner. Restart's production sweep supplies the proof.
				raw, etag, err := f.store.Get(t.Context(), edgesFileKey("sophie"))
				lifecycleCheck(t, "roomier peer", err)
				var view edgesFile
				lifecycleCheck(t, "peer", json.Unmarshal(raw, &view))
				view.Headroom.MemFreeMiB = 950
				raw, _ = json.Marshal(view)
				_, err = f.store.Put(t.Context(), edgesFileKey("sophie"), raw, etag)
				lifecycleCheck(t, "peer publish", err)
				out, err := f.ctl("reset-failed", "carlos-edge.service")
				lifecycleCheck(t, out, err)
				out, err = f.ctl("start", "carlos-edge.service")
				lifecycleCheck(t, out, err)
				f.waitLeo()
				f.restartSophie()
				f.served(ingress)
				f.served("leo")
				f.served("sophie")
				if f.owner() != "leo" || coldRootReadStats(t, f.ingress).Owned {
					t.Fatal("placement displaced living expired owner")
				}
			})
		}
	})
	t.Run("missing-proof", func(t *testing.T) {
		f := newColdRootHarness(t, "missing-proof")
		f.served("sophie")
		f.crashLeo()
		f.expireOwner()
		out, err := f.ctl("reset-failed", "carlos-edge.service")
		lifecycleCheck(t, out, err)
		out, err = f.ctl("start", "carlos-edge.service")
		lifecycleCheck(t, out, err)
		f.waitLeo()
		f.refused("leo")
		f.refused("sophie")
		if coldRootReadStats(t, f.ingress).Owned {
			t.Fatal("missing emptiness proof permitted peer start")
		}
	})
	t.Run("terminated-after-failed-recovery", func(t *testing.T) {
		f := newColdRootHarness(t, "normal")
		f.served("sophie")
		f.crashLeo()
		f.expireOwner()
		// Reset sophie's positive holder cache with a new process after the crash.
		f.keepControlHost()
		f.restartSophie()
		f.refused("sophie")
		lifecycleCheck(t, "termination evidence", os.WriteFile(filepath.Join(lifecycleHome, "ec2-state"), []byte("terminated"), 0644))
		// No describe has run on the failed Recovery dial. The next Base request
		// must obtain real confirmation from the low-level EC2 response now.
		f.served("sophie")
		if f.owner() != "sophie" {
			t.Fatal("confirmed termination stranded behind fresh owner file")
		}
		describes, err := os.ReadFile(filepath.Join(lifecycleHome, "ec2-describes"))
		lifecycleCheck(t, "describe budget", err)
		if string(describes) != "i-leo\n" {
			t.Fatalf("describe attempts: %q", describes)
		}
	})
}
func coldRootDeadChoice(t *testing.T) {
	for _, marker := range []bool{false, true} {
		t.Run(fmt.Sprint(marker), func(t *testing.T) {
			f := newColdRootHarness(t, "normal")
			if marker {
				raw, err := hafresh.MarkerBody(1, hafresh.Marker{V: 1, Box: "leo", IID: "i-leo", Clean: true})
				lifecycleCheck(t, "marker", err)
				f.model.Put("data", "instances/"+lifecycleHost+"/lock.json", raw)
			}
			out, err := f.ctl("stop", "carlos-edge.service")
			lifecycleCheck(t, out, err)
			f.keepControlHost()
			f.refused("sophie")
			if coldRootReadStats(t, f.ingress).Owned {
				t.Fatal("failed choice fell back within same request")
			}
			started := time.Now()
			f.servedHost("sophie", lifecycleSibling)
			f.served("sophie")
			if stats := coldRootReadStats(t, f.ingress); stats.Dials != 1 {
				t.Fatalf("dead target redial: %d", stats.Dials)
			}
			if time.Since(started) >= 10*time.Second || f.owner() != "sophie" {
				t.Fatal("suspect choice did not recover within ten seconds")
			}
		})
	}
}
func coldRootUnusableChoice(t *testing.T) {
	t.Run("no-mirrored-key", func(t *testing.T) {
		f := newColdRootHarness(t, "no-key")
		f.served("sophie")
		if f.owner() != "sophie" {
			t.Fatal("no-key projection attempted a peer")
		}
		if stats := coldRootReadStats(t, f.ingress); stats.Dials != 0 {
			t.Fatalf("keyless peer dial: %d", stats.Dials)
		}
	})
	for _, mode := range []string{"none", "headerless", "hang", "out-of-view", "key-lost"} {
		t.Run(mode, func(t *testing.T) { coldRootFaultWake(t, mode) })
	}
}
func coldRootSealedWake(t *testing.T) {
	f := newColdRootHarness(t, "normal")
	f.served("sophie")
	root := provision.InstanceDir("/data", lifecycleHost)
	// The tenant-owned trio is changed through the real files publisher, then
	// stopped through Service.Shutdown and root's stop-and-prove.
	lifecycleCheck(t, "tenant files directory", os.MkdirAll(filepath.Join(root, lifecycleHost), 0700))
	lifecycleCheck(t, "tenant key", os.WriteFile(filepath.Join(root, lifecycleHost, "instance.key"), []byte("original-instance-key"), 0600))
	lifecycleCheck(t, "tenant token", os.WriteFile(filepath.Join(root, lifecycleHost, "report.token"), []byte("original-report-token"), 0600))
	uid, gid := generationRunnerRegistryUser(t)
	lifecycleCheck(t, "tenant trio ownership", filepath.Walk(filepath.Join(root, lifecycleHost), func(p string, _ os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		return os.Chown(p, uid, gid)
	}))
	f.waitReplica()
	f.admin("leo", "/shutdown")
	v, err := lease.ReadLock(t.Context(), "data", "instances/"+lifecycleHost, "eu-west-1")
	lifecycleCheck(t, "clean marker", err)
	if v.Lock.Release == nil || !v.Lock.Release.Clean {
		t.Fatalf("not a real clean release: %+v", v)
	}
	before := coldRootSecrets(t, root)
	beforeDB, err := os.Stat(provision.NestedDBPath("/data", lifecycleHost))
	lifecycleCheck(t, "kept DB inode", err)
	// Restart leo to serve again; the eligible releaser must retain its local
	// DB and secrets, even though the request enters on sophie.
	f.restartLeo()
	f.restartSophie()
	f.served("sophie")
	if f.owner() != "leo" {
		t.Fatal("eligible clean releaser not preferred")
	}
	if got := coldRootSecrets(t, root); !bytes.Equal(before, got) {
		t.Fatal("kept wake changed sealed secrets")
	}
	keptDB, err := os.Stat(provision.NestedDBPath("/data", lifecycleHost))
	lifecycleCheck(t, "kept inode", err)
	if !os.SameFile(beforeDB, keptDB) {
		t.Fatal("eligible releaser restored instead of keeping local DB")
	}
	f.admin("leo", "/shutdown")
	f.restartSophie()
	// Make releaser ineligible before the new fold. No running tenant remains.
	raw, etag, err := f.store.Get(t.Context(), edgesFileKey("leo"))
	lifecycleCheck(t, "releaser file", err)
	var view edgesFile
	lifecycleCheck(t, "releaser decode", json.Unmarshal(raw, &view))
	view.Headroom.MemFreeMiB = 1
	raw, _ = json.Marshal(view)
	_, err = f.store.Put(t.Context(), edgesFileKey("leo"), raw, etag)
	lifecycleCheck(t, "ineligible releaser", err)
	f.restartSophie()
	f.served("sophie")
	if f.owner() != "sophie" {
		t.Fatal("ineligible releaser retained affinity")
	}
	if got := coldRootSecrets(t, root); !bytes.Equal(before, got) {
		t.Fatal("restore reminted key/token/env")
	}
	restoredDB, err := os.Stat(provision.NestedDBPath("/data", lifecycleHost))
	lifecycleCheck(t, "restored DB inode", err)
	if os.SameFile(keptDB, restoredDB) {
		t.Fatal("cross-box wake retained local DB instead of real restore")
	}
	files, err := newProductionFilesStore(t.Context(), "data", "eu-west-1")
	lifecycleCheck(t, "files store", err)
	m, _, err := hostfiles.Load(t.Context(), files, "instances/"+lifecycleHost+"/files/0/")
	lifecycleCheck(t, "sealed manifest", err)
	for _, item := range []string{hostfiles.SealedEnvItem, "instance.key.sealed", "report.token.sealed"} {
		e, ok := m.Platform[item]
		if !ok || e.Sealed == "" {
			t.Fatalf("missing sealed %s: %+v", item, m)
		}
	}
	if e, ok := m.Platform[hostfiles.EnvItem]; ok && !e.Deleted {
		t.Fatalf("raw env published: %+v", e)
	}
	for _, item := range []string{"instance.key", "report.token"} {
		if e, ok := m.Entries[item]; ok && !e.Deleted {
			t.Fatalf("raw secret published %s: %+v", item, e)
		}
	}
	// Force a changed env publish after restore. The existing minted variables
	// must be retained while stageEscrowReads validates the held sealed baseline.
	env := filepath.Join(root, lifecycleHost+".env")
	raw, err = os.ReadFile(env)
	lifecycleCheck(t, "env", err)
	raw = append(raw, []byte("EXTRA=after-restore\n")...)
	lifecycleCheck(t, "env update", os.WriteFile(env, raw, 0600))
	deadline := time.Now().Add(5 * time.Second)
	sealer, err := hostfiles.NewItemSealer(haEscrowKey(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32))), appconfig.Binding{Account: "bab", App: "lifecycle"}, lifecycleHost)
	lifecycleCheck(t, "original binding", err)
	var restoredEnv []byte
	for time.Now().Before(deadline) {
		m, _, err = hostfiles.Load(t.Context(), files, "instances/"+lifecycleHost+"/files/0/")
		lifecycleCheck(t, "escrow publication", err)
		restoredEnv, err = hostfiles.ReadSealed(t.Context(), files, "instances/"+lifecycleHost+"/files/0/", m, hostfiles.SealedEnvItem, nil, sealer)
		lifecycleCheck(t, "open sealed env", err)
		if bytes.Contains(restoredEnv, []byte("EXTRA=after-restore")) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !bytes.Equal(restoredEnv, raw) {
		t.Fatal("stageEscrowReads did not retain original minted variables while publishing edited env")
	}
	versions, err := f.model.ListVersions(t.Context(), "data", "instances/"+lifecycleHost+"/files/0/")
	lifecycleCheck(t, "raw secret audit", err)
	for _, v := range versions {
		if v.DeleteMarker {
			continue
		}
		body, err := f.model.GetVersion(t.Context(), "data", v.Key, v.VersionID)
		lifecycleCheck(t, "published object", err)
		if bytes.Contains(body, []byte("original-instance-key")) || bytes.Contains(body, []byte("original-report-token")) {
			t.Fatalf("raw trio uploaded at %s", v.Key)
		}
	}
	f.served("sophie")
}
func coldRootSecrets(t *testing.T, root string) []byte {
	var out []byte
	for _, rel := range []string{lifecycleHost + ".env", lifecycleHost + "/instance.key", lifecycleHost + "/report.token"} {
		raw, err := os.ReadFile(filepath.Join(root, rel))
		lifecycleCheck(t, "secret "+rel, err)
		out = append(out, raw...)
		out = append(out, 0)
	}
	return out
}

func coldRootClient(t *testing.T, addr string) *http.Client {
	raw, err := os.ReadFile(lifecycleHome + "/root-ca.pem")
	lifecycleCheck(t, "client CA", err)
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(raw) {
		t.Fatal("invalid fixture CA")
	}
	return &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}, DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, addr)
	}}, Timeout: 45 * time.Second}
}
func (f *coldRootHarness) waitLeo() {
	f.t.Helper()
	deadline := time.Now().Add(time.Minute)
	for time.Now().Before(deadline) {
		conn, err := net.DialTimeout("tcp", "127.0.0.1:443", time.Second)
		if err == nil {
			conn.Close()
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	out, _ := f.ctl("status", "carlos-edge.service")
	f.t.Fatal("leo did not listen", out)
}
func (f *coldRootHarness) restartLeo() {
	out, err := f.ctl("restart", "carlos-edge.service")
	lifecycleCheck(f.t, "restart leo "+out, err)
	f.waitLeo()
}
func (f *coldRootHarness) restartSophie() {
	f.t.Helper()
	if f.cmd != nil {
		_ = f.cmd.Process.Signal(os.Interrupt)
		timer := time.AfterFunc(15*time.Second, func() { _ = f.cmd.Process.Kill() })
		_ = f.cmd.Wait()
		timer.Stop()
		f.cmd = nil
	}
	// A fresh OS process, with an independent lease identity and cache. The
	// root control sweep is real; callers restart only after stopping writers.
	cmd := exec.Command("/opt/carlos/carlos", "-test.run=^TestColdPlacementRootAgent$", "-test.v", "-test.timeout=15m")
	cmd.Dir = f.ingress
	uid, gid := generationRunnerRegistryUser(f.t)
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid)}, AmbientCaps: []uintptr{unix.CAP_NET_BIND_SERVICE}}
	for name, value := range f.env {
		switch name {
		case "COLD_ROOT_DATA_ENDPOINT":
			value = f.sophieEndpoint
		case "COLD_ROOT_BOX":
			value = "sophie"
		case "COLD_ROOT_HTTPS":
			value = "127.0.0.2:443"
		case "CARLOS_DATA_DIR", "TMPDIR":
			value = f.ingress
		case "COLD_ROOT_NO_PROOF":
			value = ""
		}
		cmd.Env = append(cmd.Env, name+"="+value)
	}
	file, err := os.OpenFile(filepath.Join(f.ingress, "restart.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	lifecycleCheck(f.t, "restart log", err)
	cmd.Stdout, cmd.Stderr = file, file
	lifecycleCheck(f.t, "restart sophie", cmd.Start())
	f.cmd = cmd
	f.t.Cleanup(func() {
		_ = cmd.Process.Signal(os.Interrupt)
		timer := time.AfterFunc(15*time.Second, func() { _ = cmd.Process.Kill() })
		_ = cmd.Wait()
		timer.Stop()
		file.Close()
	})
	deadline := time.Now().Add(time.Minute)
	for time.Now().Before(deadline) {
		conn, err := net.DialTimeout("tcp", "127.0.0.2:443", time.Second)
		if err == nil {
			conn.Close()
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	raw, _ := os.ReadFile(file.Name())
	f.t.Fatalf("sophie did not restart: %s", raw)
}
func (f *coldRootHarness) waitReplica() {
	f.t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		versions, err := f.model.ListVersions(f.t.Context(), "data", "instances/"+lifecycleHost+"/")
		lifecycleCheck(f.t, "replica list", err)
		for _, v := range versions {
			if strings.HasSuffix(v.Key, ".ltx") {
				return
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	f.t.Fatal("real replication did not persist database")
}

// Pause each pair of GET responses after reading the store. This forces both
// front observations, then both receiver observations, to precede either CAS.
func coldRootRaceS3(next http.Handler) http.Handler {
	var n atomic.Int64
	front, acquire := make(chan struct{}), make(chan struct{})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || !strings.HasSuffix(r.URL.Path, "/lock.json") {
			next.ServeHTTP(w, r)
			return
		}
		i := n.Add(1)
		if i > 4 {
			next.ServeHTTP(w, r)
			return
		}
		rec := httptest.NewRecorder()
		next.ServeHTTP(rec, r)
		barrier := front
		if i > 2 {
			barrier = acquire
		}
		if i == 2 || i == 4 {
			close(barrier)
		}
		select {
		case <-barrier:
		case <-r.Context().Done():
			return
		}
		for k, v := range rec.Header() {
			w.Header()[k] = v
		}
		w.WriteHeader(rec.Code)
		_, _ = w.Write(rec.Body.Bytes())
	})
}

// Keep the synchronization outside production. Read the already armed home
// map through its exported Refresh method, without replacing the fold, chooser,
// forwarder or acquire. Reflection is limited to the private atomic handle.
var coldRootKeysOnly atomic.Bool

func coldRootRefresh(t *testing.T, e *edge.Edge) {
	t.Helper()
	if e == nil {
		t.Fatal("edge not ready")
	}
	field := reflect.ValueOf(e).Elem().FieldByName("homes")
	exported := reflect.NewAt(field.Type(), unsafe.Pointer(field.UnsafeAddr()))
	result := exported.MethodByName("Load").Call(nil)[0]
	if result.IsNil() {
		t.Fatal("home map not armed")
	}
	if coldRootKeysOnly.Load() {
		lifecycleCheck(t, "production key refresh", coldRootHomeRefreshKeys(result.UnsafePointer(), t.Context()))
		return
	}
	m, ok := result.Interface().(interface{ Refresh(context.Context) error })
	if !ok {
		t.Fatal("home map cannot refresh")
	}
	lifecycleCheck(t, "production fold refresh", m.Refresh(t.Context()))
}

type coldRootProjectionLog struct {
	out   io.Writer
	once  sync.Once
	after func()
}

func (w *coldRootProjectionLog) Write(p []byte) (int, error) {
	if bytes.Contains(p, []byte("HA placement host=")) && bytes.Contains(p, []byte("ref=leo")) {
		w.once.Do(w.after)
	}
	return w.out.Write(p)
}
func coldRootFaultWake(t *testing.T, mode string) {
	f := newColdRootHarness(t, mode)
	if mode == "out-of-view" || mode == "key-lost" {
		f.refused("sophie")
		if coldRootReadStats(t, f.ingress).Owned {
			t.Fatal("out-of-view fell back in request")
		}
		f.admin("sophie", "/refresh") // fresh unusable peer is again in the real fold.
		f.servedHost("sophie", lifecycleSibling)
		f.served("sophie")
		if f.owner() != "sophie" {
			t.Fatal("out-of-view choice was retried while suspect")
		}
		if stats := coldRootReadStats(t, f.ingress); stats.Dials != 0 {
			t.Fatalf("out-of-view/key-lost peer dial: %d", stats.Dials)
		}
		return
	}
	// Return a wire-level fault on the selected peer's address. Neither Service
	// nor Edge is replaced. The peer publication and its generation remain fresh.
	out, err := f.ctl("stop", "carlos-edge.service")
	lifecycleCheck(t, out, err)
	f.keepControlHost()
	raw, _, err := f.store.Get(t.Context(), "control/certs/"+lifecycleHost)
	lifecycleCheck(t, "fault TLS identity", err)
	cert, err := tls.X509KeyPair(raw, raw)
	lifecycleCheck(t, "fault certificate", err)
	var attempts atomic.Int64
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		switch mode {
		case "none":
			w.Header().Set("X-Carlos-Holder", "none")
			w.WriteHeader(503)
		case "headerless":
			w.WriteHeader(503)
		case "hang":
			<-r.Context().Done()
		}
	}))
	server.Listener.Close()
	server.Listener, err = net.Listen("tcp", "127.0.0.1:443")
	lifecycleCheck(t, "fault listener", err)
	server.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	server.Config.ErrorLog = log.New(io.Discard, "", 0)
	server.StartTLS()
	t.Cleanup(server.Close)
	code, _, h := f.request("sophie", lifecycleHost)
	want := 503
	if mode == "hang" {
		want = 502
	}
	if code != want {
		t.Fatalf("first fault %d, want %d, headers %v", code, want, h)
	}
	if coldRootReadStats(t, f.ingress).Owned {
		t.Fatal("fault fell back within request")
	}
	start := time.Now()
	f.servedHost("sophie", lifecycleSibling)
	f.served("sophie")
	if time.Since(start) >= 10*time.Second {
		t.Fatal("survivor recovery exceeded suspicion window")
	}
	if f.owner() != "sophie" || attempts.Load() != 1 {
		t.Fatalf("unusable target retried: owner=%s attempts=%d", f.owner(), attempts.Load())
	}
}

func (f *coldRootHarness) servedHost(ref, host string) {
	f.t.Helper()
	code, body, _ := f.request(ref, host)
	if code != 200 || body != "lifecycle tenant" {
		f.t.Fatalf("%s %s: %d %q", ref, host, code, body)
	}
}

// The installed instance template binds to carlos-edge.service. On this one
// isolated machine a third, idle logical box keeps that real dependency active
// after leo's listener/process is gone. It starts no tenant and publishes no
// placement evidence. This preserves the production unit rather than replacing
// its BindsTo dependency with a stand-in.
// Like restartSophie, this agent runs a real startup sweep over shared /data.
// Callers must stop existing writers before starting it.
func (f *coldRootHarness) keepControlHost() {
	f.t.Helper()
	dir := "/data/cold-control-host"
	lifecycleCheck(f.t, "control host dir", os.MkdirAll(dir, 0755))
	reg, err := registry.Open(filepath.Join(dir, "registry.db"))
	lifecycleCheck(f.t, "control host registry", err)
	rows, err := f.reg.List()
	lifecycleCheck(f.t, "control host routes", err)
	for _, rt := range rows {
		lifecycleCheck(f.t, "control host route", reg.Upsert(rt))
	}
	reg.Close()
	uid, gid := generationRunnerRegistryUser(f.t)
	lifecycleCheck(f.t, "control host owner", filepath.Walk(dir, func(p string, _ os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		return os.Chown(p, uid, gid)
	}))
	var lines []string
	for name, value := range f.env {
		switch name {
		case "COLD_ROOT_BOX":
			value = "control-host"
		case "COLD_ROOT_HTTPS":
			value = "127.0.0.4:443"
		case "CARLOS_DATA_DIR":
			value = dir
		}
		lines = append(lines, name+"="+value)
	}
	lifecycleCheck(f.t, "control host environment", os.WriteFile("/etc/carlos/host.env", []byte(strings.Join(lines, "\n")+"\n"), 0600))
	out, err := f.ctl("reset-failed", "carlos-edge.service")
	lifecycleCheck(f.t, out, err)
	out, err = f.ctl("start", "carlos-edge.service")
	lifecycleCheck(f.t, "start real control host: "+out, err)
	deadline := time.Now().Add(time.Minute)
	for time.Now().Before(deadline) {
		conn, err := net.DialTimeout("tcp", "127.0.0.4:443", time.Second)
		if err == nil {
			conn.Close()
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	f.t.Fatal("control host did not listen")
}

type coldRootS3Counts struct{ g, p, l, d atomic.Int64 }

func (c *coldRootS3Counts) values() [4]int64 {
	return [4]int64{c.g.Load(), c.p.Load(), c.l.Load(), c.d.Load()}
}
func (c *coldRootS3Counts) handler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/"+lifecycleHost+"/lock.json") {
			switch r.Method {
			case "GET":
				c.g.Add(1)
			case "PUT":
				c.p.Add(1)
			case "DELETE":
				c.d.Add(1)
			}
		}
		if r.Method == "GET" && r.URL.Query().Get("list-type") == "2" && r.URL.Query().Get("max-keys") == "1" && r.URL.Query().Get("prefix") == "instances/"+lifecycleHost+"/" {
			c.l.Add(1)
		}
		next.ServeHTTP(w, r)
	})
}
