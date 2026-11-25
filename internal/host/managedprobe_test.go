//go:build linux

package host

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/managedboot"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/tunnelclient"
)

// probeBucket is the fleet bucket as the prober sees it: a DirStore with
// every call counted and any verb failable.
type probeBucket struct {
	*release.DirStore
	mu                      sync.Mutex
	puts, gets, deletes     int
	keys                    []string
	failPut, failGet, failD bool
	swap                    []byte // replaces the stored body before the read-back
	hold                    chan struct{}
	held                    chan struct{} // receives once a Put is waiting on hold
	onOpen                  func()        // runs as the read-back starts
}

func (b *probeBucket) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	b.mu.Lock()
	b.puts++
	b.keys = append(b.keys, "PUT "+key+" "+ifMatch)
	fail, hold, held := b.failPut, b.hold, b.held
	b.mu.Unlock()
	if hold != nil {
		if held != nil {
			held <- struct{}{}
		}
		<-hold
	}
	if fail {
		return "", errors.New("AccessDenied")
	}
	etag, err := b.DirStore.Put(ctx, key, body, ifMatch)
	if err == nil && b.swap != nil {
		b.DirStore.Put(ctx, key, b.swap, etag)
	}
	return etag, err
}

func (b *probeBucket) Open(ctx context.Context, key string) (io.ReadCloser, string, error) {
	b.mu.Lock()
	b.gets++
	b.keys = append(b.keys, "GET "+key)
	fail, onOpen := b.failGet, b.onOpen
	b.mu.Unlock()
	if onOpen != nil {
		onOpen()
	}
	if fail {
		return nil, "", errors.New("SlowDown")
	}
	if err := ctx.Err(); err != nil {
		return nil, "", err
	}
	return b.DirStore.Open(ctx, key)
}

func (b *probeBucket) Get(ctx context.Context, key string) ([]byte, string, error) {
	b.mu.Lock()
	b.gets++
	b.mu.Unlock()
	return nil, "", errors.New("the prober must read back through Open")
}

func (b *probeBucket) Delete(ctx context.Context, key string) error {
	if err := ctx.Err(); err != nil {
		b.mu.Lock()
		b.deletes++
		b.mu.Unlock()
		return err
	}
	b.mu.Lock()
	b.deletes++
	b.keys = append(b.keys, "DELETE "+key)
	fail := b.failD
	b.mu.Unlock()
	if fail {
		return errors.New("AccessDenied")
	}
	return b.DirStore.Delete(ctx, key)
}

func (b *probeBucket) calls() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.puts + b.gets + b.deletes
}

const probeSecret = "abcdEFGH1234/+=ijklmnopqrstuvwx"

// probeEnv is a managed box's host.env as the agent sees it, with the
// installed secrets key when priv is set.
func managedProbeEnv(priv string) func(string) string {
	env := map[string]string{
		"AWS_SHARED_CREDENTIALS_FILE": managedboot.CredentialsPath,
		"CARLOS_HIBERNATE_BUCKET":     "shop-data",
		"CARLOS_HIBERNATE_REGION":     "eu-west-1",
		"CARLOS_SECRETS_KEY":          priv,
	}
	return func(k string) string { return env[k] }
}

func probeKeyPair(t *testing.T) (priv, fp string) {
	t.Helper()
	k, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(k.Bytes()), appconfig.KeyFingerprint(k.PublicKey())
}

// probeFixture is a joining managed box's edge carrying its production
// prober (managedProberFor) over a counting bucket and a credentials file.
func probeFixture(t *testing.T) (*edge.Edge, *managedProber, *probeBucket, *joinFixture) {
	t.Helper()
	f := newJoinFixture(t)
	j := f.join(t)
	if !j.Joining() {
		t.Fatal("fixture box is not joining")
	}
	p := managedProberFor(j)
	if p == nil {
		t.Fatal("no prober for a managed box")
	}
	bucket := &probeBucket{DirStore: release.NewDirStore(t.TempDir())}
	creds, err := managedboot.RenderCredentials(managedboot.EnrolCredentials{ID: "AKIAEXAMPLEEXAMPLE01", Secret: []byte(probeSecret)})
	if err != nil {
		t.Fatal(err)
	}
	p.open = func(context.Context, managedboot.EnrolCredentials) (release.Store, error) { return bucket, nil }
	p.readCreds = func() ([]byte, error) { return creds, nil }
	p.getenv = managedProbeEnv("")
	e, err := edge.New(openTestRegistry(t), nil)
	if err != nil {
		t.Fatal(err)
	}
	j.bind(nil, nil)(e)
	edge.WithManagedProbe(p)(e)
	return e, p, bucket, f
}

