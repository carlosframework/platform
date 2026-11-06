//go:build linux && rootrunner

package host

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

const (
	g2Root                = "/var/lib/g2fix"
	g2Host                = "pool.g2fix.test"
	g2AbsentOldHost       = "fresh-old.g2fix.test"
	g2AbsentRowHost       = "fresh-row.g2fix.test"
	g2Alias               = "alias.g2fix.test"
	g2Regional            = "pool.ie.g2fix.test"
	g2Account             = "bab"
	g2App                 = "g2witness"
	g2Version             = "a0123456"
	g2Deploy              = "g2fix-deployment"
	g2Data                = "g2fix-data"
	g2Access              = "g2fix-access"
	g2Secret              = "g2fix-secret-only-disposable-minio"
	g2PoolViolation       = "G2_POOL_VIOLATION"
	g2EnvironmentNotReady = "G2_ENVIRONMENT_NOT_READY"
	g2FixtureError        = "G2_FIXTURE_ERROR"
	g2IsolationTimeout    = 180 * time.Second
	g2PeerTimeout         = g2IsolationTimeout + 180*time.Second
)

type g2Config struct {
	Idle                                                    string
	Certificate, CertificateKey, CA, SecretsKey, ReleasePub string
	Records                                                 []provision.Record
}

type g2State struct {
	IID, Ref, AgentPID, AgentCgroup, Pools string
	Rows                                   []registry.Route
	TenantPIDs                             map[string]string
	TenantCgroups                          map[string]string
	Owed                                   []string
	AgentJournal                           string
	Isolation                              []g2IsolationEvidence
	IsolationError                         string
}

type g2ProbeSample struct {
	Elapsed time.Duration            `json:"elapsed_ns"`
	Error   string                   `json:"error,omitempty"`
	Report  *instancectl.ProbeReport `json:"report,omitempty"`
}

type g2IsolationEvidence struct {
	Role, IID, Action  string
	Source, AgentState string
	StartedAt          time.Time       `json:"started_at"`
	Elapsed            time.Duration   `json:"elapsed_ns"`
	Ready              bool            `json:"ready"`
	History            []g2ProbeSample `json:"history"`
}

func g2WaitIsolation(ctx context.Context, interval time.Duration, ready func(context.Context) error) (g2IsolationEvidence, error) {
	started := time.Now()
	evidence := g2IsolationEvidence{StartedAt: started}
	for ctx.Err() == nil {
		err := ready(ctx)
		if err == nil {
			err = ctx.Err()
		}
		sample := g2ProbeSample{Elapsed: time.Since(started)}
		if err != nil {
			sample.Error = err.Error()
			var refused *instancectl.NotReadyError
			if errors.As(err, &refused) {
				report := refused.Report
				sample.Report = &report
			}
		}
		evidence.History = append(evidence.History, sample)
		if err == nil {
			evidence.Ready = true
			evidence.Elapsed = time.Since(started)
			return evidence, nil
		}
		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
		case <-timer.C:
		}
	}
	evidence.Elapsed = time.Since(started)
	raw, _ := json.Marshal(evidence)
	return evidence, fmt.Errorf("%s: %v; %s", g2EnvironmentNotReady, ctx.Err(), raw)
}

func g2IsolationJournal(raw []byte, invocation, pid string, uid int) error {
	const passed = "layout: no intent recorded -> nested by default (CARLOS_LAYOUT_DEFAULT unset or nested; record `carlos system layout revert` to opt out)"
	const blocked = "layout: no intent recorded; nested by default is not in force -> "
	verdict := fmt.Errorf("no isolation verdict from edge invocation %s pid %s", invocation, pid)
	seen := false
	dec := json.NewDecoder(bytes.NewReader(raw))
	for {
		var entry struct {
			Message    string `json:"MESSAGE"`
			Invocation string `json:"_SYSTEMD_INVOCATION_ID"`
			PID        string `json:"_PID"`
			UID        string `json:"_UID"`
			Unit       string `json:"_SYSTEMD_UNIT"`
		}
		if err := dec.Decode(&entry); errors.Is(err, io.EOF) {
			return verdict
		} else if err != nil {
			return fmt.Errorf("isolation journal: %w", err)
		}
		if entry.Invocation != invocation || entry.PID != pid || entry.UID != strconv.Itoa(uid) || entry.Unit != "carlos-edge.service" {
			continue
		}
		// journalctl --reverse puts the current verdict before older ones.
		if seen {
			continue
		}
		message := entry.Message
		if len(message) >= 20 {
			if _, err := time.Parse("2006/01/02 15:04:05 ", message[:20]); err == nil {
				message = message[20:]
			}
		}
		switch {
		case message == passed:
			verdict, seen = nil, true
		case strings.HasPrefix(message, blocked):
			verdict, seen = errors.New(message), true
		}
	}
}

