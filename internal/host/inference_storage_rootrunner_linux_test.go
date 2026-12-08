//go:build linux && rootrunner

package host

// The inference gateway's storage check on the root runner (platform
// inference plan 3, Task 10). It runs the production pieces end to end on
// a disposable EC2 box: the platform binary staged at /opt/carlos/carlos,
// `carlos bootstrap`, the embedded carlos-inference.service and
// carlos-inference-litestream.service under the real systemd, the box's
// litestream (0.5.15, staged by the run's --pre script), the real
// deployment bucket, and `carlos inference restore confirm` typed as root.
// The vendor is plan 1's fake (internal/inference/vendortest), served on
// loopback inside this process; the key file names it.
//
// Two legs, each run alone on a fresh runner:
//
//   - TestInferenceStorageEC2: the deployment bucket is a scratch bucket
//     the runner's role can write (CARLOS_RR_INFERENCE_BUCKET, region
//     CARLOS_RR_INFERENCE_REGION, default eu-west-1). Credentials come from
//     IMDS only: host.env names no AWS key and /etc/carlos/credentials does
//     not exist. The store has no key prefix (the gateway's keys are fixed:
//     control/inference/, control/inference-ack/, inference/), so the
//     bucket must be one the run may fill and empty.
//   - TestInferenceStorageOffcloud: MinIO on loopback (CARLOS_MINIO_TEST=1
//     and the MINIO_* variables, as hadrain_twobox_minio_linux_test.go;
//     preflight F22). The units reach it through a proxy in this process
//     (CARLOS_S3_ENDPOINT), which step 9b uses to take the store away. The
//     static keys are staged in /etc/carlos/credentials (bootstrap
//     -offcloud repairs it to root:carlos 0640), host.env names it in
//     AWS_SHARED_CREDENTIALS_FILE, and a drop-in denies both units IMDS.
//
// Both legs need CARLOS_RR_CARLOS, the path of a linux/arm64 build of the
// platform binary on the runner (root-runner --extra carlos=<build>).
//
// Each leg asserts, in order, the task brief's steps 1 to 9 (9b off-cloud
// only): the units and their identity; what the gateway's mount namespace
// can reach; a new database pending, its printout and its confirm; the
// gateway's bucket reads and writes; replication; a restore onto a fresh
// directory and the replicator held until the confirm; the same-box
// restores of R13 (7a, the supported path; 7b, a hand restore that keeps
// the sidecar); a bounded stop with a stream open; a settlement committed
// during the drain surviving a restore (R3 P1-1); and, off-cloud, a stop
// whose final write did not reach the replica reporting so.
//
// Polling here is on live systemd units and a live bucket, which have no
// seam to wait on; every wait has a deadline and says what it waited for.

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	_ "modernc.org/sqlite"

	"github.com/carlosframework/platform/internal/inference"
	"github.com/carlosframework/platform/internal/inference/authority"
	"github.com/carlosframework/platform/internal/inference/creds"
	"github.com/carlosframework/platform/internal/inference/store"
	"github.com/carlosframework/platform/internal/inference/vendortest"
	"github.com/carlosframework/platform/internal/inferencebox"
	"github.com/carlosframework/platform/internal/ops"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/rootaws"
)

const (
	infRRGateway    = inferenceUnitName
	infRRReplicator = inferenceReplicatorUnitName
	infRRCarlos     = "/opt/carlos/carlos"
	// infRRReplicaConfig is the config `carlos inference replicate` writes
	// into the replicator's RuntimeDirectory before it execs litestream.
	infRRReplicaConfig = "/run/carlos-inference-litestream/litestream.yml"
	infRRCredentials   = "/etc/carlos/credentials"
	infRRHostEnv       = "/etc/carlos/host.env"

	infRRAccount  = "acme"
	infRRApp      = "shop"
	infRRAlias    = "fast"
	infRRCurrency = "eur"
	// Each credit is 10 eur; a stream's hold and charge are far below it.
	infRRCreditAmount = 10_000_000
	infRRMinioRegion  = "us-east-1"
	// infRRTick is the replicator's confirm check (inferenceReplicateEvery
	// in the root package).
	infRRTick = 10 * time.Second
	// infRRProbe is a file staged in /data and /run/carlos-control, which
	// the gateway must not reach.
	infRRProbe = "inference-rr-probe"
)

// The approved lines the check waits for (docs/superpowers/notes/
// inference-box-copy.md; approved_inference_box_copy_test.go pins them).
const (
	infRRWaiting       = "waiting for carlos inference restore confirm: nothing is replicated until the database is confirmed"
	infRRShipped       = "final WAL shipped: write_seq "
	infRRBehind        = "replica behind: local "
	infRRConfirmed     = "confirmed: the gateway starts serving this database, and the replicator ships it within 10 s"
	infRRServesNothing = "the gateway on this box serves nothing until this database is confirmed"
	infRRPendingHeader = "restore pending: "
)

var (
	infRRAcceptRe   = regexp.MustCompile(`(?m)^  carlos inference restore confirm -accept (\S+)$`)
	infRRRestoredRe = regexp.MustCompile(`(?m)^restored database +last settlement (none|\d{4}-\d\d-\d\d \d\d:\d\d:\d\dZ), revision (\d+)$`)
	// infRRLayout is the printout's order after its fixed head.
	infRRLayout = []*regexp.Regexp{
		infRRRestoredRe,
		regexp.MustCompile(`^available balance, by account$`),
		regexp.MustCompile(`^credit ids applied, by account$`),
		regexp.MustCompile(`^facts captured at \d{4}-\d\d-\d\d \d\d:\d\d:\d\dZ, when the gateway started$`),
		regexp.MustCompile(`^to serve this database, run:$`),
		regexp.MustCompile(`^  carlos inference restore confirm -accept \S+$`),
		regexp.MustCompile(`^if anything looks wrong, do not confirm; `),
	}
)

// The proxy's modes: pass everything, refuse writes (PUT, POST, DELETE),
// or refuse everything (the store is down).
const (
	infRRPass int32 = iota
	infRRRefuseWrites
	infRRRefuseAll
)

// infRRProxy sits between the units and MinIO (off-cloud leg). The Host
// header is passed through unchanged, so the client's signature is what
// MinIO checks.
type infRRProxy struct {
	srv  *httptest.Server
	mode atomic.Int32
}

