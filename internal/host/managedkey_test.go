//go:build linux

package host

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/hostenv"
	"github.com/carlosframework/platform/internal/managedboot"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// mbKeyBucket is a fleet bucket that counts every call on the key object
// and lets a witness shape each one.
type mbKeyBucket struct {
	release.Store
	mu      sync.Mutex
	gets    int
	puts    int
	won     int
	lost    int
	deletes int
	// put shapes the n-th PUT (1-based); nil is the store's own answer.
	put func(ctx context.Context, n int, body []byte) (string, error, bool)
	// get shapes the n-th read; nil is the store's own answer.
	get func(n int) ([]byte, string, error, bool)
	// open replaces the n-th read's body; nil is get's or the store's.
	open func(n int) (io.ReadCloser, bool)
}

// Open is the streaming read root uses: it counts as a GET, like Get.
func (b *mbKeyBucket) Open(ctx context.Context, key string) (io.ReadCloser, string, error) {
	b.mu.Lock()
	b.gets++
	n, hook, open := b.gets, b.get, b.open
	b.mu.Unlock()
	if open != nil {
		if body, ok := open(n); ok {
			return body, "", nil
		}
	}
	if hook != nil {
		if body, etag, err, ok := hook(n); ok {
			if err != nil {
				return nil, "", err
			}
			return io.NopCloser(bytes.NewReader(body)), etag, nil
		}
	}
	return b.Store.(release.Opener).Open(ctx, key)
}

// mbEndless is a body that never ends; it counts what was read from it
// and whether it was closed.
type mbEndless struct {
	mu     sync.Mutex
	read   int
	closed bool
}

func (e *mbEndless) Read(p []byte) (int, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for i := range p {
		p[i] = '{'
	}
	e.read += len(p)
	return len(p), nil
}

func (e *mbEndless) Close() error {
	e.mu.Lock()
	e.closed = true
	e.mu.Unlock()
	return nil
}

func newKeyBucket(t *testing.T) *mbKeyBucket {
	return &mbKeyBucket{Store: release.NewDirStore(t.TempDir())}
}

func (b *mbKeyBucket) Get(ctx context.Context, key string) ([]byte, string, error) {
	b.mu.Lock()
	b.gets++
	n, hook := b.gets, b.get
	b.mu.Unlock()
	if hook != nil {
		if body, etag, err, ok := hook(n); ok {
			return body, etag, err
		}
	}
	return b.Store.Get(ctx, key)
}

func (b *mbKeyBucket) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	if key != managedboot.FleetKeyObject || ifMatch != "" {
		return "", errors.New("only a create-only PUT of the key object is allowed")
	}
	b.mu.Lock()
	b.puts++
	n, hook := b.puts, b.put
	b.mu.Unlock()
	var etag string
	var err error
	shaped := false
	if hook != nil {
		etag, err, shaped = hook(ctx, n, body)
	}
	if !shaped {
		etag, err = b.Store.Put(ctx, key, body, ifMatch)
	}
	b.mu.Lock()
	switch {
	case err == nil:
		b.won++
	case errors.Is(err, release.ErrCASConflict):
		b.lost++
	}
	b.mu.Unlock()
	return etag, err
}

func (b *mbKeyBucket) Delete(ctx context.Context, key string) error {
	b.mu.Lock()
	b.deletes++
	b.mu.Unlock()
	return errors.New("the fleet user may not delete")
}

func (b *mbKeyBucket) counts() (gets, puts, deletes int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.gets, b.puts, b.deletes
}

// stored is the key object's validated body.
func (b *mbKeyBucket) stored(t *testing.T) managedboot.FleetKey {
	t.Helper()
	raw, _, err := b.Store.Get(context.Background(), managedboot.FleetKeyObject)
	if err != nil {
		t.Fatalf("key object: %v", err)
	}
	k, err := managedboot.ParseFleetKey(raw, "shop")
	if err != nil {
		t.Fatalf("key object: %v", err)
	}
	return k
}

// mbKeyDoor is the console's managed key door as the box sees it: the box's
// tunnel token, the fleet's first key registered, the same key again a
// no-op, any other refused. respond overrides the n-th call.
type mbKeyDoor struct {
	mu       sync.Mutex
	fp       string
	calls    int
	changed  int
	bodies   []string
	headers  []string
	respond  func(w http.ResponseWriter, n int) bool
	refusals int
}

