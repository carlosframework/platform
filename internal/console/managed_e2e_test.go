package console

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/compute"
	"github.com/carlosframework/platform/internal/fleetstore"
	"github.com/carlosframework/platform/internal/managedboot"
	"github.com/carlosframework/platform/internal/objstore"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/status"
)

func managedE2E(t *testing.T, n int, disconnect ...bool) (*Server, *compute.Fake, time.Time) {
	t.Helper()
	s := managedAPIFixture(t)
	s.cfg.TunnelHost = "tunnel.example.com"
	setManagedHistory(t, s, provision.HostsState{Mode: provision.HostsModeIncomplete})
	if s.cfg.Key == nil {
		pub, priv, err := ed25519.GenerateKey(nil)
		if err != nil {
			t.Fatal(err)
		}
		s.cfg.Key, s.cfg.ReleasePub = priv, pub
	}
	readyStable(t, s, "v0.34.0")
	s.managed.snapshot.Config.Ceiling = 200
	s.managedExtra = readyExtras{managedCheck{State: "pass"}, managedCheck{State: "pass"}}
	body := managedAPIBody("a", n)
	preview := managedAPICall(s, "plan", "abc", "", strings.Replace(body, `"managed":true`, `"kind":"create"`, 1))
	if preview.Code != 200 {
		t.Fatal(preview.Code, preview.Body)
	}
	var plan fleetShowPlan
	if err := json.Unmarshal(preview.Body.Bytes(), &plan); err != nil {
		t.Fatal(err)
	}
	var out fleetShowReply
	if len(disconnect) > 0 && disconnect[0] {
		r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.SetPathValue("account", "abc")
		r = r.WithContext(context.WithValue(r.Context(), cliRouteKey{}, Principal{Kind: PrincipalUser, Address: "member@example.com"}))
		s.handleAPIFleetNew(&enrolLostWriter{header: make(http.Header)}, r)
		out = managedAPIReply(t, managedAPICall(s, "show", "abc", "production", ""))
	} else {
		out = managedAPIReply(t, managedAPICall(s, "create", "abc", "", body))
	}
	if out.Operation == nil || !reflect.DeepEqual(plan, *out.Operation.Plan) {
		t.Fatal("preview/reservation mismatch")
	}
	return s, s.cfg.ManagedCompute.(*compute.Fake), time.Now().UTC()
}
func e2eBoxes(t *testing.T, s *Server) []managedBox {
	t.Helper()
	_, bs, err := s.store.ManagedFleet(context.Background(), "abc", "production")
	if err != nil {
		t.Fatal(err)
	}
	return bs
}
func e2ePass(t *testing.T, s *Server, now time.Time) {
	t.Helper()
	if err := s.RunManagedFleetsPass(context.Background(), now); err != nil {
		t.Fatal(err)
	}
}
func e2eEnrol(t *testing.T, s *Server, b managedBox) managedEnrolReply {
	t.Helper()
	key, _, err := openManagedEnrolKey(s.cfg.AlertSealKeyPath)
	if err != nil {
		t.Fatal(err)
	}
	token, _ := deriveManagedEnrolToken(key, b.ClientToken)
	w := enrolHTTP(s, enrolBody(token))
	if w.Code != 200 {
		t.Fatalf("enrol %s: %d %s", b.Label, w.Code, w.Body)
	}
	var reply managedEnrolReply
	if err = json.Unmarshal(w.Body.Bytes(), &reply); err != nil {
		t.Fatal(err)
	}
	if !reply.Joining || reply.Fleet != b.Fleet || reply.Label != b.Label {
		t.Fatal("wrong enrolment identity")
	}
	if again := enrolHTTP(s, enrolBody(token)); again.Code != 403 {
		t.Fatal("replayed enrolment", again.Code)
	}
	return reply
}
func e2eReady(t *testing.T, s *Server, now time.Time) {
	t.Helper()
	for _, b := range e2eBoxes(t, s) {
		if b.State == "enrolled" {
			readyBeat(t, s, b, status.Box{Label: b.Label, GeneratedAt: now, Metrics: &status.BoxMetrics{Release: "v0.34.0", RootfsReady: true}})
		}
	}
	e2ePass(t, s, now)
	e2ePass(t, s, now.Add(10*time.Second))
}

// This models the deferred box contract only. Console readiness and persistence
// are real; production bootstrap and workload enforcement are not exercised.
type joiningFakeBox struct {
	marker           string
	fleet, label, op string
	pub              ed25519.PublicKey
}