func g2PublishedIsolation(ctx context.Context, uid int, run func(context.Context, string, ...string) ([]byte, error)) error {
	state := func() ([]byte, error) {
		return run(ctx, "systemctl", "show", "carlos-edge.service", "--property=ActiveState", "--property=MainPID", "--property=InvocationID")
	}
	before, err := state()
	if err != nil {
		return fmt.Errorf("edge state: %w", err)
	}
	props := map[string]string{}
	for _, line := range strings.Split(string(before), "\n") {
		if key, value, ok := strings.Cut(line, "="); ok {
			props[key] = value
		}
	}
	pid, err := strconv.Atoi(props["MainPID"])
	id, idErr := hex.DecodeString(props["InvocationID"])
	if props["ActiveState"] != "active" || err != nil || pid <= 1 || idErr != nil || len(id) != 16 {
		return fmt.Errorf("edge has no active invocation: %s", before)
	}
	raw, err := run(ctx, "journalctl", "--no-pager", "--all", "--output=json", "--reverse", "-n", "200",
		"_SYSTEMD_UNIT=carlos-edge.service", "_SYSTEMD_INVOCATION_ID="+props["InvocationID"],
		"_PID="+props["MainPID"], "_UID="+strconv.Itoa(uid), "--grep=layout: no intent recorded")
	if err != nil {
		return fmt.Errorf("edge journal: %w", err)
	}
	if err := g2IsolationJournal(raw, props["InvocationID"], props["MainPID"], uid); err != nil {
		return err
	}
	after, err := state()
	if err != nil {
		return fmt.Errorf("edge state after journal: %w", err)
	}
	if !bytes.Equal(before, after) {
		return fmt.Errorf("edge changed while reading isolation verdict: %s -> %s", before, after)
	}
	return ctx.Err()
}

type g2Box struct {
	t               testing.TB
	role, iid, ip   string
	config          g2Config
	reg             *registry.Registry
	audit           *sql.DB
	uid, gid        int
	env             map[string]string
	units           []string
	isolation       []g2IsolationEvidence
	journalBoundary string
}

func g2Must(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
func g2JSON(t testing.TB, value any) []byte {
	t.Helper()
	data, err := json.Marshal(value)
	g2Must(t, err)
	return data
}
func g2Write(t testing.TB, path string, data []byte, mode os.FileMode) {
	t.Helper()
	g2Must(t, os.MkdirAll(filepath.Dir(path), 0755))
	g2Must(t, os.WriteFile(path, data, mode))
}
func g2Command(t testing.TB, name string, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = g2Root
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s %v: %v\n%s", name, args, err, out)
	}
	return strings.TrimSpace(string(out))
}
func g2Wait(t testing.TB, why string, timeout time.Duration, fn func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if fn() {
			return
		}
		time.Sleep(250 * time.Millisecond)
	}
	t.Fatalf("timeout: %s", why)
}
func g2Prereqs(t *testing.T, role string) (string, string) {
	t.Helper()
	egressRootPrereqs(t)
	// Refuse every deployment-owned root before installing anything.
	for _, path := range []string{"/data", "/opt/carlos", "/etc/carlos", "/run/carlos", "/run/carlos-control"} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("refuse existing deployment path %s: %v", path, err)
		}
	}
	if os.Getenv("G2_RUN") == "" || len(os.Getenv("G2_TOKEN")) < 32 {
		t.Fatal("driver ownership environment required")
	}
	if role != "A" && role != "B" {
		t.Fatal("invalid role")
	}
	iid, account, region, err := readIdentity(haIMDSClient, imdsBase)
	g2Must(t, err)
	if iid != os.Getenv("G2_"+role+"_IID") || account != "640012953448" || region != "eu-west-1" || os.Getenv("G2_A_IID") == os.Getenv("G2_B_IID") {
		t.Fatalf("runner identity mismatch: %s %s %s", iid, account, region)
	}
	ip := os.Getenv("G2_" + role + "_IP")
	parsed := net.ParseIP(ip)
	if parsed == nil || !parsed.IsPrivate() || parsed.To4() == nil {
		t.Fatal("private IPv4 required")
	}
	local, err := net.InterfaceAddrs()
	g2Must(t, err)
	found := false
	for _, addr := range local {
		p, _, _ := net.ParseCIDR(addr.String())
		if p.Equal(parsed) {
			found = true
		}
	}
	if !found {
		t.Fatal("private address is not local")
	}
	return iid, ip
}

func g2Certificates(t *testing.T) (cert, key, ca string) {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	g2Must(t, err)
	root := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "g2fix fixture CA"}, IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign, NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(90 * 24 * time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, root, root, &priv.PublicKey, priv)
	g2Must(t, err)
	ca = string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	g2Must(t, err)
	leaf := &x509.Certificate{SerialNumber: big.NewInt(2), DNSNames: []string{g2Host, g2Alias, g2Regional, g2AbsentOldHost, g2AbsentRowHost}, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(90 * 24 * time.Hour)}
	leafDER, err := x509.CreateCertificate(rand.Reader, leaf, root, &leafKey.PublicKey, priv)
	g2Must(t, err)
	raw, err := x509.MarshalECPrivateKey(leafKey)
	g2Must(t, err)
	key = string(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: raw}))
	cert = string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leafDER})) + ca
	return
}

func g2NewBox(t *testing.T, role string, config g2Config) *g2Box {
	t.Helper()
	iid, ip := g2Prereqs(t, role)
	uid, gid := generationRunnerRegistryUser(t)
	return g2ConfigureBox(t, role, config, iid, ip, uid, gid)
}