func (d *mbKeyDoor) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	d.mu.Lock()
	d.calls++
	n := d.calls
	d.bodies = append(d.bodies, string(raw))
	d.headers = append(d.headers, r.Header.Get("Authorization"))
	respond := d.respond
	d.mu.Unlock()
	if respond != nil && respond(w, n) {
		return
	}
	var req managedboot.FleetKeyRequest
	if r.Method != http.MethodPost || r.Header.Get("Authorization") != "Bearer "+mbtTunnelToken || json.Unmarshal(raw, &req) != nil || req.Fleet != "shop" || req.Op != mbtOp {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	fp, err := appconfig.PublicFingerprint(req.Pubkey)
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	changed := false
	switch d.fp {
	case "":
		d.fp, changed = fp, true
		d.changed++
	case fp:
	default:
		d.refusals++
		w.WriteHeader(http.StatusConflict)
		return
	}
	_ = json.NewEncoder(w).Encode(managedboot.FleetKeyReply{Fleet: "shop", Fingerprint: fp, Changed: changed})
}

func (d *mbKeyDoor) registered() (fp string, calls, changed int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.fp, d.calls, d.changed
}

// keyFixture is one box of fleet shop, labelled label, over bucket and door.
func keyFixture(t *testing.T, label string, bucket release.Store, door http.Handler) *mbFixture {
	t.Helper()
	f := newMBFixture(t)
	if label != f.in.Label {
		f.in.Label, f.reply.Label = label, label
		input, err := json.Marshal(f.in)
		if err != nil {
			t.Fatal(err)
		}
		f.write(managedboot.BootInputPath, append(input, '\n'), 0o600)
	}
	f.fleetStore = func(ctx context.Context, env map[string]string) (release.Store, error) {
		if env["CARLOS_HIBERNATE_BUCKET"] != f.reply.Bucket || env["AWS_SHARED_CREDENTIALS_FILE"] != managedboot.CredentialsPath {
			return nil, errors.New("fleet bucket opened without the committed storage")
		}
		return bucket, nil
	}
	if door != nil {
		f.keyDoor = door.ServeHTTP
	}
	return f
}

func (f *mbFixture) hostEnv() map[string]string {
	f.t.Helper()
	raw, err := os.ReadFile(f.path(managedboot.HostEnvPath))
	if err != nil {
		f.t.Fatal(err)
	}
	env, err := hostenv.Parse(raw)
	if err != nil {
		f.t.Fatal(err)
	}
	return env
}

// keyStatus is the code at KeyStatusPath, which must be root 0644.
func (f *mbFixture) keyStatus() string {
	f.t.Helper()
	uid, _, mode := mbOwner(f.t, f.path(managedboot.KeyStatusPath))
	if uid != os.Getuid() || mode != 0o644 {
		f.t.Errorf("key status owned by %d mode %o, want root 0644", uid, mode)
	}
	code, present, err := managedboot.LoadKeyStatus(f.root, os.Getuid())
	if err != nil || !present {
		f.t.Fatalf("key status: %v present %v", err, present)
	}
	return code
}

// heartbeat is the managed_key the agent's status tick publishes for f.
func (f *mbFixture) heartbeat() (string, string) {
	f.t.Helper()
	root, owner := managedKeyStatusRoot, managedKeyStatusOwner
	managedKeyStatusRoot, managedKeyStatusOwner = f.root, os.Getuid()
	defer func() { managedKeyStatusRoot, managedKeyStatusOwner = root, owner }()
	reg, err := registry.Open(filepath.Join(f.t.TempDir(), "registry.db"))
	if err != nil {
		f.t.Fatal(err)
	}
	defer reg.Close()
	store := release.NewDirStore(f.t.TempDir())
	if err := statusTick(context.Background(), store, reg, status.Probes{MachineID: "m"}, false, f.in.Label); err != nil {
		f.t.Fatal(err)
	}
	raw, _, err := store.Get(context.Background(), "status/boxes/"+f.in.Label+".json")
	if err != nil {
		f.t.Fatal(err)
	}
	var box status.Box
	if err := json.Unmarshal(raw, &box); err != nil {
		f.t.Fatal(err)
	}
	return box.ManagedKey, string(raw)
}

// assertKeyInstalled: the boot completed, host.env holds k, status ok.
func (f *mbFixture) assertKeyInstalled(k managedboot.FleetKey) {
	f.t.Helper()
	f.assertSucceeded()
	if got := f.hostEnv()["CARLOS_SECRETS_KEY"]; got != k.Private {
		f.t.Errorf("host.env CARLOS_SECRETS_KEY is not the stored key")
	}
	if code := f.keyStatus(); code != managedboot.KeyStatusOK {
		f.t.Errorf("key status %q, want ok", code)
	}
}

