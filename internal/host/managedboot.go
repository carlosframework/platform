package host

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/hostenv"
	"github.com/carlosframework/platform/internal/managedboot"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/rootaws"
)

// carlos system managed-boot: a console-launched managed box's first
// contact, run as root by carlos-managed-boot.service on every boot.
//
// The first boot gates on the metadata firewall, attests /data, trades its
// one-time token once, stages host.env, credentials and the identity in a
// root-only directory and commits them with one rename, scrubs the token,
// installs the admission drop-ins, installs the signed stable release,
// runs its bootstrap, marks the boot complete and queues the first
// carlos-edge start. Each later boot finds the complete marker and only
// re-asserts the drop-ins and queues the edge: no network, and no check of
// /opt/carlos/carlos, whose integrity belongs to the update path from then
// on. A boot cut off part way resumes after its last durable step and never
// repeats a completed network step; one cut off before the commit has no
// token left to trade and ends at enrol_failed.

const (
	mbStagingPrefix  = "staging."
	mbCommittedDir   = managedboot.BootDir + "/committed"
	mbCompleteMarker = managedboot.BootDir + "/complete"
	mbStableRecord   = managedboot.BootDir + "/stable.json"
	mbStablePart     = managedboot.BootDir + "/stable.part"
	mbSystemdDir     = "/etc/systemd/system"
	mbEnrolDropIn    = mbSystemdDir + "/carlos-managed-boot.service.d/10-enrol.conf"
	mbEdgeUnit       = "carlos-edge.service"
	mbStableBinary   = "/opt/carlos/carlos"
	mbEtcCarlos      = "/etc/carlos"
	mbDataDir        = "/data"
	mbNft            = "/usr/sbin/nft"
	mbIMDSTable      = "carlos_managed_imds"
	mbIMDSWait       = 60 * time.Second
	mbReplyLimit     = 64 << 10
	mbScanChunk      = 1 << 20
	mbFileLimit      = 64 << 10
	mbRequestTimeout = 60 * time.Second
	// mbDoorPauseMax keeps the tries far below the edge's probe-burst
	// limit; mbArtifactPause is what the door asks of a box it has no
	// artifact slot for (its Retry-After).
	mbDoorPauseMax  = 15 * time.Second
	mbArtifactPause = 5 * time.Second
	// mbReadyMargin is how long before its token expires a box is out of
	// time: the console gives the token 30 minutes from the launch and the
	// box 20 to be ready, and reads its console output for the last time
	// when those are up.
	mbReadyMargin = 10 * time.Minute
)

// mbDoorWait bounds the whole installation of the release, waits and
// downloads together: far past the edge's 2 s registry poll and an edge
// restart, and well inside the console's 20 minute readiness limit. A
// variable so a witness can stall a download without a real wait.
var mbDoorWait = 5 * time.Minute

// mbCleanEnv is the whole environment of every child managed-boot runs.
var mbCleanEnv = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "HOME=/root"}

// mbCommitted is what the commit holds and where each file is installed.
var mbCommitted = []struct {
	name, final string
	mode        os.FileMode
	service     bool // group carlos
}{
	{"host.env", managedboot.HostEnvPath, 0o600, false},
	{"credentials", managedboot.CredentialsPath, 0o640, true},
	{"managed-box.json", managedboot.IdentityPath, 0o644, false},
}

// mbScrubTrees are where cloud-init keeps copies of the user data, and so
// of the token: each regular file in them that holds it is shredded.
var mbScrubTrees = []string{"/var/lib/cloud", "/run/cloud-init", "/var/log/cloud-init.log", "/var/log/cloud-init-output.log", managedboot.BootDir}

// errManagedBootHalted is what a test's crash hook returns: the boot stops
// there with no breadcrumb, as a power loss would.
var errManagedBootHalted = errors.New("managed boot: halted")

type managedBoot struct {
	root       string
	http       *http.Client
	now        func() time.Time
	sleep      func(ctx context.Context, d time.Duration) error
	jitter     func() time.Duration
	run        func(ctx context.Context, argv []string, env []string) error
	systemctl  func(ctx context.Context, args ...string) error
	breadcrumb func(code string)
	logf       func(format string, args ...any)
	// openStore opens the store door from the committed host.env.
	openStore func(env map[string]string) (release.Store, error)
	// dev is a directory's filesystem (st_dev).
	dev func(path string) (uint64, error)
	// uid and gid own every root file (0:0 on a box); serviceGID is
	// carlos's group, which may read the credentials.
	uid, gid, serviceGID int
	// fleetStore opens the fleet's own bucket for the secrets key step
	// (managedkey.go): no key outcome fails the boot, only a failed local
	// write does; nil skips the step.
	fleetStore func(ctx context.Context, env map[string]string) (release.Store, error)
	// crash and beforeExec are test seams.
	crash      func(step string) error
	beforeExec func()
}