func g2ConfigureBox(t testing.TB, role string, config g2Config, iid, ip string, uid, gid int) *g2Box {
	b := &g2Box{t: t, role: role, iid: iid, ip: ip, config: config, uid: uid, gid: gid}
	if _, err := user.LookupGroup(socketsGroup); err == nil {
		t.Fatal("refuse existing socket-consumer group")
	}
	g2Command(t, "groupadd", "--system", socketsGroup)
	t.Cleanup(func() { exec.Command("groupdel", socketsGroup).Run() })
	for _, path := range []string{"/data", "/opt/carlos", "/etc/carlos", "/run/carlos", "/run/carlos-control"} {
		g2Must(t, os.Mkdir(path, 0755))
		p := path
		t.Cleanup(func() {
			if err := os.RemoveAll(p); err != nil {
				t.Error(err)
			}
		})
	}
	g2Must(t, os.Chown("/data", b.uid, b.gid))
	g2Must(t, os.Chmod("/data", 0750))
	tmpConf := filepath.Join(g2Root, "tmpfiles.conf")
	g2Write(t, tmpConf, []byte(tmpfilesConf), 0600)
	if _, err := os.Lstat("/dev/shm/carlos-probe"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("probe fixture already exists")
	}
	t.Cleanup(func() { os.Remove("/dev/shm/carlos-probe"); os.Remove(tmpConf) })
	g2Command(t, "systemd-tmpfiles", "--create", tmpConf)
	binary := os.Getenv("G2_BINARY")
	if binary != "carlos" && binary != "carlos-mutant" && binary != "carlos-stop-mutant" && binary != "carlos-cancel-mutant" {
		t.Fatal("invalid branch binary")
	}
	image, err := os.ReadFile(filepath.Join(g2Root, binary))
	g2Must(t, err)
	g2Write(t, "/opt/carlos/carlos", image, 0755)
	b.env = map[string]string{
		"CARLOS_DATA_DIR": "/data", "CARLOS_OPT_DIR": "/opt/carlos", "CARLOS_DEPLOYMENT_BUCKET": g2Deploy,
		"CARLOS_HIBERNATE_BUCKET": g2Data, "CARLOS_HIBERNATE_REGION": "eu-west-1", "CARLOS_HIBERNATE_PREFIX": "instances",
		"CARLOS_HIBERNATE_IDLE": "8s", "CARLOS_S3_ENDPOINT": "http://" + os.Getenv("G2_A_IP") + ":9000",
		"CARLOS_REGION": "ie", "CARLOS_AWS_REGION": "eu-west-1", "CARLOS_REGION_HA": "true",
		"CARLOS_POOLS": "other", "CARLOS_LAYOUT_DEFAULT": "nested", "CARLOS_SECRETS_KEY": config.SecretsKey, "CARLOS_RELEASE_PUBKEY": config.ReleasePub,
		"AWS_REGION": "eu-west-1", "AWS_DEFAULT_REGION": "eu-west-1", "AWS_ACCESS_KEY_ID": g2Access, "AWS_SECRET_ACCESS_KEY": g2Secret,
		"AWS_CONFIG_FILE": "/dev/null", "AWS_SHARED_CREDENTIALS_FILE": "/dev/null", "HOME": "/nonexistent",
		"CARLOS_PUBLIC_IP": ip, "CARLOS_PRIVATE_IP": ip, "CARLOS_PRIVATE_CIDR": ip + "/32",
		"SSL_CERT_FILE": "/etc/carlos/g2-ca.pem", "CARLOS_HOST_CLAIM": "", "CARLOS_GROUP_ADMISSION": "",
	}
	if config.Idle != "" {
		b.env["CARLOS_HIBERNATE_IDLE"] = config.Idle
	}
	if role == "B" {
		b.env["CARLOS_POOLS"] = "ha"
	}
	b.writeEnv()
	g2Write(t, "/etc/carlos/g2-ca.pem", []byte(config.CA), 0644)
	for _, host := range []string{g2Host, g2Alias, g2Regional, g2AbsentOldHost, g2AbsentRowHost} {
		g2Write(t, "/data/acme/"+host, []byte(config.CertificateKey+config.Certificate), 0600)
		g2Must(t, os.Chown("/data/acme/"+host, b.uid, b.gid))
	}
	g2Must(t, os.Chown("/data/acme", b.uid, b.gid))
	// Install embedded units unchanged except the explicit listener addresses,
	// restart policy and environment of the two services under test.
	entries, err := unitsFS.ReadDir("units")
	g2Must(t, err)
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, "carlos-instance") && !slices.Contains([]string{"carlos-edge.service", "carlos.slice", "carlos-instances.slice", "carlos-exec@.service", "data-instances.mount", "run-carlos-instances.mount", "run-carlos-logs.mount"}, name) {
			continue
		}
		if strings.Contains(name, "rootfs") {
			continue
		}
		raw, err := unitsFS.ReadFile("units/" + name)
		g2Must(t, err)
		text := string(raw)
		if name == "carlos-edge.service" {
			text = strings.Replace(text, "ExecStart=/opt/carlos/carlos agent", "ExecStart=/opt/carlos/carlos agent --http "+ip+":80 --https "+ip+":443", 1)
			text = strings.Replace(text, "Restart=always", "Restart=no", 1)
		}
		if name == "carlos-instance-control.service" {
			text += "\n[Service]\nEnvironmentFile=/etc/carlos/host.env\n"
		}
		for _, dir := range []string{"/etc/systemd/system", "/run/systemd/system", "/usr/lib/systemd/system", "/lib/systemd/system"} {
			if _, err := os.Lstat(filepath.Join(dir, name)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("pre-existing unit %s in %s", name, dir)
			}
		}
		path := filepath.Join("/run/systemd/system", name)
		g2Write(t, path, []byte(text), 0644)
		b.units = append(b.units, name)
		t.Cleanup(func() { os.Remove(path) })
	}
	g2Command(t, "systemctl", "daemon-reload")
	g2Command(t, "systemctl", "start", "data-instances.mount", "run-carlos-instances.mount", "run-carlos-logs.mount")
	// Registered after paths and units, so it runs before their deletion.
	t.Cleanup(func() { b.cleanup() })
	b.reg, err = registry.Open("/data/registry.db")
	g2Must(t, err)
	b.audit, err = sql.Open("sqlite", "/data/registry.db")
	g2Must(t, err)
	_, err = b.audit.Exec(`PRAGMA busy_timeout=5000;
CREATE TABLE g2_deletions(host TEXT, at REAL);
CREATE TRIGGER g2_delete AFTER DELETE ON routes BEGIN
  INSERT INTO g2_deletions VALUES (old.host, unixepoch('subsec'));
END;`)
	g2Must(t, err)
	for _, p := range []string{"/data/registry.db", "/data/registry.db-wal", "/data/registry.db-shm"} {
		if _, err := os.Stat(p); err == nil {
			g2Must(t, os.Chown(p, b.uid, b.gid))
		}
	}
	b.seedRows()
	// Bootstrap arms the socket; the edge's first control request starts the service.
	g2Command(t, "systemctl", "start", "carlos-instance-control.socket")
	return b
}
func (b *g2Box) writeEnv() {
	keys := make([]string, 0, len(b.env))
	for key := range b.env {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	var lines []string
	for _, key := range keys {
		lines = append(lines, key+"="+strconv.Quote(b.env[key]))
	}
	g2Write(b.t, "/etc/carlos/host.env", []byte(strings.Join(lines, "\n")+"\n"), 0600)
}
func (b *g2Box) seedRows() {
	t := b.t
	image, err := os.ReadFile(filepath.Join(g2Root, "g2.test"))
	g2Must(t, err)
	sum := sha256.Sum256(image)
	staged := release.VersionPath("/opt/carlos", g2Account, g2Version, g2App)
	g2Write(t, staged, image, 0755)
	manifest := release.Manifest{Schema: 1, App: g2App, Version: g2Version, Kind: "binary", Artifacts: map[string]release.Artifact{"linux-arm64": {File: "g2.test", SHA256: hex.EncodeToString(sum[:]), Size: int64(len(image))}}}
	g2Write(t, release.StagedManifestPath("/opt/carlos", g2Account, g2Version, g2App), g2JSON(t, manifest), 0644)
	for _, rec := range b.config.Records {
		rt := provision.RouteFor(rec, "/data", "", true, nil)
		// RouteFor is also used by the real reconciler; only initial old rows
		// are seeded here. Every later pool decision comes from host.env.
		g2Must(t, b.reg.Upsert(rt))
		for _, dir := range []string{provision.InstanceDir("/data", rt.Host), provision.InstanceRunDir(rt.Host)} {
			g2Must(t, os.MkdirAll(dir, 0750))
			g2Must(t, os.Chown(dir, b.uid, b.gid))
		}
		env := provision.InstanceDir("/data", rt.Host) + "/.env"
		g2Write(t, env, []byte("G2_POOL_TENANT=1\nG2_TENANT_IID="+b.iid+"\n"), 0600)
		g2Must(t, os.Chown(env, b.uid, b.gid))
		link := release.LiveLink("/opt/carlos", rt.Host)
		g2Must(t, os.MkdirAll(filepath.Dir(link), 0755))
		g2Must(t, os.Symlink(staged, link))
	}
	g2Must(t, b.reg.UpsertAlias(registry.RouteAlias{Alias: g2Alias, Host: g2Host, Account: g2Account, App: g2App, DNSStatus: "ok", CertExpiresAt: time.Now().Add(time.Hour).Unix()}))
}
func (b *g2Box) listening() {
	g2Wait(b.t, "real agent listener", 60*time.Second, func() bool {
		conn, err := net.DialTimeout("tcp", net.JoinHostPort(b.ip, "443"), time.Second)
		if err != nil {
			return false
		}
		conn.Close()
		return true
	})
}
func (b *g2Box) isolationReady(action string) error {
	ctx, cancel := context.WithTimeout(context.Background(), g2IsolationTimeout)
	defer cancel()
	// Only the edge MainPID can query /ready. Its layout verdict records the
	// same NestedOK gate, including mount, self-check and control-build checks.
	var agentState string
	run := func(ctx context.Context, name string, args ...string) ([]byte, error) {
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, name, args...)
		cmd.Dir = g2Root
		out, err := cmd.Output()
		if name == "systemctl" {
			agentState = string(out)
		}
		return out, err
	}
	client := s3.New(s3.Options{Region: "eu-west-1", Credentials: credentials.NewStaticCredentialsProvider(g2Access, g2Secret, ""), BaseEndpoint: aws.String(b.env["CARLOS_S3_ENDPOINT"]), UsePathStyle: true, RequestChecksumCalculation: aws.RequestChecksumCalculationWhenRequired, ResponseChecksumValidation: aws.ResponseChecksumValidationWhenRequired})
	store := &release.S3Store{Client: client, Bucket: g2Deploy}
	var lastBump time.Time
	evidence, err := g2WaitIsolation(ctx, time.Second, func(ctx context.Context) error {
		err := g2PublishedIsolation(ctx, b.uid, run)
		// The layout leg retries on a serial change or after ten minutes.
		// Wake that existing leg through the fixture's MinIO deployment store.
		if err != nil && ctx.Err() == nil && time.Since(lastBump) >= 5*time.Second {
			lastBump = time.Now()
			bumpCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			bumpErr := release.BumpSerial(bumpCtx, store, lastBump)
			cancel()
			if bumpErr != nil {
				return fmt.Errorf("%v; fixture serial: %w", err, bumpErr)
			}
		}
		return err
	})
	evidence.Source, evidence.AgentState = "edge journal: defaultLayoutIntent -> NestedOK -> instancectl.Client.Ready", agentState
	evidence.Role, evidence.IID, evidence.Action = b.role, b.iid, action
	b.isolation = append(b.isolation, evidence)
	b.t.Logf("ISOLATION_READINESS %s", g2JSON(b.t, evidence))
	if err != nil {
		return fmt.Errorf("%s box=%s iid=%s action=%s: %w", g2EnvironmentNotReady, b.role, b.iid, action, err)
	}
	return nil
}