// noKeyPause runs the object reads back to back for one test.
func noKeyPause(t *testing.T) {
	saved := mbKeyPause
	mbKeyPause = 0
	t.Cleanup(func() { mbKeyPause = saved })
}

func TestManagedFleetKeyFirstWriterWins(t *testing.T) {
	noKeyPause(t)
	bucket := newKeyBucket(t)
	// Every box reaches its PUT before any is answered.
	arrived := make(chan struct{}, 3)
	release3 := make(chan struct{})
	bucket.put = func(ctx context.Context, n int, body []byte) (string, error, bool) {
		arrived <- struct{}{}
		<-release3
		return "", nil, false
	}
	go func() {
		for range 3 {
			<-arrived
		}
		close(release3)
	}()
	door := &mbKeyDoor{}
	var boxes []*mbFixture
	for _, label := range []string{"box-1", "box-2", "box-3"} {
		boxes = append(boxes, keyFixture(t, label, bucket, door))
	}
	var wg sync.WaitGroup
	errs := make([]error, 3)
	for i, f := range boxes {
		wg.Add(1)
		go func() { defer wg.Done(); errs[i] = f.boot("") }()
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("box %d: %v", i+1, err)
		}
	}
	bucket.mu.Lock()
	won, lost, puts := bucket.won, bucket.lost, bucket.puts
	bucket.mu.Unlock()
	if puts != 3 || won != 1 || lost != 2 {
		t.Fatalf("puts %d won %d lost %d, want 3 create-only PUTs, one winner", puts, won, lost)
	}
	keys, err := bucket.Store.List(context.Background(), "system/")
	if err != nil || len(keys) != 1 {
		t.Fatalf("bucket holds %v, %v: want the one key object", keys, err)
	}
	k := bucket.stored(t)
	for _, f := range boxes {
		f.assertKeyInstalled(k)
	}
	fp, calls, changed := door.registered()
	if fp != k.Fingerprint || calls != 3 || changed != 1 {
		t.Fatalf("door fp %s calls %d changed %d, want the object's fingerprint once and two replays", fp, calls, changed)
	}
	if _, _, deletes := bucket.counts(); deletes != 0 {
		t.Fatalf("%d deletes", deletes)
	}
	// A reboot of a box already past the step changes nothing.
	gets, puts, _ := bucket.counts()
	if err := boxes[0].boot(""); err != nil {
		t.Fatal(err)
	}
	if g, p, _ := bucket.counts(); g != gets || p != puts {
		t.Fatalf("the complete path touched the bucket: gets %d→%d puts %d→%d", gets, g, puts, p)
	}
}