// p is abs under the boot's root.
func (m *managedBoot) p(abs string) string { return filepath.Join(m.root, abs) }

func (m *managedBoot) step(name string) error {
	if m.crash != nil {
		return m.crash(name)
	}
	return nil
}

// Run is one boot of the state machine. A failure emits one breadcrumb,
// enrol_failed for the trade and bootstrap_failed for everything else, after
// the step it stopped at: the journal goes with the box, and the console
// output is all that is left of a boot that failed.
func (m *managedBoot) Run(ctx context.Context, in managedboot.LaunchInput) (err error) {
	code, at := managedboot.CodeBootstrapFailed, managedboot.StepPrepare
	defer func() {
		// A halt (test power loss) or a stop (SIGTERM, shutdown) is not an
		// outcome: the next boot carries on, so no breadcrumb.
		if err != nil && !errors.Is(err, errManagedBootHalted) && !errors.Is(err, context.Canceled) && ctx.Err() == nil {
			if errors.Is(err, errManagedBootDoor) {
				at = managedboot.StepStoreDoor
			}
			m.breadcrumb(at)
			m.breadcrumb(code)
		}
	}()
	if err = m.waitFirewall(ctx); err != nil {
		return err
	}
	complete, err := m.present(mbCompleteMarker)
	if err != nil {
		return err
	}
	if complete {
		at = managedboot.StepFinish
		return m.completePath(ctx)
	}
	if err = m.clearStaging(); err != nil {
		return err
	}
	committed, err := m.present(mbCommittedDir)
	if err != nil {
		return err
	}
	// Installation is by rename only, so every staged file and its final
	// directory must share one filesystem; checked before the token is
	// spent, and again on every resume.
	if err = m.sameFilesystem(); err != nil {
		return err
	}
	if !committed {
		at = managedboot.StepEnrol
		if in.Token == "" {
			code = managedboot.CodeEnrolFailed
			return errors.New("managed boot: no committed enrolment and no token to trade")
		}
		if err = m.step("trade"); err != nil {
			return err
		}
		reply, err := m.trade(ctx, in)
		if err != nil {
			code = managedboot.CodeEnrolFailed
			return err
		}
		if err = m.stage(in, reply); err != nil {
			if errors.Is(err, errManagedBootHalted) {
				return err
			}
			code = managedboot.CodeEnrolFailed
			return err
		}
		if err = m.step("committed"); err != nil {
			return err
		}
	}
	at = managedboot.StepInstall
	env, err := m.installCommitted(in)
	if err != nil {
		return err
	}
	at = managedboot.StepScrub
	if err = m.scrub(in); err != nil {
		return err
	}
	if err = m.step("scrubbed"); err != nil {
		return err
	}
	at = managedboot.StepKey
	if m.fleetStore != nil {
		if err = m.establishFleetKey(ctx, in, env); err != nil {
			return err
		}
	}
	if err = m.step("key"); err != nil {
		return err
	}
	at = managedboot.StepUnits
	// Before any workload unit file exists: bootstrap writes them (and the
	// stable binary's bootstrap gates its own set again before it does).
	if _, err = m.gateUnits(func() error { return m.systemctl(ctx, "daemon-reload") }); err != nil {
		return err
	}
	at = managedboot.StepRelease
	sha, err := m.stable(ctx, in, env)
	if err != nil {
		return err
	}
	m.breadcrumb(managedboot.CodeStableVerified)
	if err = m.step("stable"); err != nil {
		return err
	}
	if m.beforeExec != nil {
		m.beforeExec()
	}
	// Re-hashed immediately before its first execution.
	if got, err := mbHashExec(m.p(mbStableBinary), m.uid, m.gid); err != nil || got != sha {
		return errors.Join(errors.New("managed boot: the installed release does not match its signed digest"), err)
	}
	at = managedboot.StepBootstrap
	if err = m.run(ctx, []string{m.p(mbStableBinary), "bootstrap"}, mbCleanEnv); err != nil {
		return fmt.Errorf("managed boot: bootstrap: %w", err)
	}
	if err = m.step("bootstrapped"); err != nil {
		return err
	}
	at = managedboot.StepFinish
	if err = mbWriteRootFile(m.root, mbCompleteMarker, []byte("complete\n"), 0o600, m.uid, -1); err != nil {
		return err
	}
	if err = m.step("complete"); err != nil {
		return err
	}
	if _, err = m.finish(ctx, false); err != nil {
		return err
	}
	m.breadcrumb(managedboot.CodeJoining)
	return nil
}