func (b *g2Box) start() error {
	g2Command(b.t, "systemctl", "start", "carlos-edge.service")
	if err := b.isolationReady("start"); err != nil {
		return err
	}
	b.listening()
	return nil
}
func (b *g2Box) pools(value string) error {
	if value != "ha" && value != "other" {
		b.t.Fatal("invalid fixture pool")
	}
	b.env["CARLOS_POOLS"] = value
	b.writeEnv()
	g2Command(b.t, "systemctl", "restart", "carlos-edge.service")
	if b.role == "B" {
		if err := b.isolationReady("restart/pools=" + value); err != nil {
			return err
		}
	}
	b.listening()
	return nil
}
func (b *g2Box) state() g2State {
	t := b.t
	rows, err := b.reg.List()
	g2Must(t, err)
	state := g2State{IID: b.iid, Ref: metricsBoxLabel(func(k string) string { return b.env[k] }, readMachineID()), Pools: b.env["CARLOS_POOLS"], Rows: rows, TenantPIDs: map[string]string{}, TenantCgroups: map[string]string{}, Isolation: slices.Clone(b.isolation)}
	state.AgentPID = g2Command(t, "systemctl", "show", "carlos-edge.service", "-p", "MainPID", "--value")
	state.AgentCgroup = g2Command(t, "systemctl", "show", "carlos-edge.service", "-p", "ControlGroup", "--value")
	for _, rec := range b.config.Records {
		unit := instancectl.UnitName(instancectl.RoleRun, rec.Host)
		state.TenantPIDs[rec.Host] = g2Command(t, "systemctl", "show", unit, "-p", "MainPID", "--value")
		cg := g2Command(t, "systemctl", "show", unit, "-p", "ControlGroup", "--value")
		if cg != "" {
			raw, err := os.ReadFile("/sys/fs/cgroup" + cg + "/cgroup.events")
			if err == nil {
				state.TenantCgroups[rec.Host] = cg + "\n" + string(raw)
			}
		}
	}
	paths, _ := filepath.Glob("/data/.ha-owed/*")
	for _, path := range paths {
		raw, err := os.ReadFile(path)
		if err == nil {
			state.Owed = append(state.Owed, string(raw))
		}
	}
	return state
}
func (b *g2Box) cleanup() {
	// SIGTERM is handled by the peer test; the instance watchdog is the final backstop.
	for _, unit := range []string{"carlos-instance-control.service", "carlos-edge.service"} {
		exec.Command("systemctl", "kill", "--signal=CONT", unit).Run()
	}
	for _, rec := range b.config.Records {
		exec.Command("systemctl", "stop", instancectl.UnitName(instancectl.RoleRun, rec.Host)).Run()
	}
	for _, unit := range []string{"carlos-edge.service", "carlos-instance-control.socket", "carlos-instance-control.service", "carlos-instance-probe.service"} {
		exec.Command("systemctl", "stop", unit).Run()
	}
	for _, unit := range []string{"carlos-edge.service", "carlos-instance-control.service"} {
		out, _ := exec.Command("journalctl", "-u", unit, "--no-pager").CombinedOutput()
		b.t.Logf("journal %s\n%s", unit, out)
	}
	if b.reg != nil {
		b.reg.Close()
	}
	if b.audit != nil {
		b.audit.Close()
	}
	for _, unit := range []string{"run-carlos-logs.mount", "run-carlos-instances.mount", "data-instances.mount"} {
		if out, err := exec.Command("systemctl", "stop", unit).CombinedOutput(); err != nil {
			b.t.Errorf("cleanup %s: %v %s", unit, err, out)
		}
	}
	for _, rec := range b.config.Records {
		exec.Command("systemctl", "stop", instancectl.SliceName(rec.Host)).Run()
	}
	for _, root := range []string{"/run/systemd/system.control", "/etc/systemd/system.control"} {
		for _, rec := range b.config.Records {
			os.RemoveAll(filepath.Join(root, instancectl.SliceName(rec.Host)+".d"))
			os.RemoveAll(filepath.Join(root, instancectl.UnitName(instancectl.RoleRun, rec.Host)+".d"))
		}
	}
	for _, unit := range b.units {
		os.Remove(filepath.Join("/run/systemd/system", unit))
	}
	exec.Command("systemctl", "daemon-reload").Run()
}

