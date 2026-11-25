package host

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/hostenv"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/managedboot"
	"github.com/carlosframework/platform/internal/release"
)

// The fleet secrets key step of a managed box's first boot (managed fleets
// 2b-2 Task 4). Root, after the scrub and before bootstrap:
//
//  1. reads system/fleet-secrets-key.json from the fleet's own bucket with
//     the fleet user's committed credentials;
//  2. absent, mints a pair and writes it create-only; a lost race or an
//     answerless PUT is settled by reading the object again and adopting
//     what is stored, so every box of the fleet installs the one key and no
//     box ever writes over an existing object;
//  3. registers the public half at the console's managed key door, which
//     accepts only the fleet's first key;
//  4. writes CARLOS_SECRETS_KEY into host.env and the status code to
//     KeyStatusPath.
//
// No failure here fails the boot. It writes the failure's code instead, and
// host.env gets no key: the agent's config sync stays off, the heartbeat
// carries the code, and the console's storage check fails with its reason,
// so the box never reaches ready and never runs a workload. The private
// half is never logged, put in an error, or sent anywhere but host.env.

const (
	// mbKeyDeadline bounds the whole step, registration retries included.
	mbKeyDeadline = 5 * time.Minute
	// mbKeyGetAttempts bounds the reads of the object per decision.
	mbKeyGetAttempts = 3
	// mbKeyReplyLimit bounds the door's answer.
	mbKeyReplyLimit = 4 << 10
)

// mbKeyPause is the wait between two reads of the object; a variable so
// witnesses run without real waits.
var mbKeyPause = 2 * time.Second

// mbKeyFailure is a key step failure, by status code only.
type mbKeyFailure struct{ code string }

func (f *mbKeyFailure) Error() string { return "managed boot: fleet secrets key: " + f.code }

func keyFailure(code string) error { return &mbKeyFailure{code: code} }

// keyFailureCode is err's status code; any other error is unreadable.
func keyFailureCode(err error) string {
	var f *mbKeyFailure
	if errors.As(err, &f) {
		return f.code
	}
	return managedboot.KeyStatusObjectUnreadable
}

// ensureFleetKey returns the fleet's one key from s, the fleet's bucket:
// the stored object when there is one, else a minted pair written
// create-only. A PUT that loses (ErrCASConflict) or has no clear answer is
// followed by a read, and the stored object is adopted; only an answerless
// PUT whose read finds nothing is tried once more, create-only. There is
// never a second PUT over an existing object, and nothing is deleted.
func ensureFleetKey(ctx context.Context, s release.Store, id managedboot.Identity) (managedboot.FleetKey, error) {
	k, found, err := getFleetKey(ctx, s, id.Fleet)
	if err != nil || found {
		return k, err
	}
	minted, err := managedboot.MintFleetKey(id)
	if err != nil {
		return managedboot.FleetKey{}, keyFailure(managedboot.KeyStatusObjectUnreadable)
	}
	body, err := managedboot.EncodeFleetKey(minted)
	if err != nil {
		return managedboot.FleetKey{}, keyFailure(managedboot.KeyStatusObjectUnreadable)
	}
	for range 2 {
		putCtx, cancel := context.WithTimeout(ctx, mbRequestTimeout)
		_, err = s.Put(putCtx, managedboot.FleetKeyObject, body, "")
		cancel()
		if err == nil {
			return minted, nil
		}
		// Lost the race, or no answer: what is stored decides.
		k, found, gerr := getFleetKey(ctx, s, id.Fleet)
		if gerr != nil || found {
			return k, gerr
		}
		if errors.Is(err, release.ErrCASConflict) || ctx.Err() != nil {
			// The create-only PUT says an object exists, yet it reads as
			// absent: nothing is written again.
			break
		}
	}
	return managedboot.FleetKey{}, keyFailure(managedboot.KeyStatusObjectUnreadable)
}

// getFleetKey reads and validates the stored object: found false with no
// error when it is absent. A read that keeps failing is object_unreadable;
// a body over managedboot.MaxFleetKeyObject, or one that does not validate
// for fleet, is object_invalid at once, with no further read.
func getFleetKey(ctx context.Context, s release.Store, fleet string) (managedboot.FleetKey, bool, error) {
	for attempt := range mbKeyGetAttempts {
		if attempt > 0 && mbKeyPause > 0 {
			t := time.NewTimer(mbKeyPause)
			select {
			case <-ctx.Done():
				t.Stop()
				return managedboot.FleetKey{}, false, keyFailure(managedboot.KeyStatusObjectUnreadable)
			case <-t.C:
			}
		}
		raw, err := readFleetKeyObject(ctx, s)
		switch {
		case errors.Is(err, os.ErrNotExist):
			return managedboot.FleetKey{}, false, nil
		case errors.Is(err, errFleetKeyOversize):
			return managedboot.FleetKey{}, false, keyFailure(managedboot.KeyStatusObjectInvalid)
		case errors.Is(err, errFleetKeyNoStream):
			return managedboot.FleetKey{}, false, keyFailure(managedboot.KeyStatusObjectUnreadable)
		case err != nil:
			continue
		}
		k, err := managedboot.ParseFleetKey(raw, fleet)
		if err != nil {
			return managedboot.FleetKey{}, false, keyFailure(managedboot.KeyStatusObjectInvalid)
		}
		return k, true, nil
	}
	return managedboot.FleetKey{}, false, keyFailure(managedboot.KeyStatusObjectUnreadable)
}