// completePath is every boot after the first: no network, no digest.
func (m *managedBoot) completePath(ctx context.Context) error {
	// cloud-init writes the user data again each boot; carlos-managed-boot
	// is ordered after it. Best effort: a serving box never fails on it.
	if err := m.scrubKnown(); err != nil {
		m.logf("managed boot: scrub of cloud-init user-data copies: %v", err)
	}
	// finish reloads when a drop-in was rewritten (boot loaded the rest).
	changed, err := m.gateUnits(nil)
	if err != nil {
		return err
	}
	_, err = m.finish(ctx, changed)
	return err
}

// gateUnits installs the admission drop-ins for this binary's unit set and
// the declared named units, and the control drop-in, under the box root
// (managedGateUnitsKnown); reload, when not nil, runs after them.
func (m *managedBoot) gateUnits(reload func() error) (bool, error) {
	units, err := unitNames()
	if err != nil {
		return false, err
	}
	changed, _, err := managedGateUnitsKnown(m.root, m.uid, units, nil, reload)
	return changed, err
}

// finish removes the enrolment drop-in (the box no longer waits for the
// network to trade), reloads systemd if anything changed, and queues the
// edge. A blocking start would wait on this very unit.
func (m *managedBoot) finish(ctx context.Context, changed bool) (bool, error) {
	removed, err := m.removeEnrolDropIn()
	if err != nil {
		return false, err
	}
	if changed || removed {
		if err = m.systemctl(ctx, "daemon-reload"); err != nil {
			return false, err
		}
	}
	return removed, m.systemctl(ctx, "start", "--no-block", mbEdgeUnit)
}

func (m *managedBoot) removeEnrolDropIn() (bool, error) {
	err := os.Remove(m.p(mbEnrolDropIn))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, mbSyncDir(filepath.Dir(m.p(mbEnrolDropIn)))
}

// waitFirewall waits up to a minute for the metadata table; systemd's
// ordering normally means it is already there. Without it nothing reaches
// the network.
func (m *managedBoot) waitFirewall(ctx context.Context) error {
	deadline := m.now().Add(mbIMDSWait)
	for {
		if m.run(ctx, []string{mbNft, "list", "table", "inet", mbIMDSTable}, mbCleanEnv) == nil {
			return nil
		}
		if !m.now().Before(deadline) {
			return errors.New("managed boot: the metadata firewall is not in place")
		}
		if err := m.sleep(ctx, time.Second); err != nil {
			return err
		}
	}
}

func (m *managedBoot) present(abs string) (bool, error) {
	_, err := os.Lstat(m.p(abs))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// clearStaging shreds what a boot cut off mid-staging left behind.
func (m *managedBoot) clearStaging() error {
	entries, err := os.ReadDir(m.p(managedboot.BootDir))
	if err != nil {
		return err
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), mbStagingPrefix) {
			if err := mbRemoveTree(m.root, managedboot.BootDir+"/"+e.Name(), m.uid); err != nil {
				return err
			}
		}
	}
	return nil
}

// attest reports what /data holds before anything writes under it: absent
// or an empty real directory is empty; a symlink or any other file type is
// not.
func (m *managedBoot) attest() (bool, int) {
	st, err := os.Lstat(m.p(mbDataDir))
	if errors.Is(err, os.ErrNotExist) {
		return true, 0
	}
	if err != nil || !st.IsDir() {
		return false, 1
	}
	entries, err := os.ReadDir(m.p(mbDataDir))
	if err != nil {
		return false, 1
	}
	return len(entries) == 0, len(entries)
}