func (b joiningFakeBox) reconcile(raw []byte) []string {
	if _, err := os.Stat(b.marker); err == nil {
		if _, err := managedboot.VerifyReady(b.pub, raw, managedboot.Identity{Fleet: b.fleet, Label: b.label, Op: b.op}); err != nil {
			return nil
		}
		if os.Remove(b.marker) != nil {
			return nil
		}
	}
	return []string{"labelled", "unlabelled", "static"}
}
func TestManagedFleetFakeEndToEnd(t *testing.T) {
	s, p, now := managedE2E(t, 3)
	e2ePass(t, s, now)
	locals := map[string]joiningFakeBox{}
	for _, b := range e2eBoxes(t, s) {
		e2eEnrol(t, s, b)
		marker := filepath.Join(t.TempDir(), "joining")
		if err := os.WriteFile(marker, []byte("joining"), 0600); err != nil {
			t.Fatal(err)
		}
		locals[b.Label] = joiningFakeBox{marker, b.Fleet, b.Label, b.OpID, s.cfg.ReleasePub}
		for _, raw := range []string{"", `{`, `{"fleet":"wrong","label":"box-1","op":"op","ready_at":"2026-11-01T00:00:00Z"}`, `{"fleet":"production","label":"wrong","op":"op","ready_at":"2026-11-01T00:00:00Z"}`} {
			rebooted := joiningFakeBox{marker, b.Fleet, b.Label, b.OpID, s.cfg.ReleasePub}
			if len(rebooted.reconcile([]byte(raw))) != 0 {
				t.Fatal("joining box started work")
			}
			if _, err := os.Stat(marker); err != nil {
				t.Fatal("lost marker", err)
			}
		}
	}
	e2eReady(t, s, now.Add(time.Minute))
	for _, b := range e2eBoxes(t, s) {
		if b.State != "ready" || len(b.Checks) != 6 {
			t.Fatalf("not ready: %+v", b)
		}
		for name, c := range b.Checks {
			if c.State != "pass" {
				t.Fatal(name, c)
			}
		}
		raw, _, err := s.cfg.Releases.Get(context.Background(), managedReadyKey(b))
		if err != nil {
			t.Fatal(err)
		}
		if got := locals[b.Label].reconcile(raw); len(got) != 3 {
			t.Fatal("ready box cannot reconcile", got)
		}
		if got := locals[b.Label].reconcile(nil); len(got) != 3 {
			t.Fatal("ready box depends on object polling")
		}
	}
	out := managedAPIReply(t, managedAPICall(s, "show", "abc", "production", ""))
	if out.Operation.State != "done" || len(out.Boxes) != 3 {
		t.Fatalf("show: %+v", out)
	}
	resources, err := p.ListDeployment(context.Background(), "eu-west-1", s.cfg.ManagedDeployment)
	if err != nil || len(resources) != 3 || p.Calls()["Launch"] != 3 {
		t.Fatal("untracked resources", resources, err)
	}
	for _, r := range resources {
		found := false
		for _, b := range e2eBoxes(t, s) {
			found = found || b.CloudID == r.CloudID
		}
		if !found {
			t.Fatal("untracked", r.CloudID)
		}
	}
}

type crashLaunch struct {
	*compute.Fake
	close func() error
}

func (p *crashLaunch) Launch(ctx context.Context, spec compute.LaunchSpec) (compute.Instance, error) {
	i, err := p.Fake.Launch(ctx, spec)
	if err == nil {
		if e := p.close(); e != nil {
			return i, e
		}
	}
	return i, err
}
func TestManagedFailureMatrix(t *testing.T) {
	t.Run("restart", func(t *testing.T) {
		s, p, now := managedE2E(t, 1)
		var seq int
		var name, path string
		if err := s.store.db.QueryRow(`PRAGMA database_list`).Scan(&seq, &name, &path); err != nil {
			t.Fatal(err)
		}
		s.cfg.ManagedCompute = &crashLaunch{p, s.store.Close}
		if err := s.RunManagedFleetsPass(context.Background(), now); err == nil {
			t.Fatal("crash did not interrupt persistence")
		}
		db, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		cfg := s.cfg
		cfg.ManagedCompute = p
		s = &Server{store: db, cfg: cfg, cli: newCLILimits(), managedExtra: readyExtras{managedCheck{State: "pass"}, managedCheck{State: "pass"}}}
		db.managedRegistry = managedRegistryPath(cfg.Registry)
		e2ePass(t, s, now.Add(10*time.Second))
		b := e2eBoxes(t, s)[0]
		if b.CloudID == "" || p.Calls()["Launch"] != 1 || p.Calls()["Find"] != 1 {
			t.Fatal("duplicate launch", p.Calls())
		}
		e2eEnrol(t, s, b)
		e2eReady(t, s, now.Add(time.Minute))
		if e2eBoxes(t, s)[0].State != "ready" {
			t.Fatal("recovery did not finish")
		}
	})
	t.Run("ambiguous", func(t *testing.T) {
		s, p, now := managedE2E(t, 3)
		p.LoseLaunchResponse = true
		e2ePass(t, s, now)
		e2ePass(t, s, now.Add(10*time.Second))
		for _, b := range e2eBoxes(t, s) {
			if b.CloudID == "" {
				t.Fatal("missing recovered identity")
			}
			e2eEnrol(t, s, b)
		}
		e2eReady(t, s, now.Add(time.Minute))
		if p.Calls()["Launch"] != 3 || p.Calls()["Find"] != 3 {
			t.Fatal(p.Calls())
		}
	})
	t.Run("interrupted_create", func(t *testing.T) {
		s, p, now := managedE2E(t, 3, true)
		// The response writer disconnected after commit. No client drives the worker.
		e2ePass(t, s, now)
		for _, b := range e2eBoxes(t, s) {
			e2eEnrol(t, s, b)
		}
		e2eReady(t, s, now.Add(time.Minute))
		retry := managedAPIReply(t, managedAPICall(s, "create", "abc", "", managedAPIBody("a", 3)))
		if retry.Operation.State != "done" || p.Calls()["Launch"] != 3 {
			t.Fatal("retry bought capacity")
		}
	})
	t.Run("retry", func(t *testing.T) {
		s, p, now := managedE2E(t, 3)
		var wg sync.WaitGroup
		replies := make(chan *httptest.ResponseRecorder, 3)
		for i := 0; i < 3; i++ {
			wg.Add(1)
			go func() { defer wg.Done(); replies <- managedAPICall(s, "create", "abc", "", managedAPIBody("a", 3)) }()
		}
		wg.Wait()
		close(replies)
		id := ""
		for w := range replies {
			out := managedAPIReply(t, w)
			if id != "" && id != out.Operation.ID {
				t.Fatal("multiple operations")
			}
			id = out.Operation.ID
		}
		e2ePass(t, s, now)
		if p.Calls()["Launch"] != 3 {
			t.Fatal(p.Calls())
		}
	})
	t.Run("partial_capacity", func(t *testing.T) {
		s, p, now := managedE2E(t, 3)
		p.FailLaunchNumber = 2
		p.FailLaunch = compute.ErrLaunchRejected
		e2ePass(t, s, now)
		for _, b := range e2eBoxes(t, s) {
			if b.CloudID != "" {
				e2eEnrol(t, s, b)
			}
		}
		e2eReady(t, s, now.Add(time.Minute))
		e2ePass(t, s, now.Add(21*time.Minute))
		out := managedAPIReply(t, managedAPICall(s, "show", "abc", "production", ""))
		if out.Operation.State != "done" || out.Operation.Outcome != "failed" {
			t.Fatal("missing partial failure", out.Operation)
		}
		ready := 0
		for _, b := range e2eBoxes(t, s) {
			if b.State == "ready" {
				ready++
			}
		}
		if ready != 2 || p.Calls()["Terminate"] != 0 {
			t.Fatal("lost ready siblings", ready, p.Calls())
		}
	})
	t.Run("quota", TestManagedQuotaAcrossAccounts)
	t.Run("account_quota", TestManagedAccountQuota)
	t.Run("cleanup_quota", TestManagedPartialFailureSiblings)
	t.Run("closed_publication", TestManagedPublishDeadline)
}