var (
	errFleetKeyOversize = errors.New("managed boot: the fleet key object is too large")
	errFleetKeyNoStream = errors.New("managed boot: the fleet bucket cannot stream")
)

// readFleetKeyObject streams the key object through a hard bound: the
// object is fleet-writable, so root never reads more than
// MaxFleetKeyObject+1 bytes of it (Store.Get would read the whole body into
// memory first). A store that cannot stream is refused, never read whole.
func readFleetKeyObject(ctx context.Context, s release.Store) ([]byte, error) {
	o, ok := s.(release.Opener)
	if !ok {
		return nil, errFleetKeyNoStream
	}
	ctx, cancel := context.WithTimeout(ctx, mbRequestTimeout)
	defer cancel()
	body, _, err := o.Open(ctx, managedboot.FleetKeyObject)
	if err != nil {
		return nil, err
	}
	defer body.Close()
	raw, err := io.ReadAll(io.LimitReader(body, managedboot.MaxFleetKeyObject+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > managedboot.MaxFleetKeyObject {
		return nil, errFleetKeyOversize
	}
	return raw, nil
}

// mbRegisterError is one registration exchange that did not succeed:
// retry says the console did not decide (503, 429, gateway failures, no
// answer), and wait is its Retry-After when it gave one.
type mbRegisterError struct {
	status int
	retry  bool
	wait   time.Duration
}

func (e *mbRegisterError) Error() string {
	if e.status == 0 {
		return "managed boot: fleet key registration: no answer"
	}
	return fmt.Sprintf("managed boot: fleet key registration: %d", e.status)
}

// registerFleetKey is one registration of pub, the fleet's public key, at
// the console's managed key door: the box's own fleet, label and operation,
// with its tunnel token as the bearer. A 200 counts only when it names the
// box's fleet and the fingerprint of pub.
func registerFleetKey(ctx context.Context, c *http.Client, origin, tunnelToken string, id managedboot.Identity, pub string) error {
	want, err := appconfig.PublicFingerprint(pub)
	if err != nil {
		return &mbRegisterError{}
	}
	body, err := json.Marshal(managedboot.FleetKeyRequest{Fleet: id.Fleet, Label: id.Label, Op: id.Op, Pubkey: pub})
	if err != nil {
		return &mbRegisterError{}
	}
	ctx, cancel := context.WithTimeout(ctx, mbRequestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, origin+managedboot.FleetKeyPath, bytes.NewReader(body))
	if err != nil {
		return &mbRegisterError{}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+tunnelToken)
	resp, err := c.Do(req)
	if err != nil {
		return &mbRegisterError{retry: true}
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, mbKeyReplyLimit+1))
	if err != nil || len(raw) > mbKeyReplyLimit {
		return &mbRegisterError{status: resp.StatusCode, retry: true}
	}
	switch resp.StatusCode {
	case http.StatusOK:
		var reply managedboot.FleetKeyReply
		if json.Unmarshal(raw, &reply) != nil || reply.Fleet != id.Fleet || reply.Fingerprint != want {
			return &mbRegisterError{status: resp.StatusCode}
		}
		return nil
	case http.StatusServiceUnavailable:
		return &mbRegisterError{status: resp.StatusCode, retry: true, wait: retryAfter(resp.Header, 5*time.Second)}
	case http.StatusTooManyRequests:
		return &mbRegisterError{status: resp.StatusCode, retry: true, wait: retryAfter(resp.Header, 60*time.Second)}
	case http.StatusInternalServerError, http.StatusBadGateway, http.StatusGatewayTimeout:
		return &mbRegisterError{status: resp.StatusCode, retry: true}
	}
	return &mbRegisterError{status: resp.StatusCode}
}

// establishFleetKey is the key step. No key outcome fails the boot: every
// one ends in a status code at KeyStatusPath, and host.env holds the key
// only for ok. A local write that fails (host.env or the status file) does
// fail it, as every other root write of the first boot does, so no box
// completes its first boot without a status file. A stop (SIGTERM,
// shutdown) writes nothing: the next boot repeats the step, which only
// reads and adopts what the first attempt stored.
func (m *managedBoot) establishFleetKey(ctx context.Context, in managedboot.LaunchInput, env map[string]string) error {
	deadline := m.now().Add(mbKeyDeadline)
	stepCtx, cancel := context.WithTimeout(ctx, mbKeyDeadline)
	defer cancel()
	code, key := m.fleetKeyOutcome(stepCtx, in, env, deadline)
	if err := ctx.Err(); err != nil {
		return err
	}
	return m.installFleetKey(key, code)
}

// fleetKeyOutcome ensures and registers the key: the code, and the key
// only when the code is ok.
func (m *managedBoot) fleetKeyOutcome(ctx context.Context, in managedboot.LaunchInput, env map[string]string, deadline time.Time) (string, *managedboot.FleetKey) {
	id := managedboot.IdentityOf(in)
	s, err := m.fleetStore(ctx, env)
	if err != nil {
		return managedboot.KeyStatusObjectUnreadable, nil
	}
	k, err := ensureFleetKey(ctx, s, id)
	if err != nil {
		return keyFailureCode(err), nil
	}
	// Registered only once the object is confirmed: written by this PUT or
	// read back from the bucket.
	for {
		err := registerFleetKey(ctx, m.http, in.Frozen.ConsoleOrigin, env["CARLOS_TUNNEL_TOKEN"], id, k.Public)
		if err == nil {
			return managedboot.KeyStatusOK, &k
		}
		var re *mbRegisterError
		if !errors.As(err, &re) || !re.retry {
			return managedboot.KeyStatusRegistrationRefused, nil
		}
		wait := re.wait
		if wait == 0 {
			wait = m.jitter()
		}
		if !m.now().Add(wait).Before(deadline) {
			return managedboot.KeyStatusRegistrationUnavailable, nil
		}
		if m.sleep(ctx, wait) != nil {
			return managedboot.KeyStatusRegistrationUnavailable, nil
		}
	}
}

// installFleetKey writes host.env with CARLOS_SECRETS_KEY (k) or without it
// (nil), atomically and only if it changes, then the status code. Either
// write failing is the step's error.
func (m *managedBoot) installFleetKey(k *managedboot.FleetKey, code string) error {
	if err := m.writeHostEnvKey(k); err != nil {
		return fmt.Errorf("managed boot: fleet secrets key: %w", err)
	}
	status, err := managedboot.EncodeKeyStatus(code)
	if err != nil {
		return err
	}
	if err = mbWriteRootFile(m.root, managedboot.KeyStatusPath, status, 0o644, m.uid, -1); err != nil {
		return fmt.Errorf("managed boot: fleet secrets key status: %w", err)
	}
	m.logf("managed boot: fleet secrets key: %s", code)
	return nil
}

func (m *managedBoot) writeHostEnvKey(k *managedboot.FleetKey) error {
	raw, err := mbReadRootFile(m.root, managedboot.HostEnvPath, m.uid, mbFileLimit, 0o600)
	if err != nil {
		return errors.New("managed boot: host.env is not readable")
	}
	env, err := hostenv.Parse(raw)
	if err != nil {
		return errors.New("managed boot: host.env is not readable")
	}
	next, err := managedboot.WithSecretsKey(env, k)
	if err != nil {
		return err
	}
	if next["CARLOS_SECRETS_KEY"] == env["CARLOS_SECRETS_KEY"] {
		return nil
	}
	body, err := hostenv.Render(next)
	if err != nil {
		return errors.New("managed boot: host.env does not render")
	}
	return mbWriteRootFile(m.root, managedboot.HostEnvPath, body, 0o600, m.uid, -1)
}

// mbFleetStore is the fleet's own bucket, opened with the fleet user's
// committed static credentials: lease.NewFilesStore reads root's AWS
// configuration through rootaws, whose only file is /etc/carlos/credentials.
// It carries no change index, so the key PUT bumps nothing.
func mbFleetStore(ctx context.Context, env map[string]string) (release.Store, error) {
	if env["AWS_SHARED_CREDENTIALS_FILE"] != managedboot.CredentialsPath || env["CARLOS_HIBERNATE_BUCKET"] == "" || env["CARLOS_HIBERNATE_REGION"] == "" {
		return nil, errors.New("managed boot: host.env names no fleet bucket")
	}
	return lease.NewFilesStore(ctx, env["CARLOS_HIBERNATE_BUCKET"], env["CARLOS_HIBERNATE_REGION"])
}

// managedKeyStatusRoot and managedKeyStatusOwner are where the agent reads
// root's key status and whose it must be: "/" and root on a box.
var (
	managedKeyStatusRoot  = "/"
	managedKeyStatusOwner = 0
)

// managedKeyLogged is the last status-file problem managedKeyHeartbeat
// logged: it logs a problem when it starts or changes, not every tick.
var managedKeyLogged struct {
	sync.Mutex
	last string
}

// managedKeyHeartbeat is the heartbeat's managed_key: "" off a managed box
// (no status file), root's code when it is well formed, and
// status_unreadable for a file that is there but not root's record.
func managedKeyHeartbeat() string {
	code, present, err := managedboot.LoadKeyStatus(managedKeyStatusRoot, managedKeyStatusOwner)
	problem := ""
	if err != nil {
		problem = err.Error()
	}
	managedKeyLogged.Lock()
	if problem != managedKeyLogged.last {
		if problem != "" {
			log.Printf("agent: managed key status: %s", problem)
		}
		managedKeyLogged.last = problem
	}
	managedKeyLogged.Unlock()
	if !present && err == nil {
		return ""
	}
	if err != nil {
		return managedboot.KeyStatusUnreadable
	}
	return code
}