type g2RPC struct {
	Action, Value string
	Config        g2Config
}
type g2Call struct {
	request g2RPC
	result  chan g2Reply
}
type g2Reply struct {
	value any
	err   error
}

type g2PeerFailure struct{ message string }
type g2PeerScope struct{ *testing.T }

func (t g2PeerScope) Fatal(args ...any) { panic(g2PeerFailure{fmt.Sprint(args...)}) }
func (t g2PeerScope) Fatalf(format string, args ...any) {
	panic(g2PeerFailure{fmt.Sprintf(format, args...)})
}

func g2PeerAction(t *testing.T, action func(testing.TB) any) (reply g2Reply) {
	defer func() {
		if failure := recover(); failure != nil {
			if known, ok := failure.(g2PeerFailure); ok {
				reply.err = fmt.Errorf("%s: %s", g2FixtureError, known.message)
				t.Log(reply.err)
			} else {
				panic(failure)
			}
		}
	}()
	reply.value = action(g2PeerScope{t})
	return
}

func g2PeerHandler(token string, calls chan<- g2Call) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+token)) != 1 {
			http.Error(w, "denied", 403)
			return
		}
		var req g2RPC
		if r.Method != "POST" || json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req) != nil {
			http.Error(w, "request", 400)
			return
		}
		call := g2Call{request: req, result: make(chan g2Reply, 1)}
		select {
		case calls <- call:
		case <-r.Context().Done():
			return
		}
		select {
		case result := <-call.result:
			if result.err != nil {
				http.Error(w, result.err.Error(), http.StatusInternalServerError)
				return
			}
			json.NewEncoder(w).Encode(result.value)
		case <-r.Context().Done():
			return
		}
	})
}