// trade sends the one enrolment request, retrying only what the console
// says left the token unused (503, 429) and what never reached it
// (transport errors, gateway failures), never past the token's expiry. A
// 200 is consumed once: a reply that fails its checks is terminal.
func (m *managedBoot) trade(ctx context.Context, in managedboot.LaunchInput) (managedboot.EnrolReply, error) {
	empty, entries := m.attest()
	body, err := json.Marshal(managedboot.EnrolRequest{Token: in.Token, DataDirEmpty: empty, DataDirEntries: entries})
	if err != nil {
		return managedboot.EnrolReply{}, err
	}
	url := in.Frozen.ConsoleOrigin + managedboot.EnrolPath
	pending := false
	for {
		now := m.now()
		if !now.Before(in.Expires) {
			return managedboot.EnrolReply{}, errors.New("managed boot: the enrolment token expired before the trade")
		}
		status, header, raw, err := m.post(ctx, url, body)
		var wait time.Duration
		switch {
		case err != nil:
			wait = m.jitter()
		case status == http.StatusOK:
			var reply managedboot.EnrolReply
			if json.Unmarshal(raw, &reply) != nil {
				return managedboot.EnrolReply{}, errors.New("managed boot: the enrolment reply is not readable")
			}
			if err := managedboot.CheckReply(in, reply); err != nil {
				return managedboot.EnrolReply{}, err
			}
			return reply, nil
		case status == http.StatusServiceUnavailable:
			wait = retryAfter(header, 5*time.Second)
		case status == http.StatusTooManyRequests:
			wait = retryAfter(header, 60*time.Second)
		case status == http.StatusInternalServerError || status == http.StatusBadGateway || status == http.StatusGatewayTimeout:
			wait = m.jitter()
		default:
			return managedboot.EnrolReply{}, fmt.Errorf("managed boot: the console refused the enrolment (%d)", status)
		}
		if !pending {
			m.breadcrumb(managedboot.CodeEnrolPending)
			pending = true
		}
		if left := in.Expires.Sub(m.now()); wait > left {
			wait = left
		}
		if err := m.sleep(ctx, wait); err != nil {
			return managedboot.EnrolReply{}, err
		}
	}
}

func (m *managedBoot) post(ctx context.Context, url string, body []byte) (int, http.Header, []byte, error) {
	ctx, cancel := context.WithTimeout(ctx, mbRequestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return 0, nil, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := m.http.Do(req)
	if err != nil {
		// Only the class reaches the journal: never the URL, body or
		// headers, though the token is only in the body.
		class := mbTransportClass(err)
		m.logf("managed boot: enrolment request failed: %s", class)
		return 0, nil, nil, errors.New("managed boot: enrolment request failed (" + class + ")")
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, mbReplyLimit+1))
	if err != nil || len(raw) > mbReplyLimit {
		return 0, nil, nil, errors.New("managed boot: enrolment reply failed")
	}
	return resp.StatusCode, resp.Header, raw, nil
}

// retryAfter is the header's whole seconds, else def, bounded to 1-300 s.
func retryAfter(h http.Header, def time.Duration) time.Duration {
	n, err := strconv.Atoi(strings.TrimSpace(h.Get("Retry-After")))
	if err != nil || n < 1 {
		return def
	}
	return time.Duration(min(n, 300)) * time.Second
}

// mbTransportClass names what kind of transport failure err is, with no
// value from it: dns, tls-trust, tls, timeout, dial or transport.
func mbTransportClass(err error) string {
	var dnsErr *net.DNSError
	var unknownCA x509.UnknownAuthorityError
	var hostname x509.HostnameError
	var invalid x509.CertificateInvalidError
	var verify *tls.CertificateVerificationError
	var record tls.RecordHeaderError
	var opErr *net.OpError
	var timeout interface{ Timeout() bool }
	switch {
	case errors.As(err, &dnsErr):
		return "dns"
	case errors.As(err, &unknownCA) || errors.As(err, &hostname) || errors.As(err, &invalid) || errors.As(err, &verify):
		return "tls-trust"
	case errors.As(err, &record):
		return "tls"
	case errors.As(err, &timeout) && timeout.Timeout():
		return "timeout"
	case errors.As(err, &opErr) && opErr.Op == "dial":
		return "dial"
	}
	return "transport"
}

// mbJitter is 1-30 s.
func mbJitter() time.Duration {
	n, err := rand.Int(rand.Reader, big.NewInt(30))
	if err != nil {
		return 15 * time.Second
	}
	return time.Duration(n.Int64()+1) * time.Second
}