func openTestRegistry(t *testing.T) *registry.Registry {
	t.Helper()
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	return reg
}

func probeAsk(t *testing.T, h http.Handler, req managedboot.ProbeRequest, marked, header bool) (*httptest.ResponseRecorder, managedboot.ProbeReply) {
	t.Helper()
	body, err := managedboot.EncodeProbeRequest(req)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPost, "https://tunnel.example/__carlos/managed-probe", bytes.NewReader(body))
	if header {
		r.Header.Set(tunnelclient.ManagedProbeHeader, "1")
	}
	w := httptest.NewRecorder()
	if marked {
		tunnelclient.Mark(h).ServeHTTP(w, r)
	} else {
		h.ServeHTTP(w, r)
	}
	var reply managedboot.ProbeReply
	if w.Code == http.StatusOK {
		if reply, err = managedboot.ParseProbeReply(w.Body.Bytes()); err != nil {
			t.Fatalf("reply %s: %v", w.Body, err)
		}
	}
	return w, reply
}

func probeFor(t *testing.T, id managedboot.Identity) managedboot.ProbeRequest {
	t.Helper()
	n, err := managedboot.NewProbeNonce()
	if err != nil {
		t.Fatal(err)
	}
	return managedboot.ProbeRequest{Fleet: id.Fleet, Label: id.Label, Op: id.Op, Nonce: n, Storage: true}
}