func TestManagedFleetKeyAmbiguousPut(t *testing.T) {
	noKeyPause(t)
	timeout := func(write bool) func(ctx context.Context, n int, body []byte) (string, error, bool) {
		return func(ctx context.Context, n int, body []byte) (string, error, bool) {
			return "", context.DeadlineExceeded, n == 1 && !write
		}
	}
	t.Run("timed out but succeeded", func(t *testing.T) {
		bucket := newKeyBucket(t)
		bucket.put = func(ctx context.Context, n int, body []byte) (string, error, bool) {
			if _, err := bucket.Store.Put(ctx, managedboot.FleetKeyObject, body, ""); err != nil {
				t.Fatal(err)
			}
			return "", context.DeadlineExceeded, true
		}
		f := keyFixture(t, "box-1", bucket, &mbKeyDoor{})
		if err := f.boot(""); err != nil {
			t.Fatal(err)
		}
		f.assertKeyInstalled(bucket.stored(t))
		if gets, puts, deletes := bucket.counts(); gets != 2 || puts != 1 || deletes != 0 {
			t.Fatalf("gets %d puts %d deletes %d, want 2, 1, 0", gets, puts, deletes)
		}
	})
	t.Run("timed out and failed", func(t *testing.T) {
		bucket := newKeyBucket(t)
		bucket.put = timeout(false)
		f := keyFixture(t, "box-1", bucket, &mbKeyDoor{})
		if err := f.boot(""); err != nil {
			t.Fatal(err)
		}
		f.assertKeyInstalled(bucket.stored(t))
		if gets, puts, deletes := bucket.counts(); gets != 2 || puts != 2 || deletes != 0 {
			t.Fatalf("gets %d puts %d deletes %d, want one retry create-only", gets, puts, deletes)
		}
	})
	t.Run("never answers", func(t *testing.T) {
		bucket := newKeyBucket(t)
		bucket.put = func(ctx context.Context, n int, body []byte) (string, error, bool) {
			return "", context.DeadlineExceeded, true
		}
		door := &mbKeyDoor{}
		f := keyFixture(t, "box-1", bucket, door)
		if err := f.boot(""); err != nil {
			t.Fatal(err)
		}
		f.assertKeyFailed(managedboot.KeyStatusObjectUnreadable)
		if _, puts, deletes := bucket.counts(); puts != 2 || deletes != 0 {
			t.Fatalf("puts %d deletes %d, want two create-only tries and no delete", puts, deletes)
		}
		if _, calls, _ := door.registered(); calls != 0 {
			t.Fatalf("registered %d times before the object was confirmed", calls)
		}
	})
	t.Run("reads keep failing", func(t *testing.T) {
		bucket := newKeyBucket(t)
		bucket.get = func(n int) ([]byte, string, error, bool) { return nil, "", errors.New("slow down"), true }
		door := &mbKeyDoor{}
		f := keyFixture(t, "box-1", bucket, door)
		if err := f.boot(""); err != nil {
			t.Fatal(err)
		}
		f.assertKeyFailed(managedboot.KeyStatusObjectUnreadable)
		if gets, puts, deletes := bucket.counts(); gets != mbKeyGetAttempts || puts != 0 || deletes != 0 {
			t.Fatalf("gets %d puts %d deletes %d, want %d reads and nothing written", gets, puts, deletes, mbKeyGetAttempts)
		}
		if _, calls, _ := door.registered(); calls != 0 {
			t.Fatalf("registered %d times without an object", calls)
		}
	})
	t.Run("ambiguous then reads fail", func(t *testing.T) {
		bucket := newKeyBucket(t)
		bucket.put = func(ctx context.Context, n int, body []byte) (string, error, bool) {
			if _, err := bucket.Store.Put(ctx, managedboot.FleetKeyObject, body, ""); err != nil {
				t.Fatal(err)
			}
			return "", context.DeadlineExceeded, true
		}
		bucket.get = func(n int) ([]byte, string, error, bool) {
			return nil, "", errors.New("slow down"), n > 1
		}
		f := keyFixture(t, "box-1", bucket, &mbKeyDoor{})
		if err := f.boot(""); err != nil {
			t.Fatal(err)
		}
		f.assertKeyFailed(managedboot.KeyStatusObjectUnreadable)
		if _, puts, deletes := bucket.counts(); puts != 1 || deletes != 0 {
			t.Fatalf("puts %d deletes %d: the stored object must be neither rewritten nor deleted", puts, deletes)
		}
		bucket.stored(t)
	})
}

func TestManagedFleetKeyLaterBox(t *testing.T) {
	noKeyPause(t)
	bucket := newKeyBucket(t)
	first, err := managedboot.MintFleetKey(managedboot.Identity{Fleet: "shop", Label: "box-1", Op: mbtOp, ReleasePubkey: newMBFixture(t).in.Frozen.ReleasePubkey})
	if err != nil {
		t.Fatal(err)
	}
	body, err := managedboot.EncodeFleetKey(first)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bucket.Store.Put(context.Background(), managedboot.FleetKeyObject, body, ""); err != nil {
		t.Fatal(err)
	}
	door := &mbKeyDoor{fp: first.Fingerprint}
	f := keyFixture(t, "box-2", bucket, door)
	if err := f.boot(""); err != nil {
		t.Fatal(err)
	}
	f.assertKeyInstalled(first)
	if gets, puts, _ := bucket.counts(); gets != 1 || puts != 0 {
		t.Fatalf("gets %d puts %d, want one read and no write", gets, puts)
	}
	if _, calls, changed := door.registered(); calls != 1 || changed != 0 {
		t.Fatalf("door calls %d changed %d, want one replay", calls, changed)
	}
}

// assertKeyFailed: the boot still completed and queued the edge, with no
// admission; status code is written, host.env has no key, and the
// heartbeat carries the code.
func (f *mbFixture) assertKeyFailed(code string) {
	f.t.Helper()
	f.assertSucceeded()
	if _, ok := f.hostEnv()["CARLOS_SECRETS_KEY"]; ok {
		f.t.Error("host.env holds a secrets key after a key failure")
	}
	if got := f.keyStatus(); got != code {
		f.t.Errorf("key status %q, want %q", got, code)
	}
	if got, raw := f.heartbeat(); got != code {
		f.t.Errorf("heartbeat managed_key %q, want %q: %s", got, code, raw)
	}
}