// stage writes the trade's files into a fresh root-only directory, syncs
// each and the directory, then commits them with one rename.
func (m *managedBoot) stage(in managedboot.LaunchInput, reply managedboot.EnrolReply) error {
	id := managedboot.IdentityOf(in)
	env, err := managedboot.ManagedHostEnv(id, reply, in.Frozen, "")
	if err != nil {
		return err
	}
	hostEnv, err := hostenv.Render(env)
	if err != nil {
		return errors.New("managed boot: host.env does not render")
	}
	creds, err := managedboot.RenderCredentials(reply.Credentials)
	if err != nil {
		return err
	}
	if parsed, err := rootaws.ParseStaticCredentials(creds); err != nil || parsed.AccessKeyID != reply.Credentials.ID || parsed.SecretAccessKey != string(reply.Credentials.Secret) {
		return errors.New("managed boot: the credentials do not render")
	}
	identity, err := managedboot.EncodeIdentity(id)
	if err != nil {
		return err
	}
	if err = mbEnsureDir(m.root, mbEtcCarlos, 0o755, m.uid); err != nil {
		return err
	}
	var suffix [8]byte
	if _, err = rand.Read(suffix[:]); err != nil {
		return err
	}
	staging := managedboot.BootDir + "/" + mbStagingPrefix + hex.EncodeToString(suffix[:])
	if err = mbEnsureDir(m.root, staging, 0o700, m.uid); err != nil {
		return err
	}
	bodies := map[string][]byte{"host.env": hostEnv, "credentials": creds, "managed-box.json": identity}
	for n, f := range mbCommitted {
		group := -1
		if f.service {
			group = m.serviceGID
		}
		if err = mbWriteRootFile(m.root, staging+"/"+f.name, bodies[f.name], f.mode, m.uid, group); err != nil {
			return err
		}
		if n == 0 {
			if err = m.step("staging-partial"); err != nil {
				return err
			}
		}
	}
	if err = mbSyncDir(m.p(staging)); err != nil {
		return err
	}
	if err = os.Rename(m.p(staging), m.p(mbCommittedDir)); err != nil {
		return err
	}
	return mbSyncDir(m.p(managedboot.BootDir))
}

// installCommitted moves each committed file to its final path (a later
// boot finds the ones already moved there), checks all three, and creates
// root's admission directory. It returns the host.env values.
func (m *managedBoot) installCommitted(in managedboot.LaunchInput) (map[string]string, error) {
	if err := mbEnsureDir(m.root, mbEtcCarlos, 0o755, m.uid); err != nil {
		return nil, err
	}
	bodies := map[string][]byte{}
	for _, f := range mbCommitted {
		if err := m.installOne(f.name, f.final, f.mode); err != nil {
			return nil, err
		}
		body, err := mbReadRootFile(m.root, f.final, m.uid, mbFileLimit, f.mode)
		if err != nil {
			return nil, err
		}
		bodies[f.name] = body
	}
	id, err := managedboot.ParseIdentity(bodies["managed-box.json"])
	if err != nil || id != managedboot.IdentityOf(in) {
		return nil, errors.New("managed boot: the installed identity is not this box's")
	}
	if _, err = rootaws.ParseStaticCredentials(bodies["credentials"]); err != nil {
		return nil, errors.New("managed boot: the installed credentials are not readable")
	}
	env, err := hostenv.Parse(bodies["host.env"])
	if err != nil {
		return nil, errors.New("managed boot: the installed host.env is not readable")
	}
	if env["CARLOS_FLEET"] != in.Fleet || env["CARLOS_FLEET_BOX"] != in.Label || env["CARLOS_RELEASE_PUBKEY"] != in.Frozen.ReleasePubkey {
		return nil, errors.New("managed boot: the installed host.env is not this box's")
	}
	if err = mbEnsureDir(m.root, managedboot.RootAdmissionDir, 0o700, m.uid); err != nil {
		return nil, err
	}
	return env, nil
}

