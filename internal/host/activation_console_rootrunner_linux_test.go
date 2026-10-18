//go:build linux && rootrunner

package host

import (
	"bytes"
	"crypto/ed25519"
	"debug/buildinfo"
	"encoding/base64"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/boxid"
	"github.com/carlosframework/platform/internal/claimactivation"
	"github.com/carlosframework/platform/internal/console"
	"github.com/carlosframework/platform/internal/hostactors"
	"github.com/carlosframework/platform/internal/hostclaim"
	"github.com/carlosframework/platform/internal/hostfloor"
	"github.com/carlosframework/platform/internal/hostops"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

var activationConsoleImage, activationCarlosImage []byte

// activationImagesBuild is how the two embedded images are built, from the
// worktree root, before `go test -c -tags rootrunner,activationconsole`
// (controller ruling C5). Both are stripped (-s -w), as release builds are:
// an unstripped Go binary carries compressed DWARF sections, which the
// bounded ELF pre-check refuses (F1). Both are stamped v1.0.0 because the identity
// names that version: guard-arm compares the carlos build with it, and the
// console's own floor report (Disk.Running) compares the console's build
// with it, so publish-identity refuses a console stamped otherwise.
// checkActivationImages asserts both images match this command.
const activationImagesBuild = `GOOS=linux GOARCH=arm64 CGO_ENABLED=0 GOFLAGS=-buildvcs=false go build -ldflags "-s -w -X github.com/carlosframework/platform/internal/version.Build=v1.0.0" -o internal/host/activation-carlos-runner.bin .
GOOS=linux GOARCH=arm64 CGO_ENABLED=0 GOFLAGS=-buildvcs=false go build -ldflags "-s -w -X github.com/carlosframework/platform/internal/version.Build=v1.0.0" -o internal/host/activation-console-runner.bin ./cmd/console`

func checkActivationImages(t *testing.T) {
	t.Helper()
	for _, img := range []struct {
		raw          []byte
		path, ldflag string
	}{
		{activationCarlosImage, "github.com/carlosframework/platform", "-s -w -X github.com/carlosframework/platform/internal/version.Build=v1.0.0"},
		{activationConsoleImage, "github.com/carlosframework/platform/cmd/console", "-s -w -X github.com/carlosframework/platform/internal/version.Build=v1.0.0"},
	} {
		info, err := buildinfo.Read(bytes.NewReader(img.raw))
		if err != nil {
			t.Fatal("embedded image has no build info; build it with:\n"+activationImagesBuild, err)
		}
		settings := map[string]string{}
		for _, s := range info.Settings {
			settings[s.Key] = s.Value
		}
		if info.Path != img.path || settings["GOOS"] != "linux" || settings["GOARCH"] != "arm64" || settings["CGO_ENABLED"] != "0" || settings["-ldflags"] != img.ldflag {
			t.Fatalf("embedded image %s (%v) is not the one this command builds:\n%s", info.Path, settings, activationImagesBuild)
		}
	}
}

// This test allows only loopback HTTP to its S3 and console fixtures. The
// executable, guard, systemd, proc observation, HTTP auth and reset are real.
// Sophie uses the runner’s real AWS identity; Leo, box telemetry and initial
// app/claim state are fixtures. No deployment bucket or tenant is touched.
func TestRootActivationConsoleRuntimePayload(t *testing.T) {
	if os.Geteuid() != 0 || len(activationConsoleImage) == 0 || len(activationCarlosImage) == 0 {
		t.Fatal("requires root and embedded activation binaries")
	}
	checkActivationImages(t)
	uid, gid := generationRunnerRegistryUser(t)
	instance := status.InstanceID()
	if instance == "" {
		t.Fatal("runner instance identity unavailable")
	}
	for _, p := range []string{"/opt/carlos", "/etc/carlos", "/etc/systemd/system/console.service", "/etc/systemd/system/console.service.d", "/etc/systemd/system/carlos-edge.service.d", "/etc/systemd/system/carlos-system-update.service.d", "/etc/systemd/system/carlos-system-recover.service.d"} {
		if _, err := os.Lstat(p); !os.IsNotExist(err) {
			t.Fatal("pre-existing fixture path", p, err)
		}
	}
	d := activationRootFixture(t)
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	write := func(path string, b []byte, mode os.FileMode) {
		t.Helper()
		check(os.MkdirAll(filepath.Dir(path), 0755))
		check(os.WriteFile(path, b, mode))
	}
	t.Cleanup(func() {
		out, _ := exec.Command("journalctl", "-u", "console.service", "--no-pager", "-n", "45").CombinedOutput()
		t.Log(string(out))
		exec.Command("systemctl", "stop", "console.service").Run()
		for _, p := range []string{"/opt/carlos", "/etc/carlos", "/etc/systemd/system/console.service", "/etc/systemd/system/console.service.d", "/etc/systemd/system/carlos-edge.service.d", "/etc/systemd/system/carlos-system-update.service.d", "/etc/systemd/system/carlos-system-recover.service.d"} {
			os.RemoveAll(p)
		}
		exec.Command("systemctl", "daemon-reload").Run()
		exec.Command("systemctl", "reset-failed", "console.service").Run()
	})
	store := release.NewDirStore(filepath.Join(d, "bucket"))
	endpoint := activationS3Fixture(t, store)
	pub, key, _ := ed25519.GenerateKey(nil)
	signer := release.RootSigner(key)
	const bucket = "activation-fixture"
	ctx := t.Context()
	directory := hostactors.Directory{Store: store, PublicKey: pub, Bucket: bucket}
	runner := claimactivation.Runner{Directory: directory, Signer: signer}
	phase := func(p claimactivation.Plan) {
		t.Helper()
		p.Bucket = bucket
		if o, e := directory.Read(ctx); e == nil {
			p.ExpectedRevision = o.Roster.Revision
		}
		before := activationStoreSnapshot(t, store)
		preview, e := runner.Run(ctx, p, true)
		check(e)
		if !reflect.DeepEqual(before, activationStoreSnapshot(t, store)) {
			t.Fatal("dry run mutated bucket", p.Phase)
		}
		result, e := runner.Run(ctx, p, false)
		check(e)
		if preview.Revision != result.Revision || len(preview.Writes) != len(result.Writes) {
			t.Fatal("preview/apply differ", p.Phase, preview, result)
		}
		t.Log("phase", p.Phase, "revision", result.Revision, "writes", len(result.Writes))
	}
	phase(claimactivation.Plan{Phase: "initialize"})
	phase(claimactivation.Plan{Phase: "configure", Regions: map[string]hostactors.Region{"ie": {Account: "640012953448", AWSRegion: "eu-west-1", Namespaces: []string{"platform"}, Pools: []string{"console", "cohort1"}}}})
	identityRecord, err := readIdentityRecord(&http.Client{Timeout: 3 * time.Second}, imdsBase, "sophie", time.Now())
	check(err)
	check(boxid.Publish(ctx, store, identityRecord))
	boxPlan := claimactivation.BoxInput{Reference: "sophie", Namespace: "platform", Label: "sophie", Region: "ie", Pool: "console", AWSRegion: "eu-west-1", InstanceID: instance, Operator: "root-runner"}
	phase(claimactivation.Plan{Phase: "invite-box", Box: &boxPlan})
	phase(claimactivation.Plan{Phase: "enroll-box", Box: &boxPlan})
	o, err := directory.Read(ctx)
	check(err)
	next := hostactors.Clone(o.Roster)
	next.Boxes["leo"] = hostactors.Box{Enrollment: strings.Repeat("2", 32), Namespace: "platform", BoxID: "leo", Label: "leo", Region: "ie", Pool: "cohort1", Cloud: hostactors.Cloud{Provider: "aws", Account: "640012953448", Region: "eu-west-1", InstanceID: "i-leo"}, EvidenceSHA256: strings.Repeat("b", 64), State: "active", LossIDs: []string{}}
	_, err = directory.Replace(ctx, signer, o, next)
	check(err)
	c := hostactors.Console{InstanceID: "dev-console", Enrollment: strings.Repeat("c", 32), DeploymentBucket: bucket, Namespaces: []string{"platform"}, Compute: &hostactors.ComputeBinding{Box: "sophie", Enrollment: next.Boxes["sophie"].Enrollment}}
	phase(claimactivation.Plan{Phase: "invite-console", Console: &c})
	phase(claimactivation.Plan{Phase: "enroll-console", Console: &c})
	// The environment every real carlos command below runs with, as host.env
	// would give it on a box. In-process S3 clients get the same endpoint.
	environment := []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "CARLOS_DEPLOYMENT_BUCKET=" + bucket, "AWS_REGION=eu-west-1", "AWS_DEFAULT_REGION=eu-west-1", "AWS_ACCESS_KEY_ID=fixture", "AWS_SECRET_ACCESS_KEY=fixture", "AWS_EC2_METADATA_DISABLED=true", "AWS_CONFIG_FILE=/nonexistent", "AWS_SHARED_CREDENTIALS_FILE=/nonexistent", "CARLOS_S3_ENDPOINT=" + endpoint, "CARLOS_RELEASE_PUBKEY=" + base64.StdEncoding.EncodeToString(pub), "CARLOS_RELEASE_KEY=" + base64.StdEncoding.EncodeToString(key.Seed()), "CARLOS_DATA_DIR=" + d + "/data"}
	for _, kv := range environment {
		if k, v, _ := strings.Cut(kv, "="); strings.HasPrefix(k, "AWS_") || k == "CARLOS_S3_ENDPOINT" {
			t.Setenv(k, v)
		}
	}
	pubArg := base64.StdEncoding.EncodeToString(pub)
	carlos := func(want bool, args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(ctx, "/opt/carlos/carlos", args...)
		cmd.Env = environment
		output, e := cmd.CombinedOutput()
		if (e == nil) != want {
			t.Fatal(args, string(output), e)
		}
		return string(output)
	}
	absent := func(path string) {
		t.Helper()
		if _, e := os.Lstat(path); !os.IsNotExist(e) {
			t.Fatal("present", path, e)
		}
	}
	write("/opt/carlos/carlos", activationCarlosImage, 0755)
	write("/opt/carlos/carlos.prev", activationCarlosImage, 0755)
	write(d+"/release.key", []byte(base64.StdEncoding.EncodeToString(key.Seed())+"\n"), 0600)

	// The console release, as carlos ship and carlos promote leave it with
	// pointer digests on: a signed pointer naming the build and its manifest
	// digest.
	check(release.WriteDigestMarker(ctx, store, signer, "bab", "root-runner"))
	check(release.Ship(ctx, store, "bab", release.Manifest{App: "console", Version: "abc1234", Kind: "binary", Artifacts: map[string]release.Artifact{"linux-arm64": {}}}, map[string][]byte{"linux-arm64": activationConsoleImage}))
	check(signer.Promote(ctx, store, "bab", "console", "canary/console", "abc1234"))

	// The release identity, through the publish-identity phase over the
	// production S3 store (create-only PUT) against the loopback bucket. The
	// router hash comes from a signed checksum list; the runner's sums key is
	// this fixture's, because the vendor key cannot sign a fixture. The real
	// binary's own refusal of that list is checked below.
	s3, err := release.NewS3StoreIn(ctx, bucket, "eu-west-1")
	check(err)
	sumsPub, sumsKey, _ := ed25519.GenerateKey(nil)
	identityRunner := claimactivation.Runner{Directory: hostactors.Directory{Store: s3, PublicKey: pub, Bucket: bucket}, Signer: signer, SumsKey: base64.StdEncoding.EncodeToString(sumsPub)}
	sums := hostfloor.Digest(activationCarlosImage) + "  carlos-linux-arm64\n" + hostfloor.Digest([]byte("amd64 deb")) + "  carlos_1.0.0_amd64.deb\n" + hostfloor.Digest([]byte("arm64 deb")) + "  carlos_1.0.0_arm64.deb\n"
	o, err = directory.Read(ctx)
	check(err)
	identityPlan := claimactivation.Plan{Phase: "publish-identity", Bucket: bucket, ExpectedRevision: o.Roster.Revision, Identity: &claimactivation.IdentityInput{ReleaseTag: "v1.0.0", MovesProtocol: 1, Sums: sums,
		SumsSignature: base64.StdEncoding.EncodeToString(ed25519.Sign(sumsKey, []byte(sums))),
		Console:       claimactivation.ConsoleRelease{Account: "bab", App: "console", Channel: "canary/console", Version: "abc1234"}}}
	preview, err := identityRunner.Run(ctx, identityPlan, true)
	check(err)
	if _, _, e := store.Get(ctx, "control/system/router/releases/v1.0.0.json"); !errors.Is(e, os.ErrNotExist) || preview.Output != nil {
		t.Fatal("identity dry run published", e)
	}
	published, err := identityRunner.Run(ctx, identityPlan, false)
	check(err)
	identityOut, err := reserveActivationOutput(d+"/identity.json", false)
	check(err)
	check(identityOut.finish(published.Output))
	identityOut.close()
	planRaw, _ := json.Marshal(identityPlan)
	write(d+"/identity-plan.json", planRaw, 0600)
	carlos(false, "system", "claims", "run", "--plan", d+"/identity-plan.json", "--signing-key", d+"/release.key", "--public-key", pubArg, "--aws-region", "eu-west-1", "--out", d+"/identity-vendor.json")
	absent(d + "/identity-vendor.json")

	// The armed policy, through the real binary's sign-policy phase, to --out.
	floor := hostfloor.Floor{Min: 1, MinRelease: "v1.0.0"}
	floorRaw, _ := json.Marshal(floor)
	o, err = directory.Read(ctx)
	check(err)
	planRaw, _ = json.Marshal(claimactivation.Plan{Phase: "sign-policy", Bucket: bucket, ExpectedRevision: o.Roster.Revision, Floor: &floor})
	write(d+"/sign-policy.json", planRaw, 0600)
	sign := []string{"system", "claims", "run", "--plan", d + "/sign-policy.json", "--signing-key", d + "/release.key", "--public-key", pubArg, "--aws-region", "eu-west-1", "--out", d + "/policy.json"}
	before := activationStoreSnapshot(t, store)
	carlos(true, append(append([]string{}, sign...), "--dry-run")...)
	absent(d + "/policy.json")
	t.Log("sign-policy", carlos(true, sign...))
	carlos(false, sign...) // --out is never replaced
	if !reflect.DeepEqual(before, activationStoreSnapshot(t, store)) {
		t.Fatal("sign-policy wrote to the bucket")
	}
	policyRaw, err := os.ReadFile(d + "/policy.json")
	check(err)
	var policy hostfloor.Policy
	check(json.Unmarshal(policyRaw, &policy))
	if st, e := os.Stat(d + "/policy.json"); e != nil || st.Mode().Perm() != 0600 || !bytes.Equal(policy.Floor, floorRaw) || policy.Mode != "armed" {
		t.Fatal("policy file", st, e)
	}

	// The protected console copies, from a carlos-owned versions tree as on
	// the dev console box, through the real binary's install-console.
	source := d + "/versions/abc1234/console"
	write(source, activationConsoleImage, 0755)
	write(d+"/versions/other/console", append([]byte("not the release "), activationConsoleImage[:64]...), 0755)
	for _, p := range []string{d + "/versions", d + "/versions/abc1234", source} {
		check(os.Chown(p, uid, gid))
	}
	install := func(src string) []string {
		return []string{"system", "claims", "install-console", "--identity", d + "/identity.json", "--source", src, "--bucket", bucket, "--aws-region", "eu-west-1", "--public-key", pubArg}
	}
	carlos(false, install(d+"/versions/other/console")...)
	carlos(false, install("/opt/carlos/carlos")...)
	absent("/opt/carlos/system/console")
	carlos(true, append(install(source), "--dry-run")...)
	absent("/opt/carlos/system/console")
	t.Log("install-console", carlos(true, install(source)...))
	for _, p := range []string{"/opt/carlos/system/console/console", "/opt/carlos/system/console/console.prev"} {
		body, e := os.ReadFile(p)
		st, se := os.Stat(p)
		if e != nil || se != nil || !bytes.Equal(body, activationConsoleImage) || st.Mode().Perm() != 0755 || st.Sys().(*syscall.Stat_t).Uid != 0 || st.Sys().(*syscall.Stat_t).Gid != 0 {
			t.Fatal("protected console", p, e, se)
		}
	}
	if out := carlos(true, install(source)...); !strings.Contains(out, `"already_installed": true`) {
		t.Fatal("rerun was not a no-op", out)
	}
	local := hostfloor.Enrollment{Box: "sophie", Enrollment: c.Compute.Enrollment, InstanceID: instance}
	localRaw, _ := json.Marshal(local)
	write(d+"/enrollment.json", localRaw, 0600)
	check(os.MkdirAll(d+"/data", 0755))
	check(os.Chown(d+"/data", uid, gid))
	check(os.Chmod(d, 0755))
	write("/etc/carlos/host.env", []byte(strings.Join(environment[1:], "\n")+"\n"), 0600)
	carlos(true, "system", "guard-arm", "--policy", d+"/policy.json", "--identity", d+"/identity.json", "--enrollment", d+"/enrollment.json", "--console", "/opt/carlos/system/console/console")
	dbPath := d + "/data/console.db"
	st, err := console.Open(dbPath)
	check(err)
	now := time.Now().UTC()
	check(st.CreateAccount(123, "bab", "fixture", "operator@example.test", now))
	_, err = st.CreateAppIn(123, "trial", "operator@example.test", now)
	check(err)
	// OpenGated's schema migration is also used on the fixture before serving.
	check(st.Close())
	st, err = console.OpenGated(dbPath)
	check(err)
	check(st.Close())
	st, err = console.Open(dbPath)
	check(err)
	check(st.BindClaimAppIdentity(123, "trial", "trial-app-id"))
	tokenFor := func(address string) string {
		user, device, e := st.NewCLIAuth("fixture", "127.0.0.1", now)
		check(e)
		check(st.ApproveCLIAuth(user, address, now))
		_, token, _, e := st.PollCLIAuth(device, now)
		check(e)
		return token
	}
	token := tokenFor("operator@example.test")
	other := tokenFor("member@example.test")
	check(st.SetOperator("operator@example.test", true))
	check(st.Close())
	for _, p := range []string{dbPath, dbPath + "-wal", dbPath + "-shm"} {
		if _, e := os.Stat(p); e == nil {
			check(os.Chown(p, uid, gid))
		}
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	check(err)
	addr := ln.Addr().String()
	check(ln.Close())
	unit := "[Service]\nType=notify\nUser=carlos\nGroup=carlos\nEnvironmentFile=/etc/carlos/host.env\nEnvironment=CONSOLE_ADDR=" + addr + " CONSOLE_ORIGIN=http://" + addr + " CONSOLE_KEYMAIL=http://127.0.0.1:1 CONSOLE_DB=" + dbPath + "\nExecStart=/opt/carlos/system/console/console serve\nRestart=no\nTimeoutStartSec=30s\nNoNewPrivileges=yes\nProtectSystem=strict\nReadWritePaths=" + d + "/data\nPrivateTmp=yes\nIPAddressDeny=any\nIPAddressAllow=127.0.0.1 169.254.169.254\n"
	write("/etc/systemd/system/console.service", []byte(unit), 0644)
	config := func(enabled bool) {
		t.Helper()
		o, e := directory.Read(ctx)
		check(e)
		wire, _, e := store.Get(ctx, hostactors.Key)
		check(e)
		write(d+"/roster.json", wire, 0600)
		args := []string{"console-config", "--roster", d + "/roster.json", "--expect-revision", fmt.Sprint(o.Roster.Revision), "--bucket", bucket, "--console-id", c.InstanceID, "--public-key", base64.StdEncoding.EncodeToString(pub)}
		if enabled {
			args = append(args, "--enable-console-runtime")
		}
		var output bytes.Buffer
		check(runSystemClaims(append(append([]string{}, args...), "--dry-run"), &output))
		check(runSystemClaims(args, &output))
	}
	config(false)
	ctl := func(args ...string) {
		t.Helper()
		out, e := exec.CommandContext(ctx, "systemctl", args...).CombinedOutput()
		if e != nil {
			t.Fatal(args, string(out), e)
		}
	}
	ctl("start", "console.service")
	report := func(enabled bool, previous string) hostactors.Report {
		t.Helper()
		deadline := time.Now().Add(20 * time.Second)
		for time.Now().Before(deadline) {
			raw, _, e := store.Get(ctx, "status/consoles/dev-console.json")
			var r hostactors.Report
			if e == nil && json.Unmarshal(raw, &r) == nil && r.HostClaimEnabled == enabled && r.ProcessID != previous {
				return r
			}
			time.Sleep(100 * time.Millisecond)
		}
		t.Fatal("console did not report", enabled)
		return hostactors.Report{}
	}
	first := report(false, "")
	// The console runs under the guard drop-in as the service user, from
	// the protected copy's bytes.
	pidOut, err := exec.Command("systemctl", "show", "-p", "MainPID", "--value", "console.service").Output()
	check(err)
	pid := strings.TrimSpace(string(pidOut))
	statusRaw, err := os.ReadFile("/proc/" + pid + "/status")
	check(err)
	if !strings.Contains(string(statusRaw), fmt.Sprintf("\nUid:\t%d\t%d\t", uid, uid)) {
		t.Fatal("console is not the service user", string(statusRaw))
	}
	exe, err := os.ReadFile("/proc/" + pid + "/exe")
	check(err)
	if hostfloor.Digest(exe) != hostfloor.Digest(activationConsoleImage) {
		t.Fatal("console process image differs from the protected copy")
	}
	dropIn, err := os.ReadFile("/etc/systemd/system/console.service.d/90-host-floor.conf")
	check(err)
	if string(dropIn) != hostfloor.ConsoleGuardDropIn("/opt/carlos/system/console/console") {
		t.Fatal("guard drop-in", string(dropIn))
	}
	// Box reports are fixture telemetry. The console process entry is produced
	// by the real root observer below, never copied from the console report.
	put := func(k string, v any) {
		t.Helper()
		raw, _ := json.Marshal(v)
		_, tag, _ := store.Get(ctx, k)
		_, e := store.Put(ctx, k, raw, tag)
		check(e)
	}
	for ref, b := range next.Boxes {
		put("status/boxes/"+ref+".json", status.Box{GeneratedAt: time.Now().UTC(), Metrics: &status.BoxMetrics{Enrollment: b.Enrollment, InstanceID: b.Cloud.InstanceID, Release: "v1.0.0", ReleaseTag: "v1.0.0", Platform: "linux-arm64", BinarySHA256: hostfloor.Digest(activationCarlosImage), MovesProtocol: 1, BootID: first.BootID, FloorSHA256: hostfloor.Digest(floorRaw), FloorGuardReady: true}})
	}
	o, err = directory.Read(ctx)
	check(err)
	if _, err = runner.Run(ctx, claimactivation.Plan{Phase: "publish-floor", Bucket: bucket, ExpectedRevision: o.Roster.Revision, Floor: &floor}, true); err == nil {
		t.Fatal("published without independent process observation")
	}
	publish := func() {
		t.Helper()
		o, e := directory.Read(ctx)
		check(e)
		before := activationStoreSnapshot(t, store)
		p, e := publishActivationConsoleReport(ctx, store, pub, bucket, c.InstanceID, o.Roster.Revision, true)
		check(e)
		if !reflect.DeepEqual(before, activationStoreSnapshot(t, store)) {
			t.Fatal("report dry run wrote")
		}
		cmd := exec.CommandContext(ctx, "/opt/carlos/carlos", "system", "claims", "console-report", "--bucket", bucket, "--aws-region", "eu-west-1", "--expect-revision", fmt.Sprint(o.Roster.Revision), "--console-id", c.InstanceID, "--public-key", base64.StdEncoding.EncodeToString(pub))
		cmd.Env = environment
		if output, e := cmd.CombinedOutput(); e != nil {
			t.Fatal("report CLI", string(output), e)
		}
		t.Log("authenticated process", p.ProcessID, p.BinarySHA256)
	}
	publish()
	phase(claimactivation.Plan{Phase: "publish-floor", Floor: &floor})
	// The floor publish-floor wrote is the armed policy's, byte for byte.
	for k, want := range map[string][]byte{hostfloor.Key: policy.Floor, hostfloor.AuthKey: policy.Authorization} {
		got, _, e := store.Get(ctx, k)
		if e != nil || !bytes.Equal(got, want) {
			t.Fatal("published floor differs from the armed policy", k, e)
		}
	}
	phase(claimactivation.Plan{Phase: "home", HomeRegion: "ie"})
	binding := hostactors.CensusKeyBinding{Bucket: bucket, Box: "leo", Enrollment: next.Boxes["leo"].Enrollment}
	proof, err := installActivationEvidenceKey(d+"/leo-evidence.key", binding, false)
	check(err)
	phase(claimactivation.Plan{Phase: "bind-key", Binding: &proof.Binding, Proof: proof.Proof})
	config(true)
	ctl("restart", "console.service")
	second := report(true, first.ProcessID)
	publish()
	raw, err := os.ReadFile("/etc/carlos/host.env")
	check(err)
	if bytes.Contains(raw, []byte("CARLOS_HOST_CLAIM=")) {
		t.Fatal("enabled host execution")
	}
	o, err = directory.Read(ctx)
	check(err)
	forged := second
	forged.ProcessID = first.ProcessID
	if _, err = activationConsoleProcess(ctx, pub, bucket, o, c.InstanceID, forged); err == nil {
		t.Fatal("accepted old process")
	}
	forged = second
	forged.BinarySHA256 = strings.Repeat("a", 64)
	if _, err = activationConsoleProcess(ctx, pub, bucket, o, c.InstanceID, forged); err == nil {
		t.Fatal("accepted false process digest")
	}
	activationResetFixture(t, store, "http://"+addr, token, other)
	ctl("stop", "console.service")
	if _, err = publishActivationConsoleReport(ctx, store, pub, bucket, c.InstanceID, o.Roster.Revision, false); err == nil {
		t.Fatal("reported stopped console")
	}
	t.Log("PASS real guard-arm, guarded console, claims-off/on reports, floor/home/key sequence, authenticated reset and refusals")
}

func activationStoreSnapshot(t *testing.T, s release.Store) map[string]string {
	t.Helper()
	keys, err := s.List(t.Context(), "")
	if err != nil {
		t.Fatal(err)
	}
	result := map[string]string{}
	for _, k := range keys {
		raw, tag, e := s.Get(t.Context(), k)
		if e != nil {
			t.Fatal(e)
		}
		result[k] = tag + ":" + string(raw)
	}
	return result
}

func activationS3Fixture(t *testing.T, s release.Store) string {
	t.Helper()
	var mu sync.Mutex
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		_, key, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
		fail := func(code int, name string) {
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(code)
			fmt.Fprintf(w, "<Error><Code>%s</Code></Error>", name)
		}
		switch r.Method {
		case "GET", "HEAD":
			if key == "" {
				prefix := r.URL.Query().Get("prefix")
				keys, e := s.List(r.Context(), prefix)
				if e != nil {
					fail(500, "InternalError")
					return
				}
				type item struct{ Key string }
				type common struct{ Prefix string }
				result := struct {
					XMLName        xml.Name `xml:"ListBucketResult"`
					IsTruncated    bool
					Contents       []item
					CommonPrefixes []common
				}{}
				seen := map[string]bool{}
				for _, k := range keys {
					if delim := r.URL.Query().Get("delimiter"); delim != "" {
						rest := strings.TrimPrefix(k, prefix)
						if at := strings.Index(rest, delim); at >= 0 {
							p := prefix + rest[:at+len(delim)]
							if !seen[p] {
								result.CommonPrefixes = append(result.CommonPrefixes, common{p})
								seen[p] = true
							}
							continue
						}
					}
					result.Contents = append(result.Contents, item{k})
				}
				w.Header().Set("Content-Type", "application/xml")
				xml.NewEncoder(w).Encode(result)
				return
			}
			raw, tag, e := s.Get(r.Context(), key)
			if e != nil {
				fail(404, "NoSuchKey")
				return
			}
			w.Header().Set("ETag", `"`+tag+`"`)
			w.Header().Set("Content-Length", fmt.Sprint(len(raw)))
			if r.Method == "GET" {
				w.Write(raw)
			}
		case "PUT":
			raw, e := io.ReadAll(r.Body)
			if e != nil {
				fail(400, "IncompleteBody")
				return
			}
			_, old, e := s.Get(r.Context(), key)
			if e != nil && !errors.Is(e, os.ErrNotExist) {
				fail(500, "InternalError")
				return
			}
			before := strings.Trim(r.Header.Get("If-Match"), `"`)
			if r.Header.Get("If-None-Match") == "*" && old != "" || before != "" && before != old {
				fail(412, "PreconditionFailed")
				return
			}
			tag, e := s.Put(r.Context(), key, raw, old)
			if e != nil {
				fail(412, "PreconditionFailed")
				return
			}
			w.Header().Set("ETag", `"`+tag+`"`)
		case "DELETE":
			if e := s.Delete(r.Context(), key); e != nil && !errors.Is(e, os.ErrNotExist) {
				fail(500, "InternalError")
				return
			}
			w.WriteHeader(204)
		default:
			fail(400, "InvalidRequest")
		}
	}))
	t.Cleanup(server.Close)
	return server.URL
}