func g2JournalBoundary(output, previous string, at time.Time) (string, error) {
	for _, line := range strings.Split(output, "\n") {
		if cursor, ok := strings.CutPrefix(line, "-- cursor: "); ok && strings.TrimSpace(cursor) != "" {
			return strings.TrimSpace(cursor), nil
		}
	}
	if output = strings.TrimSpace(output); output != "" && output != "-- No entries --" {
		return "", fmt.Errorf("missing journal cursor: %s", output)
	}
	if previous != "" {
		return previous, nil
	}
	return fmt.Sprintf("since=@%d.%06d", at.Unix(), at.Nanosecond()/1000), nil
}

func g2JournalAfter(boundary string) (string, error) {
	if boundary == "" {
		return "", errors.New("journal boundary required")
	}
	if strings.HasPrefix(boundary, "since=@") {
		return "--" + boundary, nil
	}
	return "--after-cursor=" + boundary, nil
}

func TestRootG2Peer(t *testing.T) {
	iid, ip := g2Prereqs(t, "B")
	uid, gid := generationRunnerRegistryUser(t)
	calls := make(chan g2Call)
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM, syscall.SIGINT)
	defer signal.Stop(stop)
	listener, err := net.Listen("tcp", net.JoinHostPort(ip, "9444"))
	g2Must(t, err)
	server := &http.Server{ReadHeaderTimeout: 5 * time.Second, Handler: g2PeerHandler(os.Getenv("G2_TOKEN"), calls)}
	t.Cleanup(func() { server.Close() })
	go server.Serve(listener)
	var box *g2Box
	configured := false
	for {
		select {
		case <-stop:
			return
		case call := <-calls:
			reply := g2PeerAction(t, func(scope testing.TB) any {
				switch call.request.Action {
				case "ready":
					return map[string]string{"iid": iid}
				case "configure":
					if configured {
						scope.Fatal("already configured")
					}
					configured = true
					box = g2ConfigureBox(scope, "B", call.request.Config, iid, ip, uid, gid)
					return box.state()
				case "shutdown":
					return true
				}
				if box == nil {
					scope.Fatal("configure first")
				}
				var isolationErr error
				switch call.request.Action {
				case "start":
					isolationErr = box.start()
				case "pools":
					isolationErr = box.pools(call.request.Value)
				case "freeze-control":
					g2Command(scope, "systemctl", "kill", "--kill-whom=main", "--signal=STOP", "carlos-instance-control.service")
				case "thaw-control":
					g2Command(scope, "systemctl", "kill", "--kill-whom=main", "--signal=CONT", "carlos-instance-control.service")
				case "freeze":
					g2Command(scope, "systemctl", "kill", "--kill-whom=main", "--signal=STOP", "carlos-edge.service")
				case "thaw":
					g2Command(scope, "systemctl", "kill", "--kill-whom=main", "--signal=CONT", "carlos-edge.service")
				case "journal-cursor":
					state := box.state()
					at := time.Now()
					output := g2Command(scope, "journalctl", "-u", "carlos-edge.service", "--no-pager", "--show-cursor", "-n", "1")
					boundary, err := g2JournalBoundary(output, box.journalBoundary, at)
					g2Must(scope, err)
					box.journalBoundary, state.AgentJournal = boundary, boundary
					return state
				case "journal":
					arg, err := g2JournalAfter(call.request.Value)
					g2Must(scope, err)
					state := box.state()
					state.AgentJournal = g2Command(scope, "journalctl", "-u", "carlos-edge.service", "--no-pager", "-n", "2000", arg)
					return state
				case "diagnose-stalled-sync":
					if box.config.Idle != "30m" {
						scope.Fatal("loss witness only")
					}
					g2Command(scope, "systemctl", "kill", "--kill-whom=main", "--signal=QUIT", "carlos-edge.service")
					g2Wait(scope, "agent stack dump", 10*time.Second, func() bool {
						return g2Command(scope, "systemctl", "show", "carlos-edge.service", "-p", "MainPID", "--value") == "0"
					})
					state := box.state()
					state.AgentJournal = g2Command(scope, "journalctl", "-u", "carlos-edge.service", "--no-pager", "-n", "30000")
					return state
				case "state":
				default:
					scope.Fatal("invalid fixture action ", call.request.Action)
				}
				if isolationErr != nil {
					return g2State{IID: box.iid, Isolation: slices.Clone(box.isolation), IsolationError: isolationErr.Error()}
				}
				return box.state()
			})
			call.result <- reply
			if call.request.Action == "shutdown" {
				return
			}
		}
	}
}