// TestManagedProbeResponder: a joining box with no routes answers a
// tunnelled probe naming itself, proving its bucket with exactly one PUT,
// one GET and one DELETE of _carlos/probes/<label>/<nonce> under the
// delivered credentials; it reports the key ID (never the secret) and the
// installed key's fingerprint; it refuses anything else with no bucket
// work; and runs one probe at a time.
func TestManagedProbeResponder(t *testing.T) {
	e, p, bucket, f := probeFixture(t)
	id := f.m.ID
	req := probeFor(t, id)

	w, reply := probeAsk(t, e, req, true, true)
	if w.Code != http.StatusOK || !reply.Echoes(req) {
		t.Fatalf("joining box: %d %s", w.Code, w.Body)
	}
	if !reply.Storage.OK || reply.Storage.KeyID != "AKIAEXAMPLEEXAMPLE01" || reply.Storage.Code != "" || reply.SecretsKeyFP != "" {
		t.Fatalf("reply %+v", reply)
	}
	key := managedboot.ProbeObjectKey(id.Label, req.Nonce)
	want := []string{"PUT " + key + " ", "GET " + key, "DELETE " + key}
	if strings.Join(bucket.keys, "|") != strings.Join(want, "|") {
		t.Fatalf("bucket calls %q, want %q", bucket.keys, want)
	}
	if _, _, err := bucket.DirStore.Get(context.Background(), key); err == nil {
		t.Fatal("challenge object left behind")
	}
	if strings.Contains(w.Body.String(), probeSecret) || strings.Contains(w.Body.String(), "aws_secret") {
		t.Fatal("the secret left the box")
	}

	// Refusals: not over the tunnel, no marker, another box. No bucket
	// work for any.
	before := bucket.calls()
	if w, _ := probeAsk(t, e, probeFor(t, id), false, true); w.Code != http.StatusNotFound {
		t.Errorf("not from the tunnel: %d", w.Code)
	}
	if w, _ := probeAsk(t, e, probeFor(t, id), true, false); w.Code != http.StatusNotFound {
		t.Errorf("no marker: %d", w.Code)
	}
	for name, edit := range map[string]func(*managedboot.ProbeRequest){
		"another label": func(r *managedboot.ProbeRequest) { r.Label = "other-box" },
		"another fleet": func(r *managedboot.ProbeRequest) { r.Fleet = "other" },
		"another op":    func(r *managedboot.ProbeRequest) { r.Op = strings.Repeat("e", 32) },
	} {
		r := probeFor(t, id)
		edit(&r)
		if w, _ := probeAsk(t, e, r, true, true); w.Code != http.StatusNotFound {
			t.Errorf("%s: %d", name, w.Code)
		}
	}
	if bucket.calls() != before {
		t.Fatalf("refused probes did bucket work: %d calls", bucket.calls()-before)
	}

	// Without storage the bucket is untouched.
	r := probeFor(t, id)
	r.Storage = false
	if w, reply := probeAsk(t, e, r, true, true); w.Code != http.StatusOK || reply.Storage != (managedboot.ProbeStorage{}) || bucket.calls() != before {
		t.Fatalf("storage=false: %d %+v", w.Code, reply)
	}

	// The installed key's fingerprint; a key that does not parse is none.
	priv, fp := probeKeyPair(t)
	p.getenv = managedProbeEnv(priv)
	if _, reply := probeAsk(t, e, probeFor(t, id), true, true); reply.SecretsKeyFP != fp {
		t.Fatalf("fp %q, want %q", reply.SecretsKeyFP, fp)
	}
	p.getenv = managedProbeEnv("garbage")
	if _, reply := probeAsk(t, e, probeFor(t, id), true, true); reply.SecretsKeyFP != "" {
		t.Fatalf("fp from a bad key: %q", reply.SecretsKeyFP)
	}
	p.getenv = managedProbeEnv(priv)

	// Failures are codes, never text, and a failed read-back still deletes.
	for _, c := range []struct {
		name  string
		arm   func()
		code  string
		calls int
	}{
		{"put fails", func() { bucket.failPut = true }, managedboot.ProbePutFailed, 1},
		{"get fails", func() { bucket.failGet = true }, managedboot.ProbeGetFailed, 3},
		{"read-back differs", func() { bucket.swap = []byte("someone else's bytes") }, managedboot.ProbeMismatch, 3},
		{"delete fails", func() { bucket.failD = true }, managedboot.ProbeDeleteFailed, 3},
		{"no bucket", func() {
			p.open = func(context.Context, managedboot.EnrolCredentials) (release.Store, error) {
				return nil, errors.New("no region")
			}
		}, managedboot.ProbeNoBucket, 0},
		{"no credentials file", func() { p.readCreds = func() ([]byte, error) { return nil, errors.New("ENOENT") } }, managedboot.ProbeNoCredentials, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			saveOpen, saveCreds, saveEnv := p.open, p.readCreds, p.getenv
			defer func() {
				p.open, p.readCreds, p.getenv = saveOpen, saveCreds, saveEnv
				bucket.failPut, bucket.failGet, bucket.failD, bucket.swap = false, false, false, nil
			}()
			c.arm()
			before := bucket.calls()
			w, reply := probeAsk(t, e, probeFor(t, id), true, true)
			if w.Code != http.StatusOK || reply.Storage.OK || reply.Storage.Code != c.code {
				t.Fatalf("%d %+v, want code %s", w.Code, reply, c.code)
			}
			if got := bucket.calls() - before; got != c.calls {
				t.Fatalf("%d bucket calls, want %d", got, c.calls)
			}
		})
	}

	// One probe at a time: a second probe while the first holds the bucket
	// is a 503 and does no bucket work.
	hold, held := make(chan struct{}), make(chan struct{}, 1)
	bucket.mu.Lock()
	bucket.hold, bucket.held = hold, held
	bucket.mu.Unlock()
	done := make(chan *httptest.ResponseRecorder)
	go func() {
		w, _ := probeAsk(t, e, probeFor(t, id), true, true)
		done <- w
	}()
	select {
	case <-held:
	case <-time.After(10 * time.Second):
		t.Fatal("the first probe never reached the bucket")
	}
	before = bucket.calls()
	if w, _ := probeAsk(t, e, probeFor(t, id), true, true); w.Code != http.StatusServiceUnavailable || bucket.calls() != before {
		t.Fatalf("concurrent probe: %d, %d bucket calls", w.Code, bucket.calls()-before)
	}
	bucket.mu.Lock()
	bucket.hold, bucket.held = nil, nil
	bucket.mu.Unlock()
	close(hold)
	if w := <-done; w.Code != http.StatusOK {
		t.Fatalf("held probe: %d", w.Code)
	}
}