func activationResetFixture(t *testing.T, s release.Store, origin, token, other string) {
	t.Helper()
	ctx := t.Context()
	check := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	now := time.Now().UTC().Add(-time.Minute)
	const host = "trial.bab.example.test"
	record := []byte(`{"schema":1,"host":"trial.bab.example.test","account":"bab","app":"trial","region":"ie","created_at":"` + now.Format(time.RFC3339Nano) + `"}`)
	o, err := hostclaim.Read(ctx, s, host)
	check(err)
	o, err = hostclaim.Update(ctx, s, o, hostclaim.BeginCreate(hostclaim.NewHolder{Family: "instance", Key: "apps/bab/trial/instances/" + host + ".json", Account: "bab", App: "trial", Host: host, Region: "ie", RecordRegion: "ie", CreatedAt: now}, record, "create", "dev-console", now))
	check(err)
	o, err = hostclaim.Update(ctx, s, o, hostclaim.CompleteCreate("create", "leo"))
	check(err)
	for i := 0; i < hostclaim.WakeRetryLimit; i++ {
		a := hostclaim.WakeRetryAttempt{ID: fmt.Sprint(i), Box: "leo", Enrollment: strings.Repeat("2", 32), BootID: "fixture", ControllerID: "fixture", InvocationID: "fixture", LaunchInputs: "fixture"}
		o, err = hostclaim.Update(ctx, s, o, hostclaim.ReserveWakeRetryAttempt(hostclaim.WakeRetryReservation{HolderIncarnation: o.Claim.Holder.Incarnation, EpisodeID: "exhausted", Attempt: a, Now: now}))
		check(err)
		o, err = hostclaim.Update(ctx, s, o, hostclaim.FailWakeRetryAttempt(hostclaim.WakeRetryResult{HolderIncarnation: o.Claim.Holder.Incarnation, EpisodeID: "exhausted", Attempt: a, Now: now}))
		check(err)
		now = now.Add(20 * time.Second)
	}
	admission := hostops.AppAdmission{V: 1, AppID: "trial-app-id", Revision: 1, Epoch: 1, State: "open", Registrations: map[string]hostops.Registration{}, Effects: map[string]hostops.Effect{}}
	raw, _ := json.Marshal(admission)
	key, _ := hostops.AdmissionKey("bab", "trial")
	_, err = s.Put(ctx, key, raw, "")
	check(err)
	payload := `{"action":"reset-wake-retry","incarnation":"` + o.Claim.Holder.Incarnation + `","episode":"exhausted","request_id":"fixture-reset"}`
	call := func(auth, body string) int {
		t.Helper()
		req, _ := http.NewRequestWithContext(ctx, "POST", origin+"/api/cli/ops/hosts/"+host+"/resolve", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if auth != "" {
			req.Header.Set("Authorization", "Bearer "+auth)
		}
		client := http.Client{Timeout: 10 * time.Second}
		resp, e := client.Do(req)
		check(e)
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		t.Log("reset response", resp.StatusCode, string(b))
		return resp.StatusCode
	}
	for _, test := range []struct {
		token  string
		status int
	}{{"", 401}, {other, 404}} {
		if code := call(test.token, payload); code != test.status {
			t.Fatal(code, test.status)
		}
	}
	before, _ := hostclaim.Read(ctx, s, host)
	if before.ETag != o.ETag {
		t.Fatal("unauthorized reset changed claim")
	}
	if code := call(token, payload); code != 200 {
		t.Fatal("reset failed", code)
	}
	after, err := hostclaim.Read(ctx, s, host)
	check(err)
	retry := after.Claim.Holder.WakeRetry
	if retry.EpisodeID == "exhausted" || retry.AttemptsReserved != 0 || retry.State != "open" || retry.ResetRequest != `{"Actor":"operator@example.test","RequestID":"fixture-reset"}` {
		t.Fatal("reset result", retry)
	}
	previous := *o.Claim.Holder
	previous.WakeRetry = retry
	if !reflect.DeepEqual(&previous, after.Claim.Holder) || !reflect.DeepEqual(o.Claim.Op, after.Claim.Op) {
		t.Fatal("reset changed execution authority")
	}
	if code := call(token, payload); code != 409 {
		t.Fatal("stale reset accepted", code)
	}
	final, err := hostclaim.Read(ctx, s, host)
	check(err)
	if final.ETag != after.ETag {
		t.Fatal("stale reset mutated claim")
	}
	t.Log("exhausted retry reset through production runtime; holder/session/stamp preserved")
}