func TestManagedFleetKeyFailureContinues(t *testing.T) {
	noKeyPause(t)
	good := func(t *testing.T) managedboot.FleetKey {
		k, err := managedboot.MintFleetKey(managedboot.Identity{Fleet: "shop", Label: "box-1", Op: mbtOp, ReleasePubkey: newMBFixture(t).in.Frozen.ReleasePubkey})
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	other := func(t *testing.T) managedboot.FleetKey { return good(t) }
	objects := map[string]func(t *testing.T) []byte{
		"malformed": func(t *testing.T) []byte { return []byte("{not json") },
		"unknown field": func(t *testing.T) []byte {
			b, _ := managedboot.EncodeFleetKey(good(t))
			return []byte(strings.Replace(string(b), `{"schema"`, `{"extra":1,"schema"`, 1))
		},
		"foreign fleet": func(t *testing.T) []byte {
			k, err := managedboot.MintFleetKey(managedboot.Identity{Fleet: "other", Label: "box-1", Op: mbtOp, ReleasePubkey: newMBFixture(t).in.Frozen.ReleasePubkey})
			if err != nil {
				t.Fatal(err)
			}
			b, _ := managedboot.EncodeFleetKey(k)
			return b
		},
		"mismatched public": func(t *testing.T) []byte {
			k := good(t)
			k.Public = other(t).Public
			b, _ := json.Marshal(k)
			return b
		},
		"mismatched fingerprint": func(t *testing.T) []byte {
			k := good(t)
			k.Fingerprint = other(t).Fingerprint
			b, _ := json.Marshal(k)
			return b
		},
	}
	for name, object := range objects {
		t.Run("object "+name, func(t *testing.T) {
			bucket := newKeyBucket(t)
			if _, err := bucket.Store.Put(context.Background(), managedboot.FleetKeyObject, object(t), ""); err != nil {
				t.Fatal(err)
			}
			door := &mbKeyDoor{}
			f := keyFixture(t, "box-1", bucket, door)
			if err := f.boot(""); err != nil {
				t.Fatal(err)
			}
			f.assertKeyFailed(managedboot.KeyStatusObjectInvalid)
			if _, puts, deletes := bucket.counts(); puts != 0 || deletes != 0 {
				t.Fatalf("an invalid object was written over (%d) or deleted (%d)", puts, deletes)
			}
			if _, calls, _ := door.registered(); calls != 0 {
				t.Fatal("an invalid object's key was registered")
			}
		})
	}
	for _, c := range []struct {
		name   string
		status int
	}{{"refused 409", http.StatusConflict}, {"refused 403", http.StatusForbidden}, {"refused 400", http.StatusBadRequest}} {
		t.Run("registration "+c.name, func(t *testing.T) {
			door := &mbKeyDoor{respond: func(w http.ResponseWriter, n int) bool { w.WriteHeader(c.status); return true }}
			f := keyFixture(t, "box-1", newKeyBucket(t), door)
			if err := f.boot(""); err != nil {
				t.Fatal(err)
			}
			f.assertKeyFailed(managedboot.KeyStatusRegistrationRefused)
			if _, calls, _ := door.registered(); calls != 1 {
				t.Fatalf("a refusal was retried: %d calls", calls)
			}
		})
	}
	t.Run("registration answers another fingerprint", func(t *testing.T) {
		door := &mbKeyDoor{respond: func(w http.ResponseWriter, n int) bool {
			_ = json.NewEncoder(w).Encode(managedboot.FleetKeyReply{Fleet: "shop", Fingerprint: "sha256:" + strings.Repeat("0", 64), Changed: true})
			return true
		}}
		f := keyFixture(t, "box-1", newKeyBucket(t), door)
		if err := f.boot(""); err != nil {
			t.Fatal(err)
		}
		f.assertKeyFailed(managedboot.KeyStatusRegistrationRefused)
	})
	t.Run("registration unavailable past the deadline", func(t *testing.T) {
		door := &mbKeyDoor{respond: func(w http.ResponseWriter, n int) bool {
			w.Header().Set("Retry-After", "5")
			w.WriteHeader(http.StatusServiceUnavailable)
			return true
		}}
		f := keyFixture(t, "box-1", newKeyBucket(t), door)
		if err := f.boot(""); err != nil {
			t.Fatal(err)
		}
		f.assertKeyFailed(managedboot.KeyStatusRegistrationUnavailable)
		_, calls, _ := door.registered()
		if want := int(mbKeyDeadline / (5 * time.Second)); calls < want-1 || calls > want {
			t.Fatalf("%d registration calls, want about %d within the deadline", calls, want)
		}
	})
	t.Run("registration unreachable", func(t *testing.T) {
		f := keyFixture(t, "box-1", newKeyBucket(t), nil)
		f.keyDoor = func(w http.ResponseWriter, r *http.Request) {
			// A connection that dies without an answer.
			hj, ok := w.(http.Hijacker)
			if !ok {
				t.Fatal("no hijacker")
			}
			conn, _, _ := hj.Hijack()
			conn.Close()
		}
		if err := f.boot(""); err != nil {
			t.Fatal(err)
		}
		f.assertKeyFailed(managedboot.KeyStatusRegistrationUnavailable)
	})
	t.Run("registration retried after 429 and 503", func(t *testing.T) {
		door := &mbKeyDoor{}
		door.respond = func(w http.ResponseWriter, n int) bool {
			switch n {
			case 1:
				w.WriteHeader(http.StatusTooManyRequests)
				return true
			case 2:
				w.WriteHeader(http.StatusServiceUnavailable)
				return true
			}
			return false
		}
		bucket := newKeyBucket(t)
		f := keyFixture(t, "box-1", bucket, door)
		if err := f.boot(""); err != nil {
			t.Fatal(err)
		}
		f.assertKeyInstalled(bucket.stored(t))
		if got, _ := f.heartbeat(); got != managedboot.KeyStatusOK {
			t.Fatalf("heartbeat managed_key %q, want ok", got)
		}
	})
	t.Run("fleet bucket will not open", func(t *testing.T) {
		f := keyFixture(t, "box-1", newKeyBucket(t), &mbKeyDoor{})
		f.fleetStore = func(context.Context, map[string]string) (release.Store, error) {
			return nil, errors.New("no credentials")
		}
		if err := f.boot(""); err != nil {
			t.Fatal(err)
		}
		f.assertKeyFailed(managedboot.KeyStatusObjectUnreadable)
	})
	t.Run("heartbeat without a status, and with a broken one", func(t *testing.T) {
		f := keyFixture(t, "box-1", newKeyBucket(t), &mbKeyDoor{})
		if got, raw := f.heartbeat(); got != "" || strings.Contains(raw, "managed_key") {
			t.Fatalf("no status file: managed_key %q in %s", got, raw)
		}
		f.write(managedboot.KeyStatusPath, []byte(`{"code":"ok","extra":1}`+"\n"), 0o644)
		if got, _ := f.heartbeat(); got != managedboot.KeyStatusUnreadable {
			t.Fatalf("broken status: managed_key %q", got)
		}
		f.write(managedboot.KeyStatusPath, []byte(`{"code":"ok"}`+"\n"), 0o666)
		if got, _ := f.heartbeat(); got != managedboot.KeyStatusUnreadable {
			t.Fatalf("world-writable status: managed_key %q", got)
		}
	})
	t.Run("a resumed boot strips a key a failed retry must not keep", func(t *testing.T) {
		bucket := newKeyBucket(t)
		door := &mbKeyDoor{}
		f := keyFixture(t, "box-1", bucket, door)
		// Power lost after the key step, before the stable install.
		if err := f.boot("key"); !errors.Is(err, errManagedBootHalted) {
			t.Fatalf("halt: %v", err)
		}
		if f.hostEnv()["CARLOS_SECRETS_KEY"] == "" {
			t.Fatal("the first attempt installed no key")
		}
		door.mu.Lock()
		door.respond = func(w http.ResponseWriter, n int) bool { w.WriteHeader(http.StatusForbidden); return true }
		door.mu.Unlock()
		if err := f.boot(""); err != nil {
			t.Fatal(err)
		}
		f.assertKeyFailed(managedboot.KeyStatusRegistrationRefused)
		if _, puts, _ := bucket.counts(); puts != 1 {
			t.Fatalf("the resumed boot wrote the object again: %d puts", puts)
		}
	})
}

func TestManagedFleetKeyHostEnv(t *testing.T) {
	noKeyPause(t)
	bucket := newKeyBucket(t)
	door := &mbKeyDoor{}
	f := keyFixture(t, "box-1", bucket, door)
	// At bootstrap, host.env already holds the key, as root's 0600 file.
	f.failCheck = func() string {
		raw, err := os.ReadFile(f.path(managedboot.HostEnvPath))
		if err != nil {
			return err.Error()
		}
		env, err := hostenv.Parse(raw)
		if err != nil || env["CARLOS_SECRETS_KEY"] == "" {
			return "bootstrap ran before CARLOS_SECRETS_KEY was in host.env"
		}
		if _, err := appconfig.ParsePrivateKey(env["CARLOS_SECRETS_KEY"], "test"); err != nil {
			return "host.env holds no usable key"
		}
		return ""
	}
	if err := f.boot(""); err != nil {
		t.Fatal(err)
	}
	k := bucket.stored(t)
	f.assertKeyInstalled(k)
	if _, _, mode := mbOwner(t, f.path(managedboot.HostEnvPath)); mode != 0o600 {
		t.Fatalf("host.env mode %o", mode)
	}
	// The rest of host.env is the committed one, unchanged.
	env := f.hostEnv()
	if env["CARLOS_FLEET"] != "shop" || env["CARLOS_TUNNEL_TOKEN"] != mbtTunnelToken || env["AWS_SHARED_CREDENTIALS_FILE"] != managedboot.CredentialsPath {
		t.Fatalf("host.env lost committed values: %v", env)
	}
	// Written by rename: no temp file is left beside it.
	entries, _ := os.ReadDir(f.path("/etc/carlos"))
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".") {
			t.Errorf("temp file %s left in /etc/carlos", e.Name())
		}
	}
	// The private half reaches host.env and nothing else.
	_, raw := f.heartbeat()
	var seen []string
	seen = append(seen, f.logs...)
	seen = append(seen, f.errs...)
	seen = append(seen, f.crumbs...)
	seen = append(seen, door.bodies...)
	seen = append(seen, door.headers...)
	seen = append(seen, raw)
	status, _ := os.ReadFile(f.path(managedboot.KeyStatusPath))
	seen = append(seen, string(status))
	for _, s := range seen {
		if strings.Contains(s, k.Private) {
			t.Errorf("the private key leaked into %q", s)
		}
	}
	if !strings.Contains(door.bodies[0], k.Public) {
		t.Fatalf("the registration did not carry the public key: %s", door.bodies[0])
	}
	// No failure error carries it either.
	for _, err := range []error{keyFailure(managedboot.KeyStatusObjectInvalid), &mbRegisterError{status: 409}} {
		if strings.Contains(err.Error(), k.Private) {
			t.Error("an error carries the key")
		}
	}
}