// fakeS3 is a path-style S3 endpoint for the production store: it counts
// every HTTP request, records the access key ID each was signed with, and
// fails the next request of a method with a 503 when asked.
type fakeS3 struct {
	mu      sync.Mutex
	objects map[string][]byte
	log     []string // "METHOD key-id"
	fail    map[string]int
}

func (f *fakeS3) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	auth := r.Header.Get("Authorization")
	keyID := ""
	if _, cred, ok := strings.Cut(auth, "Credential="); ok {
		keyID, _, _ = strings.Cut(cred, "/")
	}
	body, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.log = append(f.log, r.Method+" "+keyID)
	if f.fail[r.Method] > 0 {
		f.fail[r.Method]--
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(http.StatusServiceUnavailable)
		io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?><Error><Code>SlowDown</Code><Message>slow down</Message></Error>`)
		return
	}
	switch r.Method {
	case http.MethodPut:
		f.objects[r.URL.Path] = body
		w.Header().Set("ETag", `"e1"`)
	case http.MethodGet:
		b, ok := f.objects[r.URL.Path]
		if !ok {
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(http.StatusNotFound)
			io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?><Error><Code>NoSuchKey</Code><Message>no</Message></Error>`)
			return
		}
		w.Header().Set("ETag", `"e1"`)
		w.Write(b)
	case http.MethodDelete:
		delete(f.objects, r.URL.Path)
		w.WriteHeader(http.StatusNoContent)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (f *fakeS3) take() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := f.log
	f.log = nil
	return out
}

// productionProbe is the prober managedProberFor builds, with its
// production store constructor pointed at a fake S3 endpoint; only the
// credentials file's bytes are supplied by the test.
func productionProbe(t *testing.T, creds []byte) (http.Handler, *fakeS3, managedboot.Identity) {
	t.Helper()
	s3 := &fakeS3{objects: map[string][]byte{}, fail: map[string]int{}}
	srv := httptest.NewServer(s3)
	t.Cleanup(srv.Close)
	t.Setenv("CARLOS_S3_ENDPOINT", srv.URL)
	t.Setenv("CARLOS_HIBERNATE_BUCKET", "shop-data")
	t.Setenv("CARLOS_HIBERNATE_REGION", "eu-west-1")
	f := newJoinFixture(t)
	p := managedProberFor(f.join(t))
	p.readCreds = func() ([]byte, error) { return creds, nil }
	e, err := edge.New(openTestRegistry(t), nil)
	if err != nil {
		t.Fatal(err)
	}
	edge.WithManagedProbe(p)(e)
	return e, s3, f.m.ID
}

func deliveredCreds(t *testing.T) []byte {
	t.Helper()
	creds, err := managedboot.RenderCredentials(managedboot.EnrolCredentials{ID: "AKIAEXAMPLEEXAMPLE01", Secret: []byte(probeSecret)})
	if err != nil {
		t.Fatal(err)
	}
	return creds
}