// installOne moves one committed file to its final path by rename alone.
// A committed source is never modified in place, so it is always whole:
// present, it is the truth, and it is renamed over whatever the final path
// holds, unless that already holds the same bytes, when the source is only
// unlinked. Absent, an earlier boot moved it. Each step is a seam for the
// interruption witnesses.
func (m *managedBoot) installOne(name, final string, mode os.FileMode) error {
	src := mbCommittedDir + "/" + name
	ok, err := m.present(src)
	if err != nil || !ok {
		return err
	}
	if have, err := mbReadRootFile(m.root, final, m.uid, mbFileLimit, mode); err == nil {
		if want, err := mbReadRootFile(m.root, src, m.uid, mbFileLimit, mode); err == nil && bytes.Equal(have, want) {
			if err = os.Remove(m.p(src)); err != nil {
				return err
			}
			return mbSyncDir(m.p(mbCommittedDir))
		}
	}
	if err = os.Rename(m.p(src), m.p(final)); err != nil {
		return fmt.Errorf("managed boot: install %s: %w", name, err)
	}
	if err = m.step("install-renamed:" + name); err != nil {
		return err
	}
	if err = mbSyncDir(filepath.Dir(m.p(final))); err != nil {
		return err
	}
	if err = mbSyncDir(m.p(mbCommittedDir)); err != nil {
		return err
	}
	return m.step("install-synced:" + name)
}

// mbSameFS are the directories installation renames between.
var mbSameFS = []string{managedboot.BootDir, mbEtcCarlos, filepath.Dir(managedboot.RootAdmissionDir), "/opt/carlos"}

// sameFilesystem makes /etc/carlos and /opt/carlos (root-owned) and
// refuses unless every directory in mbSameFS is on BootDir's filesystem.
func (m *managedBoot) sameFilesystem() error {
	for _, d := range []string{mbEtcCarlos, "/opt/carlos"} {
		if err := mbEnsureDir(m.root, d, 0o755, m.uid); err != nil {
			return err
		}
	}
	want, err := m.dev(m.p(mbSameFS[0]))
	if err != nil {
		return err
	}
	for _, d := range mbSameFS[1:] {
		got, err := m.dev(m.p(d))
		if err != nil {
			return err
		}
		if got != want {
			return fmt.Errorf("managed boot: %s is not on the boot directory's filesystem", d)
		}
	}
	return nil
}

// mbUserDataCopies are cloud-init's copies of the user data, by name under
// each /var/lib/cloud/instances/<id>/. obj.pkl is not one of them to
// remove: without it cloud-init rediscovers the datasource and writes
// every copy again.
var mbUserDataCopies = []string{"user-data.txt", "user-data.txt.i", "scripts/part-001"}