func g2DecodePeer(action string, response *http.Response) (g2State, error) {
	defer response.Body.Close()
	var state g2State
	if response.StatusCode != http.StatusOK {
		raw, err := io.ReadAll(io.LimitReader(response.Body, 64<<10))
		return state, fmt.Errorf("peer %s: HTTP %d: %s (body read: %v)", action, response.StatusCode, strings.TrimSpace(string(raw)), err)
	}
	err := json.NewDecoder(response.Body).Decode(&state)
	return state, err
}

func g2Peer(t *testing.T, req g2RPC) g2State {
	t.Helper()
	client := &http.Client{Timeout: g2PeerTimeout}
	request, err := http.NewRequest("POST", "http://"+os.Getenv("G2_B_IP")+":9444/", bytes.NewReader(g2JSON(t, req)))
	g2Must(t, err)
	request.Header.Set("Authorization", "Bearer "+os.Getenv("G2_TOKEN"))
	response, err := client.Do(request)
	g2Must(t, err)
	state, err := g2DecodePeer(req.Action, response)
	g2Must(t, err)
	if req.Action == "start" || req.Action == "pools" {
		t.Logf("peer ISOLATION_READINESS %s", g2JSON(t, state.Isolation))
	}
	if state.IsolationError != "" {
		t.Fatal(state.IsolationError)
	}
	return state
}

type g2S3Event struct {
	ResultETag                  string
	At                          time.Time
	AcceptedAt                  time.Time
	Method, Path, Source, Owner string
	IfMatch, IfNoneMatch        string
	Release                     bool
	Status                      int
}
type g2EventKey struct{}
type g2Storage struct {
	releaseSource  string
	loss           *g2LossFault
	mu             sync.Mutex
	events         []g2S3Event
	blockRelease   bool
	heldPeer       string
	client, direct *s3.Client
	deploy, data   *release.S3Store
}
type g2Recorder struct {
	http.ResponseWriter
	status int
}

func (w *g2Recorder) WriteHeader(code int) { w.status = code; w.ResponseWriter.WriteHeader(code) }
func (s *g2Storage) snapshot() []g2S3Event {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.events)
}
func (s *g2Storage) holdPeer(key string) { s.mu.Lock(); s.heldPeer = key; s.mu.Unlock() }
func (s *g2Storage) block(value bool)    { s.mu.Lock(); s.blockRelease = value; s.mu.Unlock() }
func g2MinIO(t *testing.T) *g2Storage    { return g2MinIOWithFault(t, nil) }
func g2MinIOWithFault(t *testing.T, loss *g2LossFault) *g2Storage {
	t.Helper()
	_, ip := g2Prereqs(t, "A")
	dir := filepath.Join(g2Root, "minio-"+os.Getenv("G2_PHASE"))
	g2Must(t, os.Mkdir(dir, 0700))
	t.Cleanup(func() { os.RemoveAll(dir) })
	log, err := os.Create(filepath.Join(dir, "minio.log"))
	g2Must(t, err)
	cmd := exec.Command(filepath.Join(g2Root, "minio"), "server", "--address", "127.0.0.1:9001", "--console-address", "127.0.0.1:9002", filepath.Join(dir, "data"))
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + dir, "MINIO_ROOT_USER=" + g2Access, "MINIO_ROOT_PASSWORD=" + g2Secret, "MINIO_BROWSER=off", "MINIO_UPDATE=off"}
	cmd.Stdout, cmd.Stderr = log, log
	g2Must(t, cmd.Start())
	t.Cleanup(func() { cmd.Process.Signal(syscall.SIGTERM); cmd.Wait(); log.Close() })
	s := &g2Storage{loss: loss}
	target, _ := url.Parse("http://127.0.0.1:9001")
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.ModifyResponse = func(response *http.Response) error {
		if event, ok := response.Request.Context().Value(g2EventKey{}).(*g2S3Event); ok {
			event.AcceptedAt = time.Now()
			event.ResultETag = response.Header.Get("ETag")
		}
		return nil
	}
	listener, err := net.Listen("tcp", net.JoinHostPort(ip, "9000"))
	g2Must(t, err)
	server := &http.Server{ReadHeaderTimeout: 5 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		event := g2S3Event{At: time.Now(), Method: r.Method, Path: r.URL.Path, IfMatch: r.Header.Get("If-Match"), IfNoneMatch: r.Header.Get("If-None-Match")}
		r = r.WithContext(context.WithValue(r.Context(), g2EventKey{}, &event))
		event.Source, _, _ = net.SplitHostPort(r.RemoteAddr)
		if r.Method == "PUT" && strings.HasSuffix(r.URL.Path, "/lock.json") {
			raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
			if err != nil {
				http.Error(w, "read", 500)
				return
			}
			r.Body.Close()
			r.Body = io.NopCloser(bytes.NewReader(raw))
			var lock hafresh.Lock
			json.Unmarshal(raw, &lock)
			event.Owner, event.Release = lock.Owner, lock.Release != nil
		}
		if s.loss != nil && s.loss.wait(r.Context(), event) {
			return
		}
		s.mu.Lock()
		releaseSource := s.releaseSource
		if releaseSource == "" {
			releaseSource = ip
		}
		blocked := (s.blockRelease && event.Release && event.Source == releaseSource) || (s.heldPeer != "" && r.Method == "PUT" && r.URL.Path == "/"+g2Deploy+"/"+s.heldPeer)
		s.mu.Unlock()
		record := &g2Recorder{ResponseWriter: w, status: 200}
		if blocked {
			http.Error(record, "fixture release unavailable", 503)
		} else {
			proxy.ServeHTTP(record, r)
		}
		event.Status = record.status
		s.mu.Lock()
		s.events = append(s.events, event)
		s.mu.Unlock()
	})}
	t.Cleanup(func() { server.Close() })
	go server.Serve(listener)
	endpoint := "http://" + ip + ":9000"
	s.client = s3.New(s3.Options{Region: "eu-west-1", Credentials: credentials.NewStaticCredentialsProvider(g2Access, g2Secret, ""), BaseEndpoint: aws.String(endpoint), UsePathStyle: true, RequestChecksumCalculation: aws.RequestChecksumCalculationWhenRequired, ResponseChecksumValidation: aws.ResponseChecksumValidationWhenRequired})
	s.direct = s3.New(s3.Options{Region: "eu-west-1", Credentials: credentials.NewStaticCredentialsProvider(g2Access, g2Secret, ""), BaseEndpoint: aws.String("http://127.0.0.1:9001"), UsePathStyle: true, RequestChecksumCalculation: aws.RequestChecksumCalculationWhenRequired, ResponseChecksumValidation: aws.ResponseChecksumValidationWhenRequired})
	g2Wait(t, "MinIO healthy", 30*time.Second, func() bool {
		r, err := (&http.Client{Timeout: time.Second}).Get("http://127.0.0.1:9001/minio/health/live")
		if err != nil {
			return false
		}
		r.Body.Close()
		return r.StatusCode == 200
	})
	for _, bucket := range []string{g2Deploy, g2Data} {
		_, err := s.client.CreateBucket(t.Context(), &s3.CreateBucketInput{Bucket: aws.String(bucket)})
		g2Must(t, err)
	}
	s.deploy = &release.S3Store{Client: s.client, Bucket: g2Deploy}
	s.data = &release.S3Store{Client: s.client, Bucket: g2Data}
	return s
}