// TestManagedProbeSignsWithDeliveredKey (fix round 1, Astra P1-1): every
// bucket request the production prober makes is signed with the key ID it
// reports, the delivered one, whatever the environment offers instead:
// the SDK's key variables and their AWS_ACCESS_KEY/AWS_SECRET_KEY aliases,
// a profile, another shared credentials file, web identity.
func TestManagedProbeSignsWithDeliveredKey(t *testing.T) {
	other := filepath.Join(t.TempDir(), "credentials")
	if err := os.WriteFile(other, []byte("[default]\naws_access_key_id = AKIAOTHERFILEOTHER01\naws_secret_access_key = otherotherotherotherother\n[shop]\naws_access_key_id = AKIAOTHERPROFILE0001\naws_secret_access_key = otherotherotherotherother\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for k, v := range map[string]string{
		"AWS_ACCESS_KEY_ID":           "AKIAOTHERENVOTHER001",
		"AWS_SECRET_ACCESS_KEY":       "otherotherotherotherother",
		"AWS_ACCESS_KEY":              "AKIAOTHERALIASOTHER1",
		"AWS_SECRET_KEY":              "otherotherotherotherother",
		"AWS_SESSION_TOKEN":           "token",
		"AWS_PROFILE":                 "shop",
		"AWS_DEFAULT_PROFILE":         "shop",
		"AWS_SHARED_CREDENTIALS_FILE": other,
		"AWS_CONFIG_FILE":             other,
		"AWS_WEB_IDENTITY_TOKEN_FILE": other,
		"AWS_ROLE_ARN":                "arn:aws:iam::123456789012:role/other",
	} {
		t.Setenv(k, v)
	}
	e, s3, id := productionProbe(t, deliveredCreds(t))
	w, reply := probeAsk(t, e, probeFor(t, id), true, true)
	if w.Code != http.StatusOK || !reply.Storage.OK || reply.Storage.KeyID != "AKIAEXAMPLEEXAMPLE01" {
		t.Fatalf("%d %+v", w.Code, reply)
	}
	got := s3.take()
	want := []string{"PUT AKIAEXAMPLEEXAMPLE01", "GET AKIAEXAMPLEEXAMPLE01", "DELETE AKIAEXAMPLEEXAMPLE01"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("requests %q, want %q", got, want)
	}
}

// TestManagedProbeBudgetBucketCalls (fix round 1, Astra P2-1): counted at
// the HTTP endpoint, a probe is exactly PUT, GET, DELETE, one attempt
// each. A transient failure is a failed check, never a retry.
func TestManagedProbeBudgetBucketCalls(t *testing.T) {
	e, s3, id := productionProbe(t, deliveredCreds(t))
	for i := 0; i < 3; i++ {
		if w, reply := probeAsk(t, e, probeFor(t, id), true, true); w.Code != http.StatusOK || !reply.Storage.OK {
			t.Fatalf("probe %d: %d %+v", i, w.Code, reply)
		}
		if got := s3.take(); len(got) != 3 {
			t.Fatalf("probe %d: %d requests %q", i, len(got), got)
		}
	}
	for _, c := range []struct {
		method, code string
		requests     int
	}{
		{http.MethodGet, managedboot.ProbeGetFailed, 3},
		{http.MethodPut, managedboot.ProbePutFailed, 1},
		{http.MethodDelete, managedboot.ProbeDeleteFailed, 3},
	} {
		s3.mu.Lock()
		s3.fail[c.method] = 1
		s3.mu.Unlock()
		w, reply := probeAsk(t, e, probeFor(t, id), true, true)
		got := s3.take()
		if w.Code != http.StatusOK || reply.Storage.OK || reply.Storage.Code != c.code || len(got) != c.requests {
			t.Fatalf("transient %s: %d %+v, requests %q", c.method, w.Code, reply, got)
		}
	}
}

// TestManagedProbeCleanupOutlivesCancel (fix round 1, Fable P3-1): a probe
// whose context ends during the read-back still deletes its object.
func TestManagedProbeCleanupOutlivesCancel(t *testing.T) {
	_, p, bucket, f := probeFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	bucket.onOpen = cancel
	st := p.challenge(ctx, probeFor(t, f.m.ID))
	if st.OK || bucket.deletes != 1 {
		t.Fatalf("%+v, %d deletes", st, bucket.deletes)
	}
	keys, _ := bucket.DirStore.List(context.Background(), managedboot.ProbePrefix)
	if len(keys) != 0 {
		t.Fatalf("left behind: %q", keys)
	}
}

// TestManagedProbeWiring: the agent hands the edge a prober only on a
// managed box with a valid identity, through the production option; a BYO
// box (no join) gets none.
func TestManagedProbeWiring(t *testing.T) {
	if managedProbeOption(nil) != nil || managedProberFor(nil) != nil {
		t.Fatal("a BYO box got a prober")
	}
	f := newJoinFixture(t)
	j := f.join(t)
	if managedProbeOption(j) == nil {
		t.Fatal("a managed box got no prober")
	}
	p := managedProberFor(j)
	if p.id != f.m.ID || p.open == nil || p.readCreds == nil || p.getenv == nil {
		t.Fatalf("prober %+v", p)
	}
	broken := &managedJoin{refused: true}
	if managedProbeOption(broken) != nil {
		t.Fatal("a box with no valid identity got a prober")
	}
}