// TestManagedFleetKeyBoundedRead: the key object is fleet-writable, so root
// reads it through a hard bound. An endless object is read no further than
// MaxFleetKeyObject+1 bytes, closed, and is object_invalid: no PUT, no
// registration, and the boot completes.
func TestManagedFleetKeyBoundedRead(t *testing.T) {
	noKeyPause(t)
	for _, c := range []struct {
		name string
		body func() io.ReadCloser
	}{
		{"endless", func() io.ReadCloser { return &mbEndless{} }},
		{"one byte over", func() io.ReadCloser {
			return io.NopCloser(bytes.NewReader(bytes.Repeat([]byte(" "), managedboot.MaxFleetKeyObject+1)))
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			bucket := newKeyBucket(t)
			var bodies []io.ReadCloser
			bucket.open = func(n int) (io.ReadCloser, bool) {
				b := c.body()
				bodies = append(bodies, b)
				return b, true
			}
			door := &mbKeyDoor{}
			f := keyFixture(t, "box-1", bucket, door)
			if err := f.boot(""); err != nil {
				t.Fatal(err)
			}
			f.assertKeyFailed(managedboot.KeyStatusObjectInvalid)
			if gets, puts, deletes := bucket.counts(); gets != 1 || puts != 0 || deletes != 0 {
				t.Fatalf("gets %d puts %d deletes %d, want one bounded read and nothing written", gets, puts, deletes)
			}
			if _, calls, _ := door.registered(); calls != 0 {
				t.Fatalf("%d registrations of an oversize object", calls)
			}
			if e, ok := bodies[0].(*mbEndless); ok {
				e.mu.Lock()
				read, closed := e.read, e.closed
				e.mu.Unlock()
				if read > managedboot.MaxFleetKeyObject+1 || !closed {
					t.Fatalf("read %d bytes (bound %d), closed %v", read, managedboot.MaxFleetKeyObject+1, closed)
				}
			}
		})
	}
	t.Run("a store that cannot stream is never read whole", func(t *testing.T) {
		bucket := newKeyBucket(t)
		f := keyFixture(t, "box-1", bucket, &mbKeyDoor{})
		f.fleetStore = func(context.Context, map[string]string) (release.Store, error) {
			return mbGetOnly{bucket}, nil
		}
		if err := f.boot(""); err != nil {
			t.Fatal(err)
		}
		f.assertKeyFailed(managedboot.KeyStatusObjectUnreadable)
		if gets, puts, _ := bucket.counts(); gets != 0 || puts != 0 {
			t.Fatalf("gets %d puts %d through a store with no stream", gets, puts)
		}
	})
}