// The tenant is the tagged test binary acting only as fixture application code.
// Agent, activator, edge, instance-exec and root control use the ordinary binary.
func init() {
	if len(os.Args) > 1 && (os.Args[1] == "--socket" || os.Args[1] == "--db") {
		os.Exit(g2Tenant())
	}
}
func g2Tenant() int {
	fs := flag.NewFlagSet("g2-tenant", flag.ContinueOnError)
	socket := fs.String("socket", "", "")
	dbpath := fs.String("db", "", "")
	args := os.Args[1:]
	if len(args) > 0 && (args[0] == "serve" || args[0] == "server" || args[0] == "seed") {
		args = args[1:]
	}
	if fs.Parse(args) != nil || *dbpath == "" {
		return 2
	}
	db, err := sql.Open("sqlite", *dbpath)
	if err != nil {
		return 3
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err = db.Exec("PRAGMA busy_timeout=5000; PRAGMA journal_mode=WAL; CREATE TABLE IF NOT EXISTS deliveries (id TEXT PRIMARY KEY, deliveries INTEGER NOT NULL)"); err != nil {
		return 4
	}
	if *socket == "" {
		return 0
	}
	os.Remove(*socket)
	ln, err := net.Listen("unix", *socket)
	if err != nil {
		return 5
	}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if strings.HasPrefix(r.URL.Path, "/api/") {
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"due":0}`)
			return
		}
		if r.Method == "POST" {
			raw, err := io.ReadAll(io.LimitReader(r.Body, 4096))
			if err != nil {
				http.Error(w, "body", 400)
				return
			}
			if _, err = db.Exec("INSERT INTO deliveries VALUES (?,1) ON CONFLICT(id) DO UPDATE SET deliveries=deliveries+1", string(raw)); err != nil {
				http.Error(w, err.Error(), 500)
				return
			}
		}
		// Fixture-only delay: commit first, then withhold final headers.
		if r.URL.Path == "/slow" {
			started := time.Now()
			time.Sleep(20 * time.Second)
			w.Header().Set("X-G2-Slow-Wait", time.Since(started).String())
		}
		rows, err := db.Query("SELECT id,deliveries FROM deliveries ORDER BY id")
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		defer rows.Close()
		counts := map[string]int{}
		for rows.Next() {
			var id string
			var n int
			if rows.Scan(&id, &n) != nil {
				return
			}
			counts[id] = n
		}
		cg, _ := os.ReadFile("/proc/self/cgroup")
		json.NewEncoder(w).Encode(map[string]any{"ref": metricsBoxLabel(func(string) string { return "" }, readMachineID()), "pid": os.Getpid(), "cgroup": string(cg), "deliveries": counts})
	})
	if err := http.Serve(ln, handler); err != nil {
		return 6
	}
	return 0
}

func g2Client(t *testing.T, ca string) *http.Client {
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM([]byte(ca)) {
		t.Fatal("fixture CA invalid")
	}
	transport := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}, DisableKeepAlives: true, DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
		return (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, network, net.JoinHostPort(os.Getenv("G2_A_IP"), "443"))
	}}
	t.Cleanup(transport.CloseIdleConnections)
	return &http.Client{Transport: transport, Timeout: 45 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}