func TestManagedFleetCredentialsIntegration(t *testing.T) {
	s, _, now := managedE2E(t, 3)
	spy := &managedStorageSpy{Fake: s.cfg.ManagedStorage.(*fleetstore.Fake)}
	s.cfg.ManagedStorage = spy
	e2ePass(t, s, now)
	rotations := spy.rotations
	var secret []byte
	var id string
	for _, b := range e2eBoxes(t, s) {
		r := e2eEnrol(t, s, b)
		if id != "" && (id != r.Credentials.ID || !reflect.DeepEqual(secret, r.Credentials.Secret)) {
			t.Fatal("credentials not reused")
		}
		id = r.Credentials.ID
		secret = r.Credentials.Secret
	}
	if id == "" || len(secret) == 0 || spy.rotations != rotations {
		t.Fatal("enrolment minted credentials")
	}
}

func e2ePage(t *testing.T, s *Server) []byte {
	t.Helper()
	reg, err := openRegistry(s.cfg.Registry)
	if err != nil {
		t.Fatal(err)
	}
	fleet, err := reg.GetFleet("production")
	if err != nil {
		t.Fatal(err)
	}
	acct, err := s.store.AccountBySqid("abc")
	if err != nil {
		t.Fatal(err)
	}
	boxes, apps, warn := s.loadFleetPage(context.Background(), reg, acct, fleet)
	if warn != "" {
		t.Fatal(warn)
	}
	w := httptest.NewRecorder()
	s.render(w, 200, "fleetdetail", page{Account: acct, FleetDetail: fleet, FleetBoxes: boxes, FleetApps: apps})
	if w.Code != 200 {
		t.Fatal("page render", w.Code)
	}
	return w.Body.Bytes()
}
func TestManagedSecretSurfaces(t *testing.T) {
	s, _, now := managedE2E(t, 3)
	var logs bytes.Buffer
	old := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(old)
	e2ePass(t, s, now)
	var secrets [][]byte
	for _, b := range e2eBoxes(t, s) {
		key, _, err := openManagedEnrolKey(s.cfg.AlertSealKeyPath)
		if err != nil {
			t.Fatal(err)
		}
		token, _ := deriveManagedEnrolToken(key, b.ClientToken)
		reply := e2eEnrol(t, s, b)
		secrets = append(secrets, []byte(token), []byte(reply.TunnelToken), reply.Credentials.Secret, []byte(base64.StdEncoding.EncodeToString(reply.Credentials.Secret)))
	}
	surfaces := [][]byte{managedAPICall(s, "show", "abc", "production", "").Body.Bytes(), e2ePage(t, s)}
	var seq int
	var name, path string
	if err := s.store.db.QueryRow(`PRAGMA database_list`).Scan(&seq, &name, &path); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{path, path + "-wal", path + "-shm"} {
		raw, err := os.ReadFile(p)
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		surfaces = append(surfaces, raw)
	}
	for _, b := range e2eBoxes(t, s) {
		raw, err := json.Marshal(b)
		if err != nil {
			t.Fatal(err)
		}
		surfaces = append(surfaces, raw)
	}
	surfaces = append(surfaces, logs.Bytes())
	for _, secret := range secrets {
		if len(secret) == 0 {
			t.Fatal("empty secret")
		}
		for i, raw := range surfaces {
			if bytes.Contains(raw, secret) {
				t.Fatalf("secret in surface %d", i)
			}
		}
	}
}