func newInfRRProxy(t *testing.T, endpoint string) *infRRProxy {
	t.Helper()
	target, err := url.Parse(endpoint)
	if err != nil {
		t.Fatal(err)
	}
	rp := httputil.NewSingleHostReverseProxy(target)
	p := &infRRProxy{}
	p.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m := p.mode.Load()
		write := r.Method == http.MethodPut || r.Method == http.MethodPost || r.Method == http.MethodDelete
		if m == infRRRefuseAll || (m == infRRRefuseWrites && write) {
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(http.StatusServiceUnavailable)
			io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?><Error><Code>ServiceUnavailable</Code><Message>inference storage check: refused</Message></Error>`)
			return
		}
		rp.ServeHTTP(w, r)
	}))
	t.Cleanup(p.srv.Close)
	return p
}

type infRROpts struct {
	offcloud                        bool
	bucket, region                  string
	minioEndpoint, minioKey, minioS string
}

// infRR is one leg's fixture.
type infRR struct {
	t         *testing.T
	offcloud  bool
	bucket    string
	region    string
	st        *release.S3Store // this process's own client, straight to the store
	proxy     *infRRProxy      // off-cloud only
	priv      ed25519.PrivateKey
	pubB64    string
	label     string
	env       map[string]string // host.env as written
	unset     []string          // the units' UnsetEnvironment names
	fake      *vendortest.Fake
	appKey    string
	app       authority.App
	rev       uint64
	authTag   string
	credits   []authority.Credit
	scratch   string
	lsConfig  string // a copy of the replicator's generated config
	restores  int
	client    *http.Client
	started   time.Time // when step 1 started both units
	pending7a string    // step 7a's printout, confirmed in 7b

	infUID, infGID, carlosUID, carlosGID int
}

func infRRNeed(t *testing.T, name string) string {
	t.Helper()
	v := os.Getenv(name)
	if v == "" {
		t.Fatalf("%s is not set", name)
	}
	return v
}

// TestInferenceStorageEC2 is the EC2 leg: a scratch deployment bucket and
// the instance role through IMDS.
func TestInferenceStorageEC2(t *testing.T) {
	bucket := os.Getenv("CARLOS_RR_INFERENCE_BUCKET")
	if bucket == "" {
		t.Skip("CARLOS_RR_INFERENCE_BUCKET is unset: name a scratch bucket the runner's role can write to run the EC2 leg of the inference storage check")
	}
	region := os.Getenv("CARLOS_RR_INFERENCE_REGION")
	if region == "" {
		region = "eu-west-1"
	}
	h := newInfRR(t, infRROpts{bucket: bucket, region: region})
	h.runSteps()
}

// TestInferenceStorageOffcloud is the off-cloud leg: MinIO on loopback,
// static keys in /etc/carlos/credentials, IMDS denied to both units.
func TestInferenceStorageOffcloud(t *testing.T) {
	if os.Getenv("CARLOS_MINIO_TEST") != "1" {
		t.Skip("set CARLOS_MINIO_TEST=1 (with a running MinIO and the MINIO_* env vars) to run the off-cloud leg of the inference storage check; see .amadan/ci.d/30-minio-contract")
	}
	h := newInfRR(t, infRROpts{
		offcloud:      true,
		bucket:        infRRNeed(t, "MINIO_BUCKET"),
		region:        infRRMinioRegion,
		minioEndpoint: infRRNeed(t, "MINIO_ENDPOINT"),
		minioKey:      infRRNeed(t, "MINIO_SCOPED_KEY"),
		minioS:        infRRNeed(t, "MINIO_SCOPED_SECRET"),
	})
	h.runSteps()
}

func (h *infRR) runSteps() {
	h.step1Units()
	h.step2Isolation()
	h.step3NewDatabase()
	folded := h.step4Bucket()
	h.step5Replication(folded)
	h.step6Restore()
	h.step7aSameBox()
	h.step7bHandRestore()
	h.step8StopBounded()
	pending := h.step9DrainSettlement()
	if h.offcloud {
		h.step9bReplicaBehind(pending)
	}
}

// newInfRR builds the fixture both legs share: the platform binary and
// bootstrap, host.env with sentinels for the nine unset names, the key
// file naming the vendor fake, and a signed authority object in the
// bucket naming this box. It starts no inference unit.
func newInfRR(t *testing.T, o infRROpts) *infRR {
	t.Helper()
	if os.Geteuid() != 0 {
		t.Fatal("requires the designated throwaway root runner")
	}
	carlosBin := os.Getenv("CARLOS_RR_CARLOS")
	if carlosBin == "" {
		t.Fatal("CARLOS_RR_CARLOS is not set: fetch a linux/arm64 build of the platform binary to the runner (root-runner --extra carlos=<build>) and name its path here")
	}
	for _, p := range []string{infRRCarlos, infRRHostEnv, infRRCredentials, inferencebox.KeyPath, inferencebox.DBPath} {
		if _, err := os.Lstat(p); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("%s already exists (%v): run each leg alone on a fresh runner", p, err)
		}
	}
	if v, _ := exec.Command(inferencebox.LitestreamBin, "version").CombinedOutput(); !ops.SnapshotPolicySupported(string(v)) {
		t.Fatalf("%s reports %q: stage litestream 0.5.15 there with the run's --pre script", inferencebox.LitestreamBin, strings.TrimSpace(string(v)))
	}
	h := &infRR{t: t, offcloud: o.offcloud, bucket: o.bucket, region: o.region,
		client: &http.Client{Transport: &http.Transport{Proxy: nil, DisableKeepAlives: true}}}
	scratch, err := os.MkdirTemp("/root", "inference-rr-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(scratch) })
	h.scratch = scratch
	h.unset = infRRUnsetNames(t)

	h.openBucket(o)
	if h.offcloud {
		h.proxy = newInfRRProxy(t, o.minioEndpoint)
		if err := os.MkdirAll("/etc/carlos", 0o755); err != nil {
			t.Fatal(err)
		}
		body := fmt.Sprintf("[default]\naws_access_key_id=%s\naws_secret_access_key=%s\n", o.minioKey, o.minioS)
		if err := os.WriteFile(infRRCredentials, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	h.stageAndBootstrap(carlosBin)

	h.fake = vendortest.New(t)
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	h.priv, h.pubB64 = priv, base64.StdEncoding.EncodeToString(pub)
	token, k, hash, err := creds.NewAppKey(infRRAccount, infRRApp)
	if err != nil {
		t.Fatal(err)
	}
	h.appKey = token
	h.app = authority.App{Account: infRRAccount, App: infRRApp, Incarnation: infRRHex(8),
		Credentials: []authority.Credential{{Generation: k.Generation, Hash: hash}}}

	h.writeHostEnv()
	h.label = metricsBoxLabel(h.getenv, readMachineID())
	if !authority.ValidBoxLabel(h.label) {
		t.Fatalf("host.BoxLabel computes %q, which is not a box label", h.label)
	}
	t.Logf("box label %s", h.label)
	h.writeKeyFile()
	h.stageProbes()
	h.publish(h.newCredit())
	if h.offcloud {
		h.denyIMDS()
	}

	// Registered last, so they run first: the journal while it is there,
	// then both units stopped before the fake, the proxy and the bucket go.
	t.Cleanup(func() {
		h.run(time.Minute, "systemctl", "stop", infRRGateway, infRRReplicator)
	})
	t.Cleanup(func() {
		if t.Failed() {
			out, _ := h.run(time.Minute, "journalctl", "-b", "--no-pager", "-o", "short-precise", "-n", "400",
				"-u", infRRGateway, "-u", infRRReplicator)
			t.Logf("journal of both units:\n%s", out)
		}
	})
	return h
}

// infRRUnsetNames reads the gateway unit's UnsetEnvironment= names, which
// the replicator unit must repeat.
func infRRUnsetNames(t *testing.T) []string {
	t.Helper()
	read := func(unit string) []string {
		b, err := unitsFS.ReadFile("units/" + unit)
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(string(b), "\n") {
			if v, ok := strings.CutPrefix(line, "UnsetEnvironment="); ok {
				return strings.Fields(v)
			}
		}
		t.Fatalf("%s has no UnsetEnvironment=", unit)
		return nil
	}
	names := read(infRRGateway)
	if len(names) != 9 || !slices.Equal(names, read(infRRReplicator)) {
		t.Fatalf("the units unset %v and %v; the check expects the same nine names", names, read(infRRReplicator))
	}
	return names
}

// openBucket opens this process's own client on the store and refuses a
// bucket that already holds the gateway's keys: the leg starts from a new
// database. Every key the run leaves under them is deleted at the end.
func (h *infRR) openBucket(o infRROpts) {
	t := h.t
	ctx := context.Background()
	if h.offcloud {
		t.Setenv("CARLOS_S3_ENDPOINT", o.minioEndpoint)
		t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
		cfg, err := rootaws.LoadStaticConfig(ctx, o.minioKey, o.minioS, awsconfig.WithRegion(h.region))
		if err != nil {
			t.Fatal(err)
		}
		h.st = release.NewS3StoreFromConfig(cfg, h.bucket)
	} else {
		st, err := release.NewS3StoreIn(ctx, h.bucket, h.region)
		if err != nil {
			t.Fatal(err)
		}
		h.st = st
	}
	prefixes := []string{inferencebox.ReplicaPrefix + "/", authority.Key, authority.HeartbeatPrefix}
	for _, p := range prefixes {
		keys, err := h.st.List(ctx, p)
		if err != nil {
			t.Fatalf("list %s in %s: %v", p, h.bucket, err)
		}
		if len(keys) > 0 {
			t.Fatalf("bucket %s already holds %d keys under %s: use an empty scratch bucket", h.bucket, len(keys), p)
		}
	}
	const changes = "control/changes.json"
	_, _, err := h.st.Get(ctx, changes)
	hadChanges := err == nil
	t.Cleanup(func() {
		ctx := context.Background()
		for _, p := range prefixes {
			keys, err := h.st.List(ctx, p)
			if err != nil {
				t.Logf("cleanup: list %s: %v", p, err)
				continue
			}
			for _, k := range keys {
				if err := h.st.Delete(ctx, k); err != nil {
					t.Logf("cleanup: delete %s: %v", k, err)
				}
			}
		}
		if !hadChanges {
			h.st.Delete(ctx, changes)
		}
	})
}

// stageAndBootstrap puts the platform binary at /opt/carlos/carlos, runs
// `carlos bootstrap` (-offcloud on that leg), and stops the timers and
// path units bootstrap armed, so nothing but the inference units touches
// the bucket. It then looks up the users bootstrap made.
func (h *infRR) stageAndBootstrap(carlosBin string) {
	t := h.t
	image, err := os.ReadFile(carlosBin)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(infRRCarlos), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(infRRCarlos, image, 0o755); err != nil {
		t.Fatal(err)
	}
	args := []string{"bootstrap"}
	if h.offcloud {
		args = append(args, "-offcloud")
	}
	t.Logf("carlos %s:\n%s", strings.Join(args, " "), h.must(5*time.Minute, infRRCarlos, args...))
	for _, u := range armedUnits(enabledUnits) {
		if strings.HasSuffix(u, ".timer") || strings.HasSuffix(u, ".path") {
			h.must(time.Minute, "systemctl", "stop", u)
		}
	}

	lookup := func(name string) (int, int) {
		u, err := user.Lookup(name)
		if err != nil {
			t.Fatal(err)
		}
		uid, _ := strconv.Atoi(u.Uid)
		gid, _ := strconv.Atoi(u.Gid)
		return uid, gid
	}
	h.infUID, h.infGID = lookup(inferencebox.UserName)
	h.carlosUID, h.carlosGID = lookup("carlos")

	fi, err := os.Lstat(infRRCredentials)
	switch {
	case h.offcloud && err != nil:
		t.Fatalf("bootstrap -offcloud: %s: %v", infRRCredentials, err)
	case h.offcloud:
		st := fi.Sys().(*syscall.Stat_t)
		if st.Uid != 0 || int(st.Gid) != h.carlosGID || fi.Mode().Perm() != 0o640 {
			t.Fatalf("bootstrap -offcloud left %s %d:%d %o, want root:carlos 0640", infRRCredentials, st.Uid, st.Gid, fi.Mode().Perm())
		}
	case !errors.Is(err, fs.ErrNotExist):
		t.Fatalf("the EC2 leg takes credentials from IMDS only, but %s exists (%v)", infRRCredentials, err)
	}
}

// writeHostEnv writes /etc/carlos/host.env: the store, the public key, a
// sentinel for each of the nine names the units unset, and on the
// off-cloud leg the endpoint (the proxy) and the credentials file.
func (h *infRR) writeHostEnv() {
	h.env = map[string]string{
		"CARLOS_DEPLOYMENT_BUCKET": h.bucket,
		"CARLOS_DEPLOYMENT_REGION": h.region,
		"AWS_REGION":               h.region,
		"CARLOS_RELEASE_PUBKEY":    h.pubB64,
	}
	if h.offcloud {
		h.env["CARLOS_S3_ENDPOINT"] = h.proxy.srv.URL
		h.env["AWS_SHARED_CREDENTIALS_FILE"] = infRRCredentials
	}
	for _, n := range h.unset {
		h.env[n] = "inference-rr-sentinel-" + strings.ToLower(n)
	}
	var b strings.Builder
	keys := make([]string, 0, len(h.env))
	for k := range h.env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Fprintf(&b, "%s=%s\n", k, h.env[k])
	}
	for _, k := range []string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN"} {
		if strings.Contains(b.String(), k) {
			h.t.Fatalf("host.env names %s", k)
		}
	}
	if err := os.WriteFile(infRRHostEnv, []byte(b.String()), 0o600); err != nil {
		h.t.Fatal(err)
	}
	h.t.Cleanup(func() { os.Remove(infRRHostEnv) })
}

// getenv reads the host.env this run wrote.
func (h *infRR) getenv(k string) string { return h.env[k] }

// storeEnv is the store's environment the gateway must hold.
func (h *infRR) storeEnv() []string {
	keys := []string{"CARLOS_DEPLOYMENT_BUCKET", "CARLOS_DEPLOYMENT_REGION", "AWS_REGION", "CARLOS_RELEASE_PUBKEY"}
	if h.offcloud {
		keys = append(keys, "CARLOS_S3_ENDPOINT", "AWS_SHARED_CREDENTIALS_FILE")
	}
	return keys
}

// writeKeyFile writes the vendor key file, 0640 root:carlos-inference,
// naming the fake on loopback.
func (h *infRR) writeKeyFile() {
	t := h.t
	doc := map[string]any{"v": 1, "vendors": map[string]any{"openai": map[string]any{
		"base_url": h.fake.URL(),
		"key":      vendortest.Key,
		"caps": map[string]any{
			"developer_role": true, "prompt_cache_key": true, "prompt_cache_retention": true,
			"store_false": true, "reasoning_echo": []string{"reasoning_content", "reasoning_text"},
			"max_tokens_field": "max_tokens",
		},
	}}}
	body, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(inferencebox.KeyPath, body, 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(inferencebox.KeyPath, 0, h.infGID); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(inferencebox.KeyPath, 0o640); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Remove(inferencebox.KeyPath) })
}

// stageProbes puts a file in /data and /run/carlos-control and a
// relay-masters file in /etc/carlos, all of which the gateway must not
// reach (step 2).
func (h *infRR) stageProbes() {
	for _, p := range []string{"/data/" + infRRProbe, "/run/carlos-control/" + infRRProbe, "/etc/carlos/relay-masters"} {
		if err := os.WriteFile(p, []byte("inference-rr\n"), 0o600); err != nil {
			h.t.Fatal(err)
		}
		h.t.Cleanup(func() { os.Remove(p) })
	}
}

// denyIMDS is the off-cloud leg's test drop-in on both units.
func (h *infRR) denyIMDS() {
	for _, u := range []string{infRRGateway, infRRReplicator} {
		dir := filepath.Join("/etc/systemd/system", u+".d")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			h.t.Fatal(err)
		}
		p := filepath.Join(dir, "inference-rr-no-imds.conf")
		if err := os.WriteFile(p, []byte("[Service]\nIPAddressDeny=169.254.169.254/32 fd00:ec2::254/128\n"), 0o644); err != nil {
			h.t.Fatal(err)
		}
		h.t.Cleanup(func() {
			os.Remove(p)
			h.run(time.Minute, "systemctl", "daemon-reload")
		})
	}
	h.must(time.Minute, "systemctl", "daemon-reload")
	for _, u := range []string{infRRGateway, infRRReplicator} {
		if v := h.show(u, "IPAddressDeny"); !strings.Contains(v, "169.254.169.254") {
			h.t.Fatalf("%s IPAddressDeny=%q, want IMDS denied", u, v)
		}
	}
}

// ---- the steps --------------------------------------------------------

// step1Units: both units start; the gateway runs as carlos-inference with
// group carlos among its groups; neither holds any of the nine names, and
// the gateway holds the store's environment.
func (h *infRR) step1Units() {
	t := h.t
	h.started = h.startBoth()
	h.waitPending(inferencebox.ReasonNew)
	for _, u := range []string{infRRGateway, infRRReplicator} {
		if s := h.show(u, "ActiveState"); s != "active" {
			t.Fatalf("step 1: %s is %s", u, s)
		}
	}
	pid := h.mainPID(infRRGateway)
	status, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	if err != nil {
		t.Fatal(err)
	}
	var uids, groups []string
	for _, line := range strings.Split(string(status), "\n") {
		if v, ok := strings.CutPrefix(line, "Uid:"); ok {
			uids = strings.Fields(v)
		}
		if v, ok := strings.CutPrefix(line, "Groups:"); ok {
			groups = strings.Fields(v)
		}
	}
	want := strconv.Itoa(h.infUID)
	if len(uids) != 4 || slices.ContainsFunc(uids, func(u string) bool { return u != want }) {
		t.Fatalf("step 1: gateway uids %v, want all %s (%s)", uids, want, inferencebox.UserName)
	}
	if !slices.Contains(groups, strconv.Itoa(h.carlosGID)) {
		t.Fatalf("step 1: gateway groups %v lack carlos (%d)", groups, h.carlosGID)
	}
	env := h.environ(pid)
	for _, n := range h.unset {
		if v, ok := env[n]; ok {
			t.Fatalf("step 1: the gateway holds %s=%s", n, v)
		}
	}
	for _, k := range h.storeEnv() {
		if env[k] != h.env[k] {
			t.Fatalf("step 1: the gateway holds %s=%q, want %q", k, env[k], h.env[k])
		}
	}
	for _, k := range []string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN"} {
		if _, ok := env[k]; ok {
			t.Fatalf("step 1: the gateway holds %s", k)
		}
	}
	renv := h.environ(h.mainPID(infRRReplicator))
	for _, n := range h.unset {
		if _, ok := renv[n]; ok {
			t.Fatalf("step 1: the replicator holds %s", n)
		}
	}
	t.Logf("step 1: both units active; gateway pid %d uid %s groups %v", pid, want, groups)
}

// step2Isolation: what the gateway's mount namespace reaches, and what uid
// carlos cannot open.
func (h *infRR) step2Isolation() {
	t := h.t
	pid := strconv.Itoa(h.mainPID(infRRGateway))
	inNS := func(args ...string) (string, error) {
		return h.run(time.Minute, "nsenter", append([]string{"-m", "-t", pid, "--"}, args...)...)
	}
	asGateway := []string{"setpriv", "--reuid=" + strconv.Itoa(h.infUID), "--regid=" + strconv.Itoa(h.infGID),
		"--groups=" + strconv.Itoa(h.carlosGID), "--inh-caps=-all", "--"}
	asCarlos := []string{"setpriv", "--reuid=carlos", "--regid=carlos", "--init-groups", "--inh-caps=-all", "--"}

	// The control: the gateway's identity reads its own key file.
	if out, err := h.run(time.Minute, asGateway[0], append(asGateway[1:], "head", "-c", "1", inferencebox.KeyPath)...); err != nil {
		t.Fatalf("step 2: as the gateway, %s is unreadable (the check's own identity is wrong): %v %s", inferencebox.KeyPath, err, out)
	}

	listing, err := inNS("ls", "-A", "/etc/carlos")
	if err != nil {
		t.Fatalf("step 2: list /etc/carlos in the gateway's namespace: %v %s", err, listing)
	}
	if h.offcloud {
		if strings.TrimSpace(listing) != "credentials" {
			t.Fatalf("step 2: the gateway's /etc/carlos holds %q, want only credentials", listing)
		}
		got, err := inNS(append(asGateway, "cat", infRRCredentials)...)
		host, rerr := os.ReadFile(infRRCredentials)
		if err != nil || rerr != nil || got != string(host) {
			t.Fatalf("step 2: the gateway cannot read %s: %v %v", infRRCredentials, err, rerr)
		}
	} else {
		if strings.TrimSpace(listing) != "" {
			t.Fatalf("step 2: the gateway's /etc/carlos holds %q, want nothing", listing)
		}
		if out, err := inNS("stat", infRRCredentials); err == nil {
			t.Fatalf("step 2: %s exists in the gateway's namespace: %s", infRRCredentials, out)
		}
	}
	for _, p := range []string{"/etc/carlos/relay-masters", infRRHostEnv, "/data/" + infRRProbe, "/run/carlos-control/" + infRRProbe} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("step 2: %s is missing on the host, so its absence proves nothing: %v", p, err)
		}
		if out, err := inNS("cat", p); err == nil {
			t.Fatalf("step 2: root in the gateway's namespace reads %s: %q", p, out)
		}
		if out, err := inNS(append(asGateway, "cat", p)...); err == nil {
			t.Fatalf("step 2: the gateway reads %s: %q", p, out)
		}
	}
	for _, p := range []string{inferencebox.KeyPath, inferencebox.DBPath} {
		if out, err := h.run(time.Minute, asCarlos[0], append(asCarlos[1:], "head", "-c", "1", p)...); err == nil {
			t.Fatalf("step 2: uid carlos opens %s: %q", p, out)
		}
	}
	t.Logf("step 2: /etc/carlos in the gateway holds %q; relay-masters, host.env, /data and /run/carlos-control unreachable; carlos cannot open the key or the database", strings.TrimSpace(listing))
}

// step3NewDatabase: a new database is pending, the replicator waits and
// ships nothing, the printout has the approved layout, -accept clears it,
// and the gateway answers GET /v1/models.
func (h *infRR) step3NewDatabase() {
	t := h.t
	h.waitJournal(infRRGateway, h.started, "restore pending ("+inferencebox.ReasonNew+")", time.Minute)
	h.waitJournal(infRRReplicator, h.started, infRRWaiting, time.Minute)
	if objs := h.replicaObjects(); len(objs) != 0 {
		t.Fatalf("step 3: the bucket holds %d replica objects before any confirm", len(objs))
	}
	if exe := h.exe(infRRReplicator); exe != infRRCarlos {
		t.Fatalf("step 3: the replicator runs %s before the confirm", exe)
	}
	out := h.waitPending(inferencebox.ReasonNew)
	h.checkLayout("step 3", out, inferencebox.ReasonNew)
	t.Logf("step 3: printout:\n%s", out)
	h.accept("step 3", out)
	h.waitModels("step 3")
}

// step4Bucket: the gateway's heartbeat lands at the label host.BoxLabel
// computes outside the unit, and shows the object's credit folded. It
// returns when the fold was seen.
func (h *infRR) step4Bucket() time.Time {
	hb := h.waitFold("step 4", h.credits[0].ID)
	if hb.Box != h.label {
		h.t.Fatalf("step 4: heartbeat names box %q, want %q", hb.Box, h.label)
	}
	h.t.Logf("step 4: heartbeat %s written %s revision %d applied %v", authority.HeartbeatKey(h.label), hb.WrittenAt, hb.AuthorityRevision, hb.CreditsApplied)
	return time.Now()
}

// step5Replication: a replica object under the fixed prefix within a
// minute of the fold. The replicator's generated config is kept for the
// scratch restores below.
func (h *infRR) step5Replication(folded time.Time) {
	t := h.t
	h.poll("step 5: a replica object under "+inferencebox.ReplicaObjectPrefix(), time.Until(folded.Add(time.Minute)), func() (bool, string) {
		n := len(h.replicaObjects())
		return n > 0, fmt.Sprintf("%d objects", n)
	})
	h.poll("step 5: the replicator runs litestream", time.Minute, func() (bool, string) {
		exe := h.exe(infRRReplicator)
		return exe == inferencebox.LitestreamBin, exe
	})
	cfg, err := os.ReadFile(infRRReplicaConfig)
	if err != nil {
		t.Fatal(err)
	}
	env, err := inferencebox.ReadEnv(h.getenv, h.infUID)
	if err != nil {
		t.Fatal(err)
	}
	if string(cfg) != inferencebox.ReplicaConfig(env) {
		t.Fatalf("step 5: the replicator's config is not the one ReplicaConfig renders from host.env:\n%s", cfg)
	}
	h.lsConfig = filepath.Join(h.scratch, "litestream.yml")
	if err := os.WriteFile(h.lsConfig, cfg, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Logf("step 5: %d replica objects", len(h.replicaObjects()))
}

// step6Restore: restore onto a fresh directory, the replicator held while
// pending, then replicating after the confirm; a second credit reaches
// the replica.
func (h *infRR) step6Restore() {
	t := h.t
	h.stopBoth("step 6")
	before := h.replicaObjects()
	newest := infRRNewest(before)
	t.Logf("step 6: newest replica object %s etag %s", newest, before[newest].etag)
	aside := inferencebox.StateDir + ".inference-rr-aside"
	if err := os.Rename(inferencebox.StateDir, aside); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(aside) })
	h.must(time.Minute, tmpfilesApply[0], tmpfilesApply[1:]...)
	fi, err := os.Stat(inferencebox.StateDir)
	if err != nil || fi.Sys().(*syscall.Stat_t).Uid != uint32(h.infUID) || fi.Mode().Perm() != 0o700 {
		t.Fatalf("step 6: tmpfiles did not recreate %s 0700 carlos-inference: %v", inferencebox.StateDir, err)
	}

	gwStart := time.Now()
	h.must(time.Minute, "systemctl", "start", infRRGateway)
	out := h.waitPending(inferencebox.ReasonRestored)
	h.checkLayout("step 6", out, inferencebox.ReasonRestored)
	if restored, _, _ := h.creditCounts("step 6", out); restored != 1 {
		t.Fatalf("step 6: the printout shows %d restored credits, want the folded one:\n%s", restored, out)
	}

	// The gateway's Wants= has already started the replicator, so this
	// start is a no-op and the waiting line dates from the gateway's start.
	h.must(time.Minute, "systemctl", "start", infRRReplicator)
	h.waitJournal(infRRReplicator, gwStart, infRRWaiting, time.Minute)
	pid := h.mainPID(infRRReplicator)
	h.holdFor("step 6: the replicator waits for two ticks", 2*infRRTick+5*time.Second, func() string {
		if s := h.show(infRRReplicator, "ActiveState"); s != "active" {
			return "the replicator is " + s
		}
		if p := h.mainPID(infRRReplicator); p != pid {
			return fmt.Sprintf("MainPID moved %d -> %d", pid, p)
		}
		if exe := h.exe(infRRReplicator); exe != infRRCarlos {
			return "MainPID runs " + exe
		}
		if !infRRSameObjects(before, h.replicaObjects()) {
			return "the replica changed while pending"
		}
		return ""
	})

	h.accept("step 6", out)
	h.poll("step 6: the replicator execs litestream and ships", time.Minute, func() (bool, string) {
		exe := h.exe(infRRReplicator)
		p := h.mainPID(infRRReplicator)
		fresh := infRRChanged(before, h.replicaObjects())
		return p == pid && exe == inferencebox.LitestreamBin && fresh, fmt.Sprintf("pid %d exe %s new object %v", p, exe, fresh)
	})

	c := h.newCredit()
	h.publish(c)
	h.waitFold("step 6", c.ID)
	h.poll("step 6: a scratch restore holds the second credit", 2*time.Minute, func() (bool, string) {
		p, err := h.restoreScratch()
		if err != nil {
			return false, err.Error()
		}
		defer infRRRemoveDB(p)
		f := h.facts(p)
		return f.credits[c.ID], fmt.Sprintf("credits %v", f.credits)
	})
	t.Logf("step 6: restored, held while pending, replicating after the confirm; credit 2 in the replica")
}

// step7aSameBox (R13, supported path): the replica holds a confirmed
// state; with the database removed and the sidecar left, a start removes
// the sidecar, restores, and holds both pending.
func (h *infRR) step7aSameBox() {
	t := h.t
	h.stopBoth("step 7a")
	infRRRemoveDB(inferencebox.DBPath)
	if _, err := os.Lstat(inferencebox.DBPath + ".home"); err != nil {
		t.Fatalf("step 7a: no sidecar to leave behind: %v", err)
	}
	started := h.startBoth()
	out := h.waitPending(inferencebox.ReasonRestored)
	if _, err := os.Lstat(inferencebox.DBPath + ".home"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("step 7a: the sidecar is still there while pending (%v)", err)
	}
	h.waitJournal(infRRReplicator, started, infRRWaiting, time.Minute)
	if exe := h.exe(infRRReplicator); exe != infRRCarlos {
		t.Fatalf("step 7a: the replicator runs %s while pending", exe)
	}
	h.pending7a = out
	t.Logf("step 7a: pending with %q, sidecar gone, replicator waiting", inferencebox.ReasonRestored)
}

// step7bHandRestore (R13): a hand restore of an older snapshot of this
// same history over the database, keeping the sidecar, is pending with
// "file changed" and lacks the later credit.
func (h *infRR) step7bHandRestore() {
	t := h.t
	h.accept("step 7b", h.pending7a)
	h.waitModels("step 7b")
	c3 := h.newCredit()
	h.publish(c3)
	h.waitFold("step 7b", c3.ID)
	snap := filepath.Join(h.scratch, "snap.db")
	h.poll("step 7b: the replica holds the third credit", 2*time.Minute, func() (bool, string) {
		p, err := h.restoreScratch()
		if err != nil {
			return false, err.Error()
		}
		if f := h.facts(p); !f.credits[c3.ID] {
			infRRRemoveDB(p)
			return false, fmt.Sprintf("credits %v", f.credits)
		}
		if err := os.Rename(p, snap); err != nil {
			return false, err.Error()
		}
		infRRRemoveDB(p)
		return true, ""
	})
	c4 := h.newCredit()
	h.publish(c4)
	h.waitFold("step 7b", c4.ID)
	h.stopBoth("step 7b")

	live, sf := h.facts(inferencebox.DBPath), h.facts(snap)
	if !live.credits[c4.ID] || sf.credits[c4.ID] || sf.marker != live.marker || sf.seq >= live.seq {
		t.Fatalf("step 7b: snapshot marker %s seq %d (credit 4 %v), live marker %s seq %d (credit 4 %v): want the same marker, a lower write_seq, credit 4 only live",
			sf.marker, sf.seq, sf.credits[c4.ID], live.marker, live.seq, live.credits[c4.ID])
	}
	h.copyOver(snap, inferencebox.DBPath)
	for _, p := range []string{inferencebox.DBPath + "-wal", inferencebox.DBPath + "-shm"} {
		if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			t.Fatal(err)
		}
	}
	if _, err := os.Lstat(inferencebox.DBPath + ".home"); err != nil {
		t.Fatalf("step 7b: the sidecar is gone before the start: %v", err)
	}

	started := h.startBoth()
	out := h.waitPending(inferencebox.ReasonChanged)
	h.checkLayout("step 7b", out, inferencebox.ReasonChanged)
	if restored, signed, missing := h.creditCounts("step 7b", out); restored != 3 || signed != 4 || missing != 1 {
		t.Fatalf("step 7b: credits restored %d signed %d not restored %d, want 3, 4, 1 (no fourth credit):\n%s", restored, signed, missing, out)
	}
	h.waitJournal(infRRReplicator, started, infRRWaiting, time.Minute)
	if exe := h.exe(infRRReplicator); exe != infRRCarlos {
		t.Fatalf("step 7b: the replicator runs %s while pending", exe)
	}
	infRRRemoveDB(snap)
	h.accept("step 7b", out)
	h.waitModels("step 7b")
	t.Logf("step 7b: pending with %q, three credits restored, replicator waiting; confirmed", inferencebox.ReasonChanged)
}

// step8StopBounded: the gateway stops within 35 s with a stream open on
// the vendor fake.
func (h *infRR) step8StopBounded() {
	t := h.t
	release := make(chan struct{})
	defer close(release)
	h.fake.Push(vendortest.Script{Gate: 1, Release: release})
	res := h.openStream()
	h.waitGated("step 8", res)
	start := time.Now()
	h.must(time.Minute, "systemctl", "stop", infRRGateway)
	took := time.Since(start)
	if took >= 35*time.Second {
		t.Fatalf("step 8: systemctl stop took %s with a stream open, want under 35 s", took)
	}
	select {
	case r := <-res:
		t.Logf("step 8: stop took %s; the held stream ended %d %v", took, r.status, r.err)
	case <-time.After(30 * time.Second):
		t.Fatalf("step 8: the held stream is still open after the gateway stopped")
	}
}

// step9DrainSettlement (R3 P1-1): a settlement committed during the drain
// is shipped before the replicator stops cleanly, and survives a restore.
// It returns the restore's printout (the gateway is left pending).
func (h *infRR) step9DrainSettlement() string {
	t := h.t
	started := time.Now()
	h.must(time.Minute, "systemctl", "start", infRRGateway)
	h.waitModels("step 9")
	// The noted balance is the heartbeat's available balance with no
	// stream open: a hold lowers available, so it is noted before the
	// stream opens.
	var noted store.Micro
	h.poll("step 9: a heartbeat from the restarted gateway", 3*time.Minute, func() (bool, string) {
		hb, err := h.heartbeat()
		if err != nil {
			return false, err.Error()
		}
		b, ok := hb.Balances[infRRAccount]
		if !hb.WrittenAt.After(started) || !ok {
			return false, fmt.Sprintf("written %s balances %v", hb.WrittenAt, hb.Balances)
		}
		noted = b.Available
		return true, ""
	})
	release := make(chan struct{})
	h.fake.Push(vendortest.Script{Gate: 1, Release: release})
	res := h.openStream()
	h.waitGated("step 9", res)

	stopStart := time.Now()
	stop := exec.Command("systemctl", "stop", infRRGateway, infRRReplicator)
	var stopOut bytes.Buffer
	stop.Stdout, stop.Stderr = &stopOut, &stopOut
	if err := stop.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- stop.Wait() }()
	h.poll("step 9: the gateway is deactivating", 30*time.Second, func() (bool, string) {
		s := h.show(infRRGateway, "ActiveState")
		return s == "deactivating", s
	})
	// The printout shows whole seconds: finish the stream a second past
	// the stop's start, so "later than the stop's start" can show.
	h.poll("step 9: a second past the stop's start", 5*time.Second, func() (bool, string) {
		return !time.Now().Before(stopStart.Truncate(time.Second).Add(time.Second)), ""
	})
	close(release)
	select {
	case r := <-res:
		if r.err != nil || r.status != http.StatusOK || !strings.Contains(r.body, "[DONE]") {
			t.Fatalf("step 9: the stream did not finish inside the drain: %d %v %q", r.status, r.err, r.body)
		}
	case <-time.After(40 * time.Second):
		t.Fatal("step 9: the stream did not finish inside the drain")
	}
	select {
	case err := <-done:
		t.Logf("step 9: systemctl stop returned after %s (%v) %s", time.Since(stopStart), err, stopOut.String())
	case <-time.After(3 * time.Minute):
		t.Fatal("step 9: systemctl stop did not return")
	}
	if r := h.show(infRRReplicator, "Result"); r != "success" {
		t.Fatalf("step 9: the replicator's Result is %s, want success", r)
	}
	exited, err := strconv.ParseUint(h.show(infRRGateway, "InactiveEnterTimestampMonotonic"), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	shipped, ok := h.lastJournal(infRRReplicator, stopStart, infRRShipped)
	if !ok || shipped.mono <= exited {
		t.Fatalf("step 9: the shipped line (%v, monotonic %d) is not later than the gateway's exit (%d)", ok, shipped.mono, exited)
	}

	infRRRemoveDB(inferencebox.DBPath)
	if err := os.Remove(inferencebox.DBPath + ".home"); err != nil {
		t.Fatal(err)
	}
	h.startBoth()
	out := h.waitPending(inferencebox.ReasonRestored)
	last := h.lastSettlement("step 9", out)
	if !last.After(stopStart) {
		t.Fatalf("step 9: the printout's last settlement %s is not later than the stop's start %s:\n%s", last, stopStart.UTC(), out)
	}
	bal, ok := h.restoredBalance(out, infRRAccount)
	if !ok || bal >= noted {
		t.Fatalf("step 9: restored balance %s (%v), want below the noted %s:\n%s", bal.Decimal(), ok, noted.Decimal(), out)
	}
	t.Logf("step 9: shipped %q after the gateway's exit; restored last settlement %s, balance %s < %s",
		shipped.msg, last, bal.Decimal(), noted.Decimal())
	return out
}

// step9bReplicaBehind (off-cloud): with the store down, the gateway serves
// a stream on its cached authority object; the stop then cannot ship that
// settlement, and the replicator's Result says so; with the store back,
// a start and a stop end in success.
//
// The store comes back for reads, not writes, just before the stop: a
// flush whose every restore fails returns that restore's error, and only
// a readable replica lets it compare and report "replica behind".
func (h *infRR) step9bReplicaBehind(pending string) {
	t := h.t
	h.accept("step 9b", pending)
	h.waitModels("step 9b")
	h.poll("step 9b: the replicator runs litestream", time.Minute, func() (bool, string) {
		exe := h.exe(infRRReplicator)
		return exe == inferencebox.LitestreamBin, exe
	})
	h.proxy.mode.Store(infRRRefuseAll)
	var r infRRStream
	select {
	case r = <-h.openStream():
	case <-time.After(2 * time.Minute):
		t.Fatal("step 9b: the stream did not finish with the store down")
	}
	if r.err != nil || r.status != http.StatusOK || !strings.Contains(r.body, "[DONE]") {
		t.Fatalf("step 9b: with the store down the gateway did not serve: %d %v %q", r.status, r.err, r.body)
	}
	h.proxy.mode.Store(infRRRefuseWrites)
	stopStart := time.Now()
	h.must(3*time.Minute, "systemctl", "stop", infRRGateway, infRRReplicator)
	if res := h.show(infRRReplicator, "Result"); res == "success" {
		t.Fatal("step 9b: the replicator's Result is success with the final write unshipped")
	}
	behind, ok := h.lastJournal(infRRReplicator, stopStart, infRRBehind)
	if !ok {
		t.Fatalf("step 9b: the replicator's journal has no %q line", infRRBehind)
	}
	h.proxy.mode.Store(infRRPass)
	h.startBoth()
	h.waitModels("step 9b")
	h.poll("step 9b: the replicator runs litestream again", time.Minute, func() (bool, string) {
		exe := h.exe(infRRReplicator)
		return exe == inferencebox.LitestreamBin, exe
	})
	h.stopBoth("step 9b")
	t.Logf("step 9b: %q; with the store back the stop ends in success", behind.msg)
}

// ---- units, journal and the confirm ------------------------------------

// run runs a command with a deadline, returning its combined output. It
// never uses the test's context, so cleanups can call it.
func (h *infRR) run(within time.Duration, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), within)
	defer cancel()
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	return string(out), err
}

func (h *infRR) must(within time.Duration, name string, args ...string) string {
	h.t.Helper()
	out, err := h.run(within, name, args...)
	if err != nil {
		h.t.Fatalf("%s %s: %v\n%s", name, strings.Join(args, " "), err, out)
	}
	return out
}

func (h *infRR) show(unit, prop string) string {
	h.t.Helper()
	return strings.TrimSpace(h.must(time.Minute, "systemctl", "show", "-p", prop, "--value", unit))
}

func (h *infRR) mainPID(unit string) int {
	h.t.Helper()
	pid, err := strconv.Atoi(h.show(unit, "MainPID"))
	if err != nil || pid == 0 {
		h.t.Fatalf("%s has no MainPID (%v)", unit, err)
	}
	return pid
}

// exe is the unit's MainPID's executable, "" when it has none.
func (h *infRR) exe(unit string) string {
	pid := h.show(unit, "MainPID")
	if pid == "0" || pid == "" {
		return ""
	}
	p, _ := os.Readlink("/proc/" + pid + "/exe")
	return p
}

// startBoth starts both units in one transaction and returns the time
// just before, for journal reads.
func (h *infRR) startBoth() time.Time {
	h.t.Helper()
	at := time.Now()
	h.must(time.Minute, "systemctl", "start", infRRReplicator, infRRGateway)
	return at
}

// stopBoth stops both units in one transaction (the gateway first, by
// Before=) and requires the replicator's Result to be success.
func (h *infRR) stopBoth(what string) {
	h.t.Helper()
	h.must(3*time.Minute, "systemctl", "stop", infRRGateway, infRRReplicator)
	if r := h.show(infRRReplicator, "Result"); r != "success" {
		h.t.Fatalf("%s: the replicator's Result is %s after the stop, want success", what, r)
	}
}

func (h *infRR) environ(pid int) map[string]string {
	h.t.Helper()
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/environ", pid))
	if err != nil {
		h.t.Fatal(err)
	}
	env := map[string]string{}
	for _, kv := range strings.Split(string(raw), "\x00") {
		if k, v, ok := strings.Cut(kv, "="); ok {
			env[k] = v
		}
	}
	return env
}

type infRRLine struct {
	mono uint64
	msg  string
}

// journal is the unit's journal lines of this boot written at or after
// since.
func (h *infRR) journal(unit string, since time.Time) []infRRLine {
	h.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "journalctl", "-b", "-u", unit, "-o", "json", "--no-pager",
		"--since", "@"+strconv.FormatInt(since.Unix()-1, 10))
	out, err := cmd.Output()
	if err != nil {
		h.t.Fatalf("journalctl -u %s: %v", unit, err)
	}
	var lines []infRRLine
	for _, raw := range bytes.Split(out, []byte("\n")) {
		if !bytes.HasPrefix(raw, []byte("{")) {
			continue
		}
		var e map[string]any
		if err := json.Unmarshal(raw, &e); err != nil {
			continue
		}
		real, _ := strconv.ParseInt(fmt.Sprint(e["__REALTIME_TIMESTAMP"]), 10, 64)
		if real < since.UnixMicro() {
			continue
		}
		mono, _ := strconv.ParseUint(fmt.Sprint(e["__MONOTONIC_TIMESTAMP"]), 10, 64)
		msg, _ := e["MESSAGE"].(string)
		lines = append(lines, infRRLine{mono: mono, msg: msg})
	}
	return lines
}

func (h *infRR) lastJournal(unit string, since time.Time, substr string) (infRRLine, bool) {
	lines := h.journal(unit, since)
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.Contains(lines[i].msg, substr) {
			return lines[i], true
		}
	}
	return infRRLine{}, false
}

func (h *infRR) waitJournal(unit string, since time.Time, substr string, within time.Duration) {
	h.t.Helper()
	h.poll(fmt.Sprintf("%s logs %q", unit, substr), within, func() (bool, string) {
		_, ok := h.lastJournal(unit, since, substr)
		return ok, "not yet"
	})
}

// poll calls f every second until it reports true, failing the test with
// f's last state once within has passed.
func (h *infRR) poll(what string, within time.Duration, f func() (bool, string)) {
	h.t.Helper()
	deadline := time.Now().Add(within)
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		ok, state := f()
		if ok {
			return
		}
		if time.Now().After(deadline) {
			h.t.Fatalf("%s: not within %s; last: %s", what, within, state)
		}
		<-tick.C
	}
}

// holdFor checks f every second for d; any non-empty answer fails.
func (h *infRR) holdFor(what string, d time.Duration, f func() string) {
	h.t.Helper()
	end := time.Now().Add(d)
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for time.Now().Before(end) {
		if bad := f(); bad != "" {
			h.t.Fatalf("%s: %s", what, bad)
		}
		<-tick.C
	}
}

// confirmOut runs `carlos inference restore confirm` as root.
func (h *infRR) confirmOut(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, infRRCarlos, append([]string{"inference", "restore", "confirm"}, args...)...)
	var so, se bytes.Buffer
	cmd.Stdout, cmd.Stderr = &so, &se
	if err := cmd.Run(); err != nil {
		return so.String(), fmt.Errorf("%v: %s", err, strings.TrimSpace(se.String()))
	}
	return so.String(), nil
}

// waitPending waits for the gateway to answer restore confirm with a
// pending printout for reason, and returns it.
func (h *infRR) waitPending(reason string) string {
	h.t.Helper()
	var out string
	h.poll("restore pending ("+reason+")", 3*time.Minute, func() (bool, string) {
		o, err := h.confirmOut()
		if err != nil {
			return false, err.Error()
		}
		out = o
		return strings.HasPrefix(o, infRRPendingHeader+reason+"\n"), o
	})
	return out
}

// accept confirms with the printout's fingerprint.
func (h *infRR) accept(what, printout string) {
	h.t.Helper()
	m := infRRAcceptRe.FindStringSubmatch(printout)
	if m == nil {
		h.t.Fatalf("%s: no -accept line in the printout:\n%s", what, printout)
	}
	out, err := h.confirmOut("-accept", m[1])
	if err != nil || strings.TrimSpace(out) != infRRConfirmed {
		h.t.Fatalf("%s: restore confirm -accept: %v %q", what, err, out)
	}
}

// checkLayout holds the printout to the approved layout: its fixed head,
// then its sections in order.
func (h *infRR) checkLayout(what, out, reason string) {
	h.t.Helper()
	lines := strings.Split(out, "\n")
	head := []string{
		infRRPendingHeader + reason,
		infRRServesNothing,
		"",
		"this box       " + h.label,
		"gateway_box    " + h.label + " (the signed object names this box)",
		"",
	}
	for i, w := range head {
		if i >= len(lines) || lines[i] != w {
			h.t.Fatalf("%s: printout line %d is not %q:\n%s", what, i+1, w, out)
		}
	}
	i := len(head)
	for _, re := range infRRLayout {
		for i < len(lines) && !re.MatchString(lines[i]) {
			i++
		}
		if i == len(lines) {
			h.t.Fatalf("%s: the printout has no line matching %s in order:\n%s", what, re, out)
		}
		i++
	}
}

// section is the printout's lines after title, up to the next blank line.
func infRRSection(out, title string) []string {
	lines := strings.Split(out, "\n")
	for i, l := range lines {
		if l != title {
			continue
		}
		var s []string
		for _, r := range lines[i+1:] {
			if r == "" {
				break
			}
			s = append(s, r)
		}
		return s
	}
	return nil
}

// creditCounts reads the account's row of the credits table: restored
// (all time), signed (in the object) and signed but not restored.
func (h *infRR) creditCounts(what, out string) (restored, signed, missing int) {
	h.t.Helper()
	for _, row := range infRRSection(out, "credit ids applied, by account") {
		f := strings.Fields(row)
		if len(f) != 5 || f[0] != infRRAccount {
			continue
		}
		n := make([]int, 0, 3)
		for _, s := range []string{f[1], f[3], f[4]} {
			v, err := strconv.Atoi(s)
			if err != nil {
				h.t.Fatalf("%s: credits row %q: %v", what, row, err)
			}
			n = append(n, v)
		}
		return n[0], n[1], n[2]
	}
	h.t.Fatalf("%s: no credits row for %s:\n%s", what, infRRAccount, out)
	return 0, 0, 0
}

// restoredBalance reads the account's restored balance from the
// balances table.
func (h *infRR) restoredBalance(out, account string) (store.Micro, bool) {
	for _, row := range infRRSection(out, "available balance, by account") {
		f := strings.Fields(row)
		if len(f) < 3 || f[0] != account || f[1] == "none" {
			continue
		}
		m, err := store.ParseMicro(f[1])
		return m, err == nil
	}
	return 0, false
}

func (h *infRR) lastSettlement(what, out string) time.Time {
	h.t.Helper()
	m := infRRRestoredRe.FindStringSubmatch(out)
	if m == nil || m[1] == "none" {
		h.t.Fatalf("%s: the printout shows no last settlement:\n%s", what, out)
	}
	at, err := time.Parse("2006-01-02 15:04:05Z", m[1])
	if err != nil {
		h.t.Fatal(err)
	}
	return at
}

// ---- the gateway's HTTP ---------------------------------------------------

func (h *infRR) models() (int, string, error) {
	req, err := http.NewRequest(http.MethodGet, "http://"+inferencebox.ListenAddr+"/v1/models", nil)
	if err != nil {
		return 0, "", err
	}
	req.Header.Set("Authorization", "Bearer "+h.appKey)
	resp, err := h.client.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b), err
}

func (h *infRR) waitModels(what string) {
	h.t.Helper()
	h.poll(what+": GET /v1/models on "+inferencebox.ListenAddr, 3*time.Minute, func() (bool, string) {
		code, body, err := h.models()
		return err == nil && code == http.StatusOK && strings.Contains(body, `"id":"`+infRRAlias+`"`), fmt.Sprintf("%d %q %v", code, body, err)
	})
}

type infRRStream struct {
	status int
	body   string
	err    error
}

// openStream posts one streamed completion and reads it to its end on
// another goroutine.
func (h *infRR) openStream() <-chan infRRStream {
	ch := make(chan infRRStream, 1)
	go func() {
		body := `{"model":"` + infRRAlias + `","messages":[{"role":"user","content":"hello"}],"stream":true}`
		req, err := http.NewRequest(http.MethodPost, "http://"+inferencebox.ListenAddr+"/v1/chat/completions", strings.NewReader(body))
		if err != nil {
			ch <- infRRStream{err: err}
			return
		}
		req.Header.Set("Authorization", "Bearer "+h.appKey)
		req.Header.Set("Content-Type", "application/json")
		resp, err := h.client.Do(req)
		if err != nil {
			ch <- infRRStream{err: err}
			return
		}
		b, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		ch <- infRRStream{status: resp.StatusCode, body: string(b), err: err}
	}()
	return ch
}

// waitGated waits for the fake to hold the stream.
func (h *infRR) waitGated(what string, res <-chan infRRStream) {
	h.t.Helper()
	select {
	case <-h.fake.Gated():
	case r := <-res:
		h.t.Fatalf("%s: the stream ended before the vendor fake held it: %d %v %q", what, r.status, r.err, r.body)
	case <-time.After(time.Minute):
		h.t.Fatalf("%s: the vendor fake never held the stream", what)
	}
}

// ---- the bucket ----------------------------------------------------------

func infRRHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

func (h *infRR) newCredit() authority.Credit {
	return authority.Credit{ID: infRRHex(16), Account: infRRAccount, Currency: infRRCurrency,
		Amount: infRRCreditAmount, At: time.Now().UTC().Add(-time.Minute).Truncate(time.Second)}
}

// publish signs and writes the next authority object, with c added to
// its credits: one app, one alias at the fake's vendor, eur prices, this
// box as gateway_box.
func (h *infRR) publish(c authority.Credit) {
	t := h.t
	h.credits = append(h.credits, c)
	h.rev++
	now := time.Now().UTC().Truncate(time.Second)
	const version = "2026-12-01.rr"
	o := authority.Object{
		V: 1, Revision: h.rev, SignedAt: now, ExpiresAt: now.Add(authority.Lifetime),
		GatewayBox: h.label,
		Apps:       []authority.App{h.app},
		Aliases: map[string]inference.Alias{infRRAlias: {Name: infRRAlias, Vendor: "openai", Model: "gpt-5-mini",
			InputCap: 128_000, MaxTokensDefault: 4_096, MaxTokensCap: 16_384}},
		Prices: authority.Prices{Version: version, ByAlias: map[string]authority.AliasPrices{infRRAlias: {
			VendorUSD: inference.VendorPrice{Input: 1_000_000, CachedInput: 500_000, Output: 4_000_000},
			Sell: map[string]inference.Price{infRRCurrency: {Version: version,
				Input: 10_000_000, CachedInput: 5_000_000, Output: 30_000_000}},
		}}},
		Accounts: map[string]authority.AccountState{infRRAccount: {Currency: infRRCurrency}},
		Credits:  slices.Clone(h.credits),
	}
	wire, err := authority.Sign(h.priv, o)
	if err != nil {
		t.Fatal(err)
	}
	tag, err := h.st.Put(context.Background(), authority.Key, wire, h.authTag)
	if err != nil {
		t.Fatalf("publish revision %d: %v", h.rev, err)
	}
	h.authTag = tag
}

func (h *infRR) heartbeat() (authority.Heartbeat, error) {
	key := authority.HeartbeatKey(h.label)
	raw, _, err := h.st.Get(context.Background(), key)
	if err != nil {
		return authority.Heartbeat{}, err
	}
	return authority.DecodeHeartbeat(key, raw)
}

// waitFold waits for a heartbeat, written by a serving gateway, that shows
// credit id applied.
func (h *infRR) waitFold(what, id string) authority.Heartbeat {
	h.t.Helper()
	var hb authority.Heartbeat
	h.poll(what+": the heartbeat shows credit "+id+" folded", 4*time.Minute, func() (bool, string) {
		b, err := h.heartbeat()
		if err != nil {
			return false, err.Error()
		}
		hb = b
		ok := slices.Contains(b.CreditsApplied[infRRAccount], id) && !strings.Contains(b.AuthorityError, "restore_pending")
		return ok, fmt.Sprintf("written %s applied %v error %q", b.WrittenAt, b.CreditsApplied, b.AuthorityError)
	})
	return hb
}

type infRRObject struct {
	etag string
	mod  time.Time
}

// replicaObjects lists the replica's prefix with each object's ETag and
// LastModified.
func (h *infRR) replicaObjects() map[string]infRRObject {
	h.t.Helper()
	prefix := inferencebox.ReplicaObjectPrefix()
	p := awss3.NewListObjectsV2Paginator(h.st.Client, &awss3.ListObjectsV2Input{Bucket: aws.String(h.bucket), Prefix: aws.String(prefix)})
	out := map[string]infRRObject{}
	for p.HasMorePages() {
		page, err := p.NextPage(context.Background())
		if err != nil {
			h.t.Fatalf("list %s: %v", prefix, err)
		}
		for _, o := range page.Contents {
			out[aws.ToString(o.Key)] = infRRObject{etag: aws.ToString(o.ETag), mod: aws.ToTime(o.LastModified)}
		}
	}
	return out
}

func infRRNewest(objs map[string]infRRObject) string {
	newest := ""
	for k, o := range objs {
		if newest == "" || o.mod.After(objs[newest].mod) || (o.mod.Equal(objs[newest].mod) && k > newest) {
			newest = k
		}
	}
	return newest
}

func infRRSameObjects(a, b map[string]infRRObject) bool {
	return len(a) == len(b) && !infRRChanged(a, b)
}

// infRRChanged reports an object in after that before did not have, or
// had with another ETag.
func infRRChanged(before, after map[string]infRRObject) bool {
	for k, o := range after {
		if b, ok := before[k]; !ok || b.etag != o.etag {
			return true
		}
	}
	return false
}

// ---- databases -----------------------------------------------------------

// restoreScratch restores the replica, with the replicator's own config,
// to a fresh path in the scratch directory.
func (h *infRR) restoreScratch() (string, error) {
	h.restores++
	p := filepath.Join(h.scratch, fmt.Sprintf("restore-%d.db", h.restores))
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, inferencebox.LitestreamBin, "restore", "-config", h.lsConfig, "-o", p, inferencebox.DBPath)
	cmd.Env = os.Environ()
	for _, k := range []string{"AWS_REGION", "AWS_SHARED_CREDENTIALS_FILE"} {
		if v := h.env[k]; v != "" {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		infRRRemoveDB(p)
		return "", fmt.Errorf("litestream restore: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return p, nil
}

// infRRRemoveDB removes a database and its -wal, -shm and litestream .tmp.
func infRRRemoveDB(p string) {
	for _, s := range []string{"", "-wal", "-shm", ".tmp"} {
		os.Remove(p + s)
	}
}

type infRRFacts struct {
	credits map[string]bool
	marker  string
	seq     int64
}

// facts reads a database's applied credits, marker and write_seq from a
// copy of it (and its -wal), so the original is never opened.
func (h *infRR) facts(path string) infRRFacts {
	t := h.t
	t.Helper()
	dir, err := os.MkdirTemp(h.scratch, "facts-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	cp := filepath.Join(dir, "copy.db")
	for _, s := range []string{"", "-wal"} {
		b, err := os.ReadFile(path + s)
		if errors.Is(err, fs.ErrNotExist) && s != "" {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(cp+s, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	db, err := sql.Open("sqlite", "file:"+cp+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	f := infRRFacts{credits: map[string]bool{}}
	if err := db.QueryRow(`SELECT (SELECT value FROM meta WHERE key = 'home'), (SELECT value FROM meta WHERE key = 'write_seq')`).Scan(&f.marker, &f.seq); err != nil {
		t.Fatalf("facts %s: %v", path, err)
	}
	rows, err := db.Query(`SELECT id FROM credits_applied WHERE refused = ''`)
	if err != nil {
		t.Fatalf("facts %s: %v", path, err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		f.credits[id] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return f
}

// copyOver writes src's bytes into dst's existing inode, so dst keeps its
// owner and mode.
func (h *infRR) copyOver(src, dst string) {
	t := h.t
	before, err := os.Stat(dst)
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(dst, os.O_WRONLY|os.O_TRUNC, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write(b); err != nil {
		t.Fatal(err)
	}
	if err := f.Sync(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(dst)
	if err != nil {
		t.Fatal(err)
	}
	bs, as := before.Sys().(*syscall.Stat_t), after.Sys().(*syscall.Stat_t)
	if bs.Uid != as.Uid || bs.Gid != as.Gid || before.Mode() != after.Mode() {
		t.Fatalf("copy over %s changed its owner or mode", dst)
	}
}