// scrubKnown shreds cloud-init's user-data copies by path; it needs no token.
func (m *managedBoot) scrubKnown() error {
	instances := m.p("/var/lib/cloud/instances")
	entries, err := os.ReadDir(instances)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var errs []error
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		for _, c := range mbUserDataCopies {
			path := filepath.Join(instances, e.Name(), c)
			st, err := os.Lstat(path)
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err == nil && st.Mode().IsRegular() {
				err = mbShred(path)
			}
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// scrub shreds every copy of the token cloud-init and the seed left on
// disk, removes the seed request and rewrites the boot input without the
// token, last: a scrubbed boot input means the token-wide scan is done.
// The by-path shred runs on every incomplete boot, token or not.
func (m *managedBoot) scrub(in managedboot.LaunchInput) error {
	if err := m.scrubKnown(); err != nil {
		return fmt.Errorf("managed boot: scrub cloud-init user-data copies: %w", err)
	}
	if in.Token == "" {
		return nil
	}
	token := []byte(in.Token)
	for _, tree := range mbScrubTrees {
		err := filepath.WalkDir(m.p(tree), func(path string, d fs.DirEntry, err error) error {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			if err != nil {
				return err
			}
			if !d.Type().IsRegular() || path == m.p(managedboot.BootInputPath) || d.Name() == "obj.pkl" {
				return nil
			}
			holds, err := mbHolds(path, token)
			if err != nil || !holds {
				return err
			}
			return mbShred(path)
		})
		if err != nil {
			return fmt.Errorf("managed boot: scrub %s: %w", tree, err)
		}
	}
	if ok, err := m.present(managedboot.SeedRequestPath); err != nil {
		return err
	} else if ok {
		if err = mbShred(m.p(managedboot.SeedRequestPath)); err != nil {
			return err
		}
	}
	scrubbed, err := managedboot.EncodeScrubbedBootInput(in)
	if err != nil {
		return err
	}
	return mbWriteRootFile(m.root, managedboot.BootInputPath, scrubbed, 0o600, m.uid, -1)
}

// mbHolds reports whether a regular file holds needle, reading it in
// bounded chunks whatever its size; a match across a chunk boundary is
// found through the carried tail.
func mbHolds(path string, needle []byte) (bool, error) {
	f, err := mbOpenRegular(path)
	if err != nil {
		return false, err
	}
	defer f.Close()
	buf := make([]byte, mbScanChunk+len(needle))
	carry := 0
	for {
		n, err := f.Read(buf[carry:])
		if bytes.Contains(buf[:carry+n], needle) {
			return true, nil
		}
		if err == io.EOF {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		keep := min(len(needle)-1, carry+n)
		copy(buf, buf[carry+n-keep:carry+n])
		carry = keep
	}
}

// mbStable is the record of the release this boot installed.
type mbStable struct {
	Version string `json:"version"`
	SHA256  string `json:"sha256"`
}

// stable installs the signed stable release once; a resumed boot whose
// record still matches the installed binary makes no store call.
func (m *managedBoot) stable(ctx context.Context, in managedboot.LaunchInput, env map[string]string) (string, error) {
	if raw, err := mbReadRootFile(m.root, mbStableRecord, m.uid, mbFileLimit, 0o600); err == nil {
		var rec mbStable
		if json.Unmarshal(raw, &rec) == nil && rec.SHA256 != "" {
			if got, err := mbHashExec(m.p(mbStableBinary), m.uid, m.gid); err == nil && got == rec.SHA256 {
				return rec.SHA256, nil
			}
		}
	}
	pub, err := base64.StdEncoding.DecodeString(in.Frozen.ReleasePubkey)
	if err != nil || len(pub) != ed25519.PublicKeySize {
		return "", errors.New("managed boot: the frozen release key is not a key")
	}
	s, err := m.openStore(env)
	if err != nil {
		return "", err
	}
	wait := min(mbDoorWait, in.Expires.Add(-mbReadyMargin).Sub(m.now()))
	version, sha, err := m.installStable(ctx, s, ed25519.PublicKey(pub), wait)
	if err != nil {
		return "", err
	}
	rec, err := json.Marshal(mbStable{Version: version, SHA256: sha})
	if err != nil {
		return "", err
	}
	if err = mbWriteRootFile(m.root, mbStableRecord, rec, 0o600, m.uid, -1); err != nil {
		return "", err
	}
	return sha, nil
}

// errManagedBootDoor is a boot whose store door never served the release.
var errManagedBootDoor = errors.New("managed boot: the store door did not serve the release")

// installStable is installManagedStableAs, waiting out a store door that is
// not ready for this box. The console records the box's credential as it
// answers the trade, and the edge learns it from its next registry poll;
// until then the door answers it 404, as it answers every refusal, and a
// box is here within a second or two of its trade. So a read the store
// failed is tried again until wait has passed, which also ends a read
// that stalls. A release the store did serve and the box refused (its
// signature, channel, artifact or digest) is final at once.
func (m *managedBoot) installStable(ctx context.Context, s release.Store, pub ed25519.PublicKey, wait time.Duration) (string, string, error) {
	deadline := m.now().Add(wait)
	bounded, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	for pause := time.Second; ; pause = min(2*pause, mbDoorPauseMax) {
		reads := &mbStoreReads{Store: s}
		version, sha, err := installManagedStableAs(bounded, reads, pub, m.root, m.uid, m.gid)
		if err == nil || ctx.Err() != nil || reads.err == nil {
			return version, sha, err
		}
		if reads.artifact {
			pause = max(pause, mbArtifactPause)
		}
		if bounded.Err() != nil || !m.now().Add(pause).Before(deadline) {
			return "", "", errors.Join(errManagedBootDoor, err)
		}
		m.logf("managed boot: the store door is not serving the release yet, trying again: %v", err)
		if serr := m.sleep(bounded, pause); serr != nil {
			if ctx.Err() == nil {
				serr = errors.Join(errManagedBootDoor, err)
			}
			return "", "", serr
		}
	}
}

// mbDoorStore opens the store door with the committed host.env's tunnel.
func mbDoorStore(env map[string]string) (release.Store, error) {
	getenv := func(k string) string { return env[k] }
	return openFleetDoorStore(getenv, FleetIdentity{Fleet: env["CARLOS_FLEET"], Label: env["CARLOS_FLEET_BOX"]})
}