// managedProductionSources yields every non-test Go file in the module
// outside the AWS adapter package itself.
func managedProductionSources(t *testing.T, visit func(path string, src []byte)) {
	t.Helper()
	root := filepath.Join("..", "..")
	adapter := filepath.Join(root, "internal", "awsmanaged")
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", "node_modules", "testdata", "vendor":
				return filepath.SkipDir
			}
			if path == adapter {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		visit(path, src)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// managedAppStorePolicies pins object storage's per-user inline policy, the
// one part of the app-store effective policy built in Go. The slice changes
// no objstore source; the region-host tofu tests pin the host and boundary
// halves byte for byte. Media conversion (spec §5.6) added
// s3:AbortMultipartUpload and s3:ListMultipartUploadParts to the object
// Allow, on the store's own objects; nothing managed fleets build moved.
// Store versioning (spec 2026-11-22) added the two unconditional history
// Denys after the anti-forgery pair, on every store.
var managedAppStorePolicies = []string{
	`{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":["s3:ListBucket"],"Resource":"arn:aws:s3:::carlos-store-shop-0123"},{"Effect":"Allow","Action":["s3:GetObject","s3:PutObject","s3:DeleteObject","s3:GetObjectTagging","s3:AbortMultipartUpload","s3:ListMultipartUploadParts"],"Resource":"arn:aws:s3:::carlos-store-shop-0123/*"},{"Effect":"Deny","Action":["s3:PutObjectTagging","s3:DeleteObjectTagging","s3:PutObjectVersionTagging","s3:DeleteObjectVersionTagging"],"Resource":"arn:aws:s3:::carlos-store-shop-0123/*"},{"Effect":"Deny","Action":["s3:PutObject"],"Resource":"arn:aws:s3:::carlos-store-shop-0123/*","Condition":{"ForAnyValue:StringEquals":{"s3:RequestObjectTagKeys":["carlos-scan","carlos-scan-version","carlos-scan-at"]}}},{"Effect":"Deny","Action":["s3:DeleteObjectVersion","s3:PutObjectRetention","s3:PutObjectLegalHold","s3:BypassGovernanceRetention"],"Resource":"arn:aws:s3:::carlos-store-shop-0123/*"},{"Effect":"Deny","Action":["s3:PutBucketVersioning","s3:PutLifecycleConfiguration","s3:PutBucketPolicy","s3:DeleteBucketPolicy","s3:PutBucketObjectLockConfiguration","s3:PutReplicationConfiguration","s3:DeleteBucket"],"Resource":"arn:aws:s3:::carlos-store-shop-0123"}]}`,
	`{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":["s3:ListBucket"],"Resource":"arn:aws:s3:::carlos-store-shop-0123"},{"Effect":"Allow","Action":["s3:GetObject","s3:PutObject","s3:DeleteObject","s3:GetObjectTagging","s3:AbortMultipartUpload","s3:ListMultipartUploadParts"],"Resource":"arn:aws:s3:::carlos-store-shop-0123/*"},{"Effect":"Deny","Action":["s3:PutObjectTagging","s3:DeleteObjectTagging","s3:PutObjectVersionTagging","s3:DeleteObjectVersionTagging"],"Resource":"arn:aws:s3:::carlos-store-shop-0123/*"},{"Effect":"Deny","Action":["s3:PutObject"],"Resource":"arn:aws:s3:::carlos-store-shop-0123/*","Condition":{"ForAnyValue:StringEquals":{"s3:RequestObjectTagKeys":["carlos-scan","carlos-scan-version","carlos-scan-at"]}}},{"Effect":"Deny","Action":["s3:DeleteObjectVersion","s3:PutObjectRetention","s3:PutObjectLegalHold","s3:BypassGovernanceRetention"],"Resource":"arn:aws:s3:::carlos-store-shop-0123/*"},{"Effect":"Deny","Action":["s3:PutBucketVersioning","s3:PutLifecycleConfiguration","s3:PutBucketPolicy","s3:DeleteBucketPolicy","s3:PutBucketObjectLockConfiguration","s3:PutReplicationConfiguration","s3:DeleteBucket"],"Resource":"arn:aws:s3:::carlos-store-shop-0123"},{"Effect":"Deny","Action":["s3:GetObject"],"Resource":"arn:aws:s3:::carlos-store-shop-0123/*","Condition":{"StringEquals":{"s3:ExistingObjectTag/carlos-scan":"infected"}}}]}`,
	`{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":["s3:ListBucket"],"Resource":"arn:aws:s3:::carlos-store-shop-0123"},{"Effect":"Allow","Action":["s3:GetObject","s3:PutObject","s3:DeleteObject","s3:GetObjectTagging","s3:AbortMultipartUpload","s3:ListMultipartUploadParts"],"Resource":"arn:aws:s3:::carlos-store-shop-0123/*"},{"Effect":"Deny","Action":["s3:PutObjectTagging","s3:DeleteObjectTagging","s3:PutObjectVersionTagging","s3:DeleteObjectVersionTagging"],"Resource":"arn:aws:s3:::carlos-store-shop-0123/*"},{"Effect":"Deny","Action":["s3:PutObject"],"Resource":"arn:aws:s3:::carlos-store-shop-0123/*","Condition":{"ForAnyValue:StringEquals":{"s3:RequestObjectTagKeys":["carlos-scan","carlos-scan-version","carlos-scan-at"]}}},{"Effect":"Deny","Action":["s3:DeleteObjectVersion","s3:PutObjectRetention","s3:PutObjectLegalHold","s3:BypassGovernanceRetention"],"Resource":"arn:aws:s3:::carlos-store-shop-0123/*"},{"Effect":"Deny","Action":["s3:PutBucketVersioning","s3:PutLifecycleConfiguration","s3:PutBucketPolicy","s3:DeleteBucketPolicy","s3:PutBucketObjectLockConfiguration","s3:PutReplicationConfiguration","s3:DeleteBucket"],"Resource":"arn:aws:s3:::carlos-store-shop-0123"},{"Effect":"Deny","Action":["s3:PutObject"],"Resource":"arn:aws:s3:::carlos-store-shop-0123/*"}]}`,
}

// TestManaged2B1Disabled: 2b-1 ships off. Production wires providers in
// exactly one place, the console's opt-in (2b-2 Task 6), off or missing
// providers refuse new work, reserved work stays recoverable with injected
// fakes, a host-claim console refuses everything managed, and BYO fleets and
// app stores behave the same either way.
func TestManaged2B1Disabled(t *testing.T) {
	t.Run("no production providers", func(t *testing.T) {
		files := 0
		// The one wiring site: cmd/console/main.go assigns both providers
		// from managedProvidersFromEnv, which is nil unless opted in.
		wiring, err := filepath.Abs("../../cmd/console/main.go")
		if err != nil {
			t.Fatal(err)
		}
		wired := 0
		managedProductionSources(t, func(path string, src []byte) {
			files++
			if abs, _ := filepath.Abs(path); abs == wiring {
				f, err := parser.ParseFile(token.NewFileSet(), path, src, 0)
				if err != nil {
					t.Fatal(err)
				}
				if bytes.Contains(src, []byte("NewFake")) {
					t.Errorf("%s names a fake provider", path)
				}
				ast.Inspect(f, func(n ast.Node) bool {
					if kv, ok := n.(*ast.KeyValueExpr); ok {
						if id, ok := kv.Key.(*ast.Ident); ok && (id.Name == "ManagedCompute" || id.Name == "ManagedStorage") {
							t.Errorf("%s sets a managed provider in a literal", path)
						}
						return true
					}
					a, ok := n.(*ast.AssignStmt)
					if !ok {
						return true
					}
					for _, lhs := range a.Lhs {
						sel, ok := lhs.(*ast.SelectorExpr)
						if !ok || (sel.Sel.Name != "ManagedCompute" && sel.Sel.Name != "ManagedStorage") {
							continue
						}
						wired++
						var fun ast.Expr
						if call, ok := a.Rhs[0].(*ast.CallExpr); ok && len(a.Rhs) == 1 {
							fun = call.Fun
						}
						if id, ok := fun.(*ast.Ident); !ok || id.Name != "managedProvidersFromEnv" {
							t.Errorf("%s assigns a managed provider other than from managedProvidersFromEnv", path)
						}
					}
					return true
				})
				return
			}
			if bytes.Contains(src, []byte("internal/awsmanaged")) {
				f, err := parser.ParseFile(token.NewFileSet(), path, src, parser.ImportsOnly)
				if err != nil {
					t.Fatal(err)
				}
				for _, imp := range f.Imports {
					if strings.Trim(imp.Path.Value, `"`) == "github.com/carlosframework/platform/internal/awsmanaged" {
						t.Errorf("%s imports the AWS adapters", path)
					}
				}
			}
			if !bytes.Contains(src, []byte("ManagedCompute")) && !bytes.Contains(src, []byte("ManagedStorage")) {
				return
			}
			f, err := parser.ParseFile(token.NewFileSet(), path, src, 0)
			if err != nil {
				t.Fatal(err)
			}
			named := func(e ast.Expr) bool {
				var name string
				switch v := e.(type) {
				case *ast.Ident:
					name = v.Name
				case *ast.SelectorExpr:
					name = v.Sel.Name
				}
				return name == "ManagedCompute" || name == "ManagedStorage"
			}
			ast.Inspect(f, func(n ast.Node) bool {
				switch v := n.(type) {
				case *ast.KeyValueExpr:
					if named(v.Key) {
						t.Errorf("%s sets a managed provider", path)
					}
				case *ast.AssignStmt:
					for _, lhs := range v.Lhs {
						if named(lhs) {
							t.Errorf("%s assigns a managed provider", path)
						}
					}
				}
				return true
			})
		})
		if files < 1000 {
			t.Fatalf("scanned only %d files", files)
		}
		if wired != 2 {
			t.Fatalf("the console's opt-in wires %d providers, want 2", wired)
		}
		var zero managedConfig
		if zero.Enabled || (Config{}).ManagedCompute != nil || (Config{}).ManagedStorage != nil {
			t.Fatal("managed fleets on by default")
		}
	})

	t.Run("off refuses new reservations", func(t *testing.T) {
		for _, mode := range []string{"no-config", "disabled", "no-compute", "no-storage"} {
			t.Run(mode, func(t *testing.T) {
				s := managedAPIFixture(t)
				switch mode {
				case "no-config":
					s.managed.snapshot = managedConfigSnapshot{}
				case "disabled":
					s.managed.snapshot.Config.Enabled = false
				case "no-compute":
					s.cfg.ManagedCompute = nil
				case "no-storage":
					s.cfg.ManagedStorage = nil
				}
				for _, door := range []string{"plan", "create"} {
					body := managedAPIBody("a", 2)
					if door == "plan" {
						body = strings.Replace(body, `"managed":true`, `"kind":"create"`, 1)
					}
					if w := managedAPICall(s, door, "abc", "", body); w.Code < 400 {
						t.Fatalf("%s admitted: %d %s", door, w.Code, w.Body)
					}
				}
				if managedCount(t, s, `SELECT count(*) FROM managed_ops`) != 0 || managedCount(t, s, `SELECT count(*) FROM managed_boxes`) != 0 {
					t.Fatal("reserved while off")
				}
				reg, _ := openRegistry(s.cfg.Registry)
				if f, _ := reg.GetFleet("production"); f != nil {
					t.Fatal("claimed the fleet name while off")
				}
			})
		}
	})

	t.Run("frozen operations stay recoverable", func(t *testing.T) {
		s, p, now := managedE2E(t, 2)
		p.LoseLaunchResponse = true
		e2ePass(t, s, now)
		p.LoseLaunchResponse = false
		// Admission is switched off, the ceiling cut below what is held,
		// and the compute provider removed.
		s.managed.snapshot.Config.Enabled = false
		s.managed.snapshot.Config.Ceiling = 1
		s = restartManagedAPI(t, s)
		s.cfg.ManagedCompute = nil
		managedWokenPass(t, s, now.Add(10*time.Second))
		for _, b := range e2eBoxes(t, s) {
			if b.State != "launching" || b.CloudID != "" {
				t.Fatalf("missing provider changed reserved work: %+v", b)
			}
		}
		if managedHeld(t, s) != 2 || p.Calls()["Terminate"] != 0 {
			t.Fatal("missing provider released or terminated reserved work")
		}
		if w := managedAPICall(s, "add", "abc", "production", `{"boxes":1,"request_id":"bbbbbbbbbbbbbbbbbbbbbb"}`); w.Code < 400 {
			t.Fatalf("add admitted while off: %d %s", w.Code, w.Body)
		}
		// Injected again, the provider recovers the same instances under
		// the frozen launch, and the operation completes while still off.
		s.cfg.ManagedCompute = p
		managedWokenPass(t, s, now.Add(20*time.Second))
		for _, b := range e2eBoxes(t, s) {
			if b.CloudID == "" {
				t.Fatalf("not recovered: %+v", b)
			}
			e2eEnrol(t, s, b)
		}
		e2eReady(t, s, now.Add(time.Minute))
		out := managedAPIReply(t, managedAPICall(s, "show", "abc", "production", ""))
		if out.Operation.State != "done" || out.Operation.Outcome != "success" || p.Calls()["Launch"] != 2 {
			t.Fatalf("frozen operation: %+v %v", out.Operation, p.Calls())
		}
		if w := managedAPICall(s, "add", "abc", "production", `{"boxes":1,"request_id":"cccccccccccccccccccccc"}`); w.Code < 400 {
			t.Fatalf("add admitted while off: %d %s", w.Code, w.Body)
		}
		if managedHeld(t, s) != 2 {
			t.Fatal("held quota changed")
		}
	})

	t.Run("host claim", func(t *testing.T) {
		s, p, now := managedE2E(t, 1)
		s.cfg.HostClaim = true
		if err := s.RunManagedFleetsPass(context.Background(), now); !errors.Is(err, errManagedHostClaim) {
			t.Fatalf("host-claim pass: %v", err)
		}
		for _, door := range []string{"create", "plan"} {
			body := managedAPIBody("b", 1)
			if door == "plan" {
				body = strings.Replace(body, `"managed":true`, `"kind":"create"`, 1)
			}
			if w := managedAPICall(s, door, "abc", "", body); w.Code != 409 || !strings.Contains(w.Body.String(), errManagedHostClaim.Error()) {
				t.Fatalf("host-claim %s: %d %s", door, w.Code, w.Body)
			}
		}
		if w := managedAPICall(s, "add", "abc", "production", `{"boxes":1,"request_id":"bbbbbbbbbbbbbbbbbbbbbb"}`); w.Code != 409 {
			t.Fatalf("host-claim add: %d %s", w.Code, w.Body)
		}
		if w := enrolHTTP(s, enrolBody(strings.Repeat("a", 64))); w.Code != 409 {
			t.Fatalf("host-claim enrolment: %d %s", w.Code, w.Body)
		}
		if len(p.Calls()) != 0 || managedCount(t, s, `SELECT count(*) FROM managed_ops`) != 1 {
			t.Fatal("host-claim console reached a provider or reserved", p.Calls())
		}
		s.cfg.HostClaim = false
		e2ePass(t, s, now)
		if p.Calls()["Launch"] != 1 {
			t.Fatal("reserved work lost across host claim", p.Calls())
		}
	})

	t.Run("byo unchanged", func(t *testing.T) {
		var replies []string
		for _, on := range []bool{true, false} {
			s := managedAPIFixture(t)
			if !on {
				s.managed.snapshot = managedConfigSnapshot{}
				s.cfg.ManagedCompute, s.cfg.ManagedStorage = nil, nil
			}
			created := managedAPICall(s, "create", "abc", "", `{"name":"edge","bucket":"byo-bucket-example"}`)
			shown := managedAPICall(s, "show", "abc", "edge", "")
			if created.Code >= 300 || shown.Code != 200 {
				t.Fatalf("BYO (managed on=%v): %d %s / %d %s", on, created.Code, created.Body, shown.Code, shown.Body)
			}
			if strings.Contains(shown.Body.String(), "credential_") || strings.Contains(shown.Body.String(), `"operation"`) || strings.Contains(shown.Body.String(), `"managed":true`) {
				t.Fatalf("BYO show carries managed fields: %s", shown.Body)
			}
			replies = append(replies, fmt.Sprint(created.Code, created.Body.String(), shown.Body.String()))
			if managedCount(t, s, `SELECT count(*) FROM managed_ops`) != 0 {
				t.Fatal("BYO create reserved managed work")
			}
		}
		if replies[0] != replies[1] {
			t.Fatalf("BYO behaviour depends on managed fleets:\n%s\n%s", replies[0], replies[1])
		}
	})

	t.Run("app store policy unchanged", func(t *testing.T) {
		p := objstore.NewMemProvisioner("eu-west-1")
		for i, v := range []struct {
			deny *objstore.DenyTag
			mode objstore.DenyMode
		}{{nil, objstore.DenyNone}, {&objstore.DenyTag{Key: objstore.TagVerdict, Value: "infected"}, objstore.DenyNone}, {nil, objstore.DenyWrites}} {
			user := fmt.Sprintf("store-user-%d", i)
			if _, err := p.EnsureUser(context.Background(), user, "/carlos-store/", "arn:aws:s3:::carlos-store-shop-0123", v.deny, v.mode); err != nil {
				t.Fatal(err)
			}
			if got := p.PolicyFor(user); got != managedAppStorePolicies[i] {
				t.Errorf("app store policy %d changed:\n%s", i, got)
			}
		}
	})
}

// managedSecretStorage fails, while fail is set, with provider text that
// carries secrets, as an SDK error can echo them.
type managedSecretStorage struct {
	*fleetstore.Fake
	fail string
}

func (p *managedSecretStorage) EnsureFleetStorage(ctx context.Context, fleet, region string) (fleetstore.FleetStorage, error) {
	if p.fail != "" {
		return fleetstore.FleetStorage{}, errors.New("provider said: " + p.fail)
	}
	return p.Fake.EnsureFleetStorage(ctx, fleet, region)
}
func (p *managedSecretStorage) RotateFleetCredentials(ctx context.Context, fleet, keep string, delivered []string) (fleetstore.Credentials, error) {
	if p.fail != "" {
		return fleetstore.Credentials{}, errors.New("provider said: " + p.fail)
	}
	return p.Fake.RotateFleetCredentials(ctx, fleet, keep, delivered)
}

// TestManaged2B1SecretSurfaces is the console half of the slice's secret
// proof (the adapter half is awsmanaged's TestAWSManagedSecretSurfaces):
// provider errors that echo secrets, enrolment tokens, tunnel tokens and
// every minted secret stay out of persisted progress, show, the fleet page,
// refusals and logs; the enrolled credential stays exactly id/secret.
func TestManaged2B1SecretSurfaces(t *testing.T) {
	const providerSecret = "provider-SENTINEL-9b1e wJalrSECRETSENTINEL -----BEGIN PRIVATE KEY-----PRIVSENTINEL"
	var logs bytes.Buffer
	old := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(old)
	ctx := context.Background()
	s, p, now := managedE2E(t, 2)
	storage := &managedSecretStorage{Fake: s.cfg.ManagedStorage.(*fleetstore.Fake), fail: providerSecret}
	s.cfg.ManagedStorage = storage
	launches, finds := 0, 0
	s.cfg.ManagedCompute = &managedComputeScript{Fake: p,
		launch: func(ctx context.Context, spec compute.LaunchSpec) (compute.Instance, error) {
			if launches++; launches == 1 {
				return compute.Instance{}, errors.New("provider said: " + providerSecret)
			}
			return p.Launch(ctx, spec)
		},
		find: func(ctx context.Context, region string, id compute.Identity) ([]compute.Instance, error) {
			if finds++; finds == 1 {
				return nil, errors.New("provider said: " + providerSecret)
			}
			return p.Find(ctx, region, id)
		},
	}
	// Preparation fails with provider text, then succeeds; the first launch
	// and the discovery after it fail the same way before recovering.
	// Enrolment runs on the wall clock, so the passes do too.
	s.wakeManagedFleets()
	_ = s.RunManagedFleetsPass(ctx, now)
	storage.fail = ""
	for i := 1; i <= 12; i++ {
		s.wakeManagedFleets()
		_ = s.RunManagedFleetsPass(ctx, time.Now().UTC())
		done := true
		for _, b := range e2eBoxes(t, s) {
			done = done && b.CloudID != ""
		}
		if done {
			break
		}
	}
	var secrets [][]byte
	keep := ""
	for _, b := range e2eBoxes(t, s) {
		if b.CloudID == "" {
			t.Fatalf("not launched: %+v", b)
		}
		key, _, err := openManagedEnrolKey(s.cfg.AlertSealKeyPath)
		if err != nil {
			t.Fatal(err)
		}
		token, _ := deriveManagedEnrolToken(key, b.ClientToken)
		w := enrolHTTP(s, enrolBody(token))
		if w.Code != 200 {
			t.Fatalf("enrol: %d %s", w.Code, w.Body)
		}
		var raw struct {
			Credentials map[string]json.RawMessage `json:"credentials"`
		}
		var reply managedEnrolReply
		if json.Unmarshal(w.Body.Bytes(), &raw) != nil || json.Unmarshal(w.Body.Bytes(), &reply) != nil {
			t.Fatal("enrol reply")
		}
		if len(raw.Credentials) != 2 || raw.Credentials["id"] == nil || raw.Credentials["secret"] == nil {
			t.Fatalf("enrolled credential shape: %s", w.Body)
		}
		keep = reply.Credentials.ID
		secrets = append(secrets, []byte(token), []byte(reply.TunnelToken), reply.Credentials.Secret, []byte(base64.StdEncoding.EncodeToString(reply.Credentials.Secret)))
	}
	e2eReady(t, s, time.Now().UTC().Add(time.Minute))
	// Both boxes published: every surface the scan names must exist.
	for _, b := range e2eBoxes(t, s) {
		if b.State != "ready" || b.ReadyAt.IsZero() {
			t.Fatalf("box not ready before the scan: %+v", b)
		}
	}
	// Another delivered key is still live: an add refuses for an operator,
	// naming no key.
	extra, err := storage.Fake.RotateFleetCredentials(ctx, "production", keep, nil)
	if err != nil {
		t.Fatal(err)
	}
	secrets = append(secrets, extra.Secret, []byte(base64.StdEncoding.EncodeToString(extra.Secret)))
	if _, err = s.store.db.Exec(`INSERT INTO managed_fleet_delivered_keys(fleet,account,key_id) VALUES('production','abc',?)`, extra.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = s.store.db.Exec(`UPDATE managed_fleet_storage SET credential_state=?,credential_reason=?`, managedNeedsOperator, managedReasonDeliveredKeyLive); err != nil {
		t.Fatal(err)
	}
	refused := managedAPICall(s, "add", "abc", "production", `{"boxes":1,"request_id":"bbbbbbbbbbbbbbbbbbbbbb"}`)
	if refused.Code != 409 || strings.Contains(refused.Body.String(), extra.ID) || strings.Contains(refused.Body.String(), keep) {
		t.Fatalf("needs-operator refusal: %d %s", refused.Code, refused.Body)
	}
	show := managedAPICall(s, "show", "abc", "production", "")
	shown := managedAPIReply(t, show)
	if show.Code != 200 || shown.Name != "production" || !shown.Managed || len(shown.Boxes) != 2 || shown.Operation == nil ||
		shown.CredentialState != managedNeedsOperator || shown.CredentialReason != managedReasonDeliveredKeyLive {
		t.Fatalf("show before the scan: %d %s", show.Code, show.Body)
	}
	for _, b := range shown.Boxes {
		if b.State != "ready" {
			t.Fatalf("show box before the scan: %+v", b)
		}
	}
	if strings.Contains(show.Body.String(), extra.ID) || strings.Contains(show.Body.String(), keep) {
		t.Fatalf("show names a key: %s", show.Body)
	}
	surfaces := map[string][]byte{"show": show.Body.Bytes(), "page": e2ePage(t, s), "refusal": refused.Body.Bytes()}
	var seq int
	var name, path string
	if err = s.store.db.QueryRow(`PRAGMA database_list`).Scan(&seq, &name, &path); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{path, path + "-wal", path + "-shm"} {
		raw, err := os.ReadFile(f)
		// Only the SQLite sidecars may be absent; the database itself must
		// be read.
		if err != nil && (f == path || !os.IsNotExist(err)) {
			t.Fatal(err)
		}
		surfaces[f] = raw
	}
	for _, b := range e2eBoxes(t, s) {
		raw, _ := json.Marshal(b)
		surfaces["box "+b.Label] = raw
		obj, _, err := s.cfg.Releases.Get(ctx, managedReadyKey(b))
		if err != nil || !s.managedReadyMatches(obj, b) {
			t.Fatalf("ready object for %s: %q %v", b.Label, obj, err)
		}
		surfaces["ready "+b.Label] = obj
	}
	surfaces["logs"] = logs.Bytes()
	secrets = append(secrets, []byte("SENTINEL"))
	for _, secret := range secrets {
		if len(secret) == 0 {
			t.Fatal("empty secret")
		}
		for where, raw := range surfaces {
			if bytes.Contains(raw, secret) {
				t.Errorf("%q in %s", secret, where)
			}
		}
	}
	if launches < 3 || finds < 2 {
		t.Fatalf("the provider failure paths did not run: %d launches, %d finds", launches, finds)
	}
	// Launch rejections wrapping provider text, one with a reason field an
	// adapter filled from it: the persisted reason is one of the fixed
	// values and no note, summary, row or log carries the text.
	rs, rp, rnow := managedE2E(t, 2)
	rejections := 0
	rs.cfg.ManagedCompute = &managedComputeScript{Fake: rp, launch: func(context.Context, compute.LaunchSpec) (compute.Instance, error) {
		if rejections++; rejections == 1 {
			return compute.Instance{}, fmt.Errorf("provider said: %s: %w", providerSecret, compute.LaunchRejection{Reason: compute.LaunchReason(providerSecret)})
		}
		return compute.Instance{}, fmt.Errorf("provider said: %s: %w", providerSecret, compute.LaunchRejection{Reason: compute.LaunchReasonCapacity})
	}}
	rs.wakeManagedFleets()
	_ = rs.RunManagedFleetsPass(ctx, rnow)
	rs.wakeManagedFleets()
	_ = rs.RunManagedFleetsPass(ctx, rnow.Add(time.Minute))
	rshow := managedAPICall(rs, "show", "abc", "production", "")
	rshown := managedAPIReply(t, rshow)
	if rejections != 2 || rshown.Operation == nil || rshown.Operation.Summary == "" || len(rshown.Boxes) != 2 || rshown.Boxes[0].Note == "" || rshown.Boxes[1].Note == "" {
		t.Fatalf("rejection fixture: %d %s", rejections, rshow.Body)
	}
	rsurfaces := map[string][]byte{"show": rshow.Body.Bytes(), "logs": logs.Bytes()}
	for _, b := range e2eBoxes(t, rs) {
		if b.LaunchReason != compute.LaunchReasonOther && b.LaunchReason != compute.LaunchReasonCapacity {
			t.Fatalf("persisted reason %q", b.LaunchReason)
		}
		raw, _ := json.Marshal(b)
		rsurfaces["box "+b.Label] = raw
	}
	for where, raw := range rsurfaces {
		if bytes.Contains(raw, []byte("SENTINEL")) || bytes.Contains(raw, []byte("provider said")) {
			t.Errorf("provider text in %s: %s", where, raw)
		}
	}
}