// mbGetOnly hides every optional interface of its store, Open included.
type mbGetOnly struct{ release.Store }

// TestManagedFleetKeyStatusWriteFails: the status file and host.env are
// root's local writes; failing either fails the first boot
// (bootstrap_failed, nothing run, no complete marker), whatever the key
// outcome, and the next boot completes once the write can succeed.
func TestManagedFleetKeyStatusWriteFails(t *testing.T) {
	noKeyPause(t)
	for _, c := range []struct {
		name   string
		door   *mbKeyDoor
		breakW func(f *mbFixture)
		mend   func(f *mbFixture)
		code   string
	}{
		{"status path not writable after ok", &mbKeyDoor{},
			func(f *mbFixture) { f.mkdir(managedboot.KeyStatusPath, 0o755) },
			func(f *mbFixture) { _ = os.Remove(f.path(managedboot.KeyStatusPath)) }, managedboot.KeyStatusOK},
		{"status path not writable after a refusal", &mbKeyDoor{respond: func(w http.ResponseWriter, n int) bool { w.WriteHeader(http.StatusForbidden); return true }},
			func(f *mbFixture) { f.mkdir(managedboot.KeyStatusPath, 0o755) },
			func(f *mbFixture) { _ = os.Remove(f.path(managedboot.KeyStatusPath)) }, managedboot.KeyStatusRegistrationRefused},
		{"host.env not writable", &mbKeyDoor{},
			func(f *mbFixture) { f.mkdir("/etc/carlos", 0o775) },
			func(f *mbFixture) { f.mkdir("/etc/carlos", 0o755) }, managedboot.KeyStatusOK},
	} {
		t.Run(c.name, func(t *testing.T) {
			bucket := newKeyBucket(t)
			f := keyFixture(t, "box-1", bucket, c.door)
			open := f.fleetStore
			broken := false
			f.fleetStore = func(ctx context.Context, env map[string]string) (release.Store, error) {
				if !broken {
					c.breakW(f)
					broken = true
				}
				return open(ctx, env)
			}
			if err := f.boot(""); err == nil {
				t.Fatal("the boot completed without its key status")
			}
			if got := f.lastCrumb(); got != managedboot.CodeBootstrapFailed {
				t.Fatalf("breadcrumb %q, want bootstrap_failed", got)
			}
			if f.exists(mbCompleteMarker) || f.count("bootstrap") != 0 || f.count("systemctl start") != 0 {
				t.Fatal("a boot without its key status ran on")
			}
			f.assertNotAdmitted()
			c.mend(f)
			if err := f.boot(""); err != nil {
				t.Fatal(err)
			}
			if got := f.keyStatus(); got != c.code {
				t.Fatalf("status after the mend %q, want %q", got, c.code)
			}
			if f.lastCrumb() == managedboot.CodeBootstrapFailed || !f.exists(mbCompleteMarker) {
				t.Fatalf("resumed boot did not complete: %v", f.crumbs)
			}
			if _, puts, _ := bucket.counts(); puts != 1 {
				t.Fatalf("%d PUTs across the two boots, want 1", puts)
			}
		})
	}
}

// TestManagedFleetKeyHeartbeatLogsOnce: a broken status file is logged when
// it starts, not every tick.
func TestManagedFleetKeyHeartbeatLogsOnce(t *testing.T) {
	f := keyFixture(t, "box-1", newKeyBucket(t), &mbKeyDoor{})
	f.write(managedboot.KeyStatusPath, []byte("junk\n"), 0o644)
	managedKeyLogged.Lock()
	managedKeyLogged.last = ""
	managedKeyLogged.Unlock()
	var buf bytes.Buffer
	saved := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(saved)
	for range 3 {
		if got, _ := f.heartbeat(); got != managedboot.KeyStatusUnreadable {
			t.Fatalf("managed_key %q", got)
		}
	}
	if n := strings.Count(buf.String(), "managed key status"); n != 1 {
		t.Fatalf("logged %d times over three ticks:\n%s", n, buf.String())
	}
}
