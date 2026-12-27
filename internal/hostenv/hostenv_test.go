package hostenv

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"sort"
	"strings"
	"testing"
)

// fakeParams is a parameter store in memory. failPrefix makes ByPath fail
// for one prefix, as an unreachable or refused SSM call would. staleOnce
// makes the next ByPath of that prefix answer as it stood before every
// value now under it was written: a seed that read just before another
// seed wrote.
type fakeParams struct {
	vals       map[string]string
	sets       []string
	failPrefix string
	staleOnce  string
	// refuseEmpty fails an empty SetNew as SSM does for a SecureString:
	// KMS Encrypt takes at least one byte of plaintext.
	refuseEmpty bool
}

func (f *fakeParams) ByPath(_ context.Context, prefix string) (map[string]string, error) {
	if prefix == f.failPrefix {
		return nil, errors.New("AccessDeniedException")
	}
	if prefix == f.staleOnce {
		f.staleOnce = ""
		return map[string]string{}, nil
	}
	out := map[string]string{}
	for name, v := range f.vals {
		if rest, ok := strings.CutPrefix(name, prefix); ok && !strings.Contains(rest, "/") {
			out[rest] = v
		}
	}
	return out, nil
}

func (f *fakeParams) Set(_ context.Context, name, value string) error {
	f.vals[name] = value
	f.sets = append(f.sets, name)
	return nil
}

func (f *fakeParams) SetNew(_ context.Context, name, value string) error {
	if _, ok := f.vals[name]; ok {
		return ErrExists
	}
	if f.refuseEmpty && value == "" {
		return errors.New("ValidationException: plaintext is empty")
	}
	f.vals[name] = value
	f.sets = append(f.sets, name)
	return nil
}

// today is a hosting box's host.env as an operator has it today.
func today() map[string]string {
	return map[string]string{
		"CARLOS_ALERT_SNS_TOPIC_ARN": "arn:aws:sns:eu-west-1:123456789012:carlos-alerts",
		"CARLOS_DEPLOYMENT_BUCKET":   "deploy-bucket",
		"CARLOS_HIBERNATE_BUCKET":    "data-ie",
		"CARLOS_HIBERNATE_REGION":    "eu-west-1",
		"CARLOS_HOST_CLAIM":          "1",
		"CARLOS_HOST_CLAIM_ORIGINS":  "1",
		"CARLOS_REGION":              "ie",
		"CARLOS_REGION_HA":           "1",
		"CARLOS_RELEASE_PUBKEY":      "q3J0bXlwdWJsaWNrZXk+/=",
		"CARLOS_SECRETS_KEY":         "c2VjcmV0c2tleQ==",
		"CARLOS_SYSTEM_CHANNEL":      "stable",
		"CARLOS_HIBERNATE_PREFIX":    "fleet",
	}
}

func TestSeedThenFetchIsTodaysFile(t *testing.T) {
	ctx := context.Background()
	p := &fakeParams{vals: map[string]string{}}
	s, err := Seed(ctx, p, "flagship", "ie", today())
	if err != nil {
		t.Fatal(err)
	}
	if s.Shared != 5 || s.Regional != 7 || s.SharedPrefix != "/carlos/flagship/shared/" || s.RegionPrefix != "/carlos/flagship/ie/" {
		t.Fatalf("seeded %+v", s)
	}
	if p.vals["/carlos/flagship/shared/CARLOS_RELEASE_PUBKEY"] != today()["CARLOS_RELEASE_PUBKEY"] || p.vals["/carlos/flagship/ie/CARLOS_REGION"] != "ie" {
		t.Fatalf("layout %v", p.vals)
	}
	// Another region's parameter, and a non-variable under shared, are not
	// this region's host.env.
	p.vals["/carlos/flagship/uk/CARLOS_REGION"] = "uk"
	p.vals["/carlos/flagship/shared/bootstrap-sha256"] = strings.Repeat("a", 64)
	body, err := Fetch(ctx, p, "flagship", "ie")
	if err != nil {
		t.Fatal(err)
	}
	got, err := Parse(body)
	if err != nil {
		t.Fatal(err)
	}
	// A box write assembles host.env for is one its group launched: it
	// takes its group reference (BoxReference), which is never a parameter.
	want := today()
	want[BoxReference] = GroupReference
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("round trip:\n got %v\nwant %v", got, want)
	}
	if !bytes.HasPrefix(body, []byte("# ")) || !bytes.Contains(body, []byte("\nCARLOS_ALERT_SNS_TOPIC_ARN=arn:aws:sns:eu-west-1:123456789012:carlos-alerts\nCARLOS_BOX_REFERENCE=group\nCARLOS_DEPLOYMENT_BUCKET=deploy-bucket\n")) {
		t.Fatalf("not sorted KEY=value lines:\n%s", body)
	}
}

func TestFetchRefusesAMissingRequiredValue(t *testing.T) {
	ctx := context.Background()
	for _, k := range Required {
		p := &fakeParams{vals: map[string]string{}}
		env := today()
		if _, err := Seed(ctx, p, "flagship", "ie", env); err != nil {
			t.Fatal(err)
		}
		for name := range p.vals {
			if strings.HasSuffix(name, "/"+k) {
				delete(p.vals, name)
			}
		}
		_, err := Fetch(ctx, p, "flagship", "ie")
		if !errors.Is(err, ErrMissing) || !strings.Contains(err.Error(), k) {
			t.Fatalf("without %s: %v", k, err)
		}
	}
}

func TestFetchRefusesAFailedReadAndAConflict(t *testing.T) {
	ctx := context.Background()
	p := &fakeParams{vals: map[string]string{}}
	if _, err := Seed(ctx, p, "flagship", "ie", today()); err != nil {
		t.Fatal(err)
	}
	// A refused read is never an empty scope: nothing is assembled.
	p.failPrefix = "/carlos/flagship/shared/"
	if _, err := Fetch(ctx, p, "flagship", "ie"); err == nil || errors.Is(err, ErrMissing) {
		t.Fatalf("failed read: %v", err)
	}
	p.failPrefix = ""
	// A variable in both scopes is one of them wrong.
	p.vals["/carlos/flagship/ie/CARLOS_RELEASE_PUBKEY"] = "other"
	if _, err := Fetch(ctx, p, "flagship", "ie"); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "CARLOS_RELEASE_PUBKEY") {
		t.Fatalf("conflict: %v", err)
	}
}

func TestRenderRefusesAnUnsafeValueWithoutPrintingIt(t *testing.T) {
	env := today()
	env["CARLOS_SECRETS_KEY"] = "abc$(reboot)"
	_, err := Render(env)
	if !errors.Is(err, ErrValue) || !strings.Contains(err.Error(), "CARLOS_SECRETS_KEY") || strings.Contains(err.Error(), "reboot") {
		t.Fatalf("unsafe value: %v", err)
	}
	for _, v := range []string{"a b", "a'b", `a"b`, "a\\b", "a\nb", "a#b", "a;b"} {
		if _, err := Render(map[string]string{"CARLOS_X": v}); !errors.Is(err, ErrValue) {
			t.Fatalf("%q rendered: %v", v, err)
		}
	}
}

func TestSeedNeverChangesASharedValue(t *testing.T) {
	ctx := context.Background()
	p := &fakeParams{vals: map[string]string{}}
	if _, err := Seed(ctx, p, "flagship", "ie", today()); err != nil {
		t.Fatal(err)
	}
	// A second region with the same shared values writes only its own.
	uk := today()
	uk["CARLOS_REGION"], uk["CARLOS_HIBERNATE_BUCKET"] = "uk", "data-uk"
	p.sets = nil
	s, err := Seed(ctx, p, "flagship", "uk", uk)
	if err != nil {
		t.Fatal(err)
	}
	if s.Shared != 0 {
		t.Fatalf("rewrote shared values: %v", p.sets)
	}
	// A third region whose file disagrees on a shared value writes nothing.
	au := today()
	au["CARLOS_REGION"], au["CARLOS_SECRETS_KEY"] = "au", "b3RoZXI="
	p.sets = nil
	if _, err := Seed(ctx, p, "flagship", "au", au); !errors.Is(err, ErrConflict) || len(p.sets) != 0 {
		t.Fatalf("conflicting shared value: %v, wrote %v", err, p.sets)
	}
	// A group box's own host.env seeds no BoxReference.
	grp := today()
	grp[BoxReference] = GroupReference
	p.sets = nil
	if _, err := Seed(ctx, p, "flagship", "ie", grp); err != nil || slices.ContainsFunc(p.sets, func(n string) bool { return strings.HasSuffix(n, BoxReference) }) {
		t.Fatalf("seeded %v: %v", p.sets, err)
	}
	// An incomplete file writes nothing either.
	partial := today()
	delete(partial, "CARLOS_REGION_HA")
	p.sets = nil
	if _, err := Seed(ctx, p, "flagship", "au", partial); !errors.Is(err, ErrMissing) || len(p.sets) != 0 {
		t.Fatalf("incomplete file: %v, wrote %v", err, p.sets)
	}
}

// R4: two seeds racing for a shared value. The second read before the
// first wrote, so both try to create it; the second's SetNew is refused,
// it reads the value back, and it goes on only if the value is its own.
func TestSeedRacesForASharedValueAndOnlyOneWins(t *testing.T) {
	ctx := context.Background()
	p := &fakeParams{vals: map[string]string{}}
	if _, err := Seed(ctx, p, "flagship", "ie", today()); err != nil {
		t.Fatal(err)
	}
	// The same shared values: nothing shared is written, the region's are.
	uk := today()
	uk["CARLOS_REGION"] = "uk"
	p.staleOnce, p.sets = "/carlos/flagship/shared/", nil
	s, err := Seed(ctx, p, "flagship", "uk", uk)
	if err != nil || s.Shared != 0 || s.Regional != 7 {
		t.Fatalf("same values: %+v %v, wrote %v", s, err, p.sets)
	}
	// A different secrets key: refused, naming the variable and never
	// either value, and the first seed's value stands.
	au := today()
	au["CARLOS_REGION"], au["CARLOS_SECRETS_KEY"] = "au", "b3RoZXI="
	p.staleOnce, p.sets = "/carlos/flagship/shared/", nil
	_, err = Seed(ctx, p, "flagship", "au", au)
	if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "CARLOS_SECRETS_KEY") || strings.Contains(err.Error(), "b3RoZXI=") || strings.Contains(err.Error(), today()["CARLOS_SECRETS_KEY"]) {
		t.Fatalf("racing seed: %v", err)
	}
	if p.vals["/carlos/flagship/shared/CARLOS_SECRETS_KEY"] != today()["CARLOS_SECRETS_KEY"] || len(p.sets) != 0 {
		t.Fatalf("the second seed changed or wrote %v", p.sets)
	}
}

func TestPrefixAndParse(t *testing.T) {
	if _, err := Prefix("flagship", "../x"); !errors.Is(err, ErrValue) {
		t.Fatalf("bad scope: %v", err)
	}
	if _, err := Fetch(context.Background(), &fakeParams{}, "flagship", SharedScope); !errors.Is(err, ErrValue) {
		t.Fatalf("shared as a region: %v", err)
	}
	got, err := Parse([]byte("# comment\n\nexport CARLOS_REGION=\"ie\"\nCARLOS_HOST_CLAIM='1'\n"))
	if err != nil || !reflect.DeepEqual(got, map[string]string{"CARLOS_REGION": "ie", "CARLOS_HOST_CLAIM": "1"}) {
		t.Fatalf("parse: %v %v", got, err)
	}
	for _, body := range []string{"CARLOS_REGION=ie\nCARLOS_REGION=uk\n", "not an assignment\n", "lower=x\n"} {
		if _, err := Parse([]byte(body)); !errors.Is(err, ErrValue) {
			t.Fatalf("%q parsed: %v", body, err)
		}
	}
}

// The command: write refuses without root and leaves no file on a failed
// assembly; with root it writes 0600; seed reads the named file.
func TestHostEnvCommand(t *testing.T) {
	ctx := context.Background()
	dir := withHostEnvRoot(t)
	out := filepath.Join(dir, "etc", "carlos", "host.env")
	p := &fakeParams{vals: map[string]string{}}
	open := func(context.Context, string, string) (Params, error) { return p, nil }
	var stdout bytes.Buffer
	args := []string{"write", "--deployment", "flagship", "--region", "ie"}
	if err := runHostEnv(ctx, args, &stdout, 1000, open); err == nil || !strings.Contains(err.Error(), "root") {
		t.Fatalf("non-root write: %v", err)
	}
	if err := runHostEnv(ctx, args, &stdout, 0, open); !errors.Is(err, ErrMissing) {
		t.Fatalf("write with no parameters: %v", err)
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatalf("a failed write left a file: %v", err)
	}
	from := filepath.Join(dir, "today.env")
	body, _ := Render(today())
	if err := os.WriteFile(from, body, 0o600); err != nil {
		t.Fatal(err)
	}
	seed := []string{"seed", "--deployment", "flagship", "--region", "ie", "--kms-key", "alias/carlos-flagship-config", "--from", from}
	if err := runHostEnv(ctx, seed, &stdout, 1000, open); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stdout.String(), "wrote 7 parameters under /carlos/flagship/ie/ and 5 under /carlos/flagship/shared/\n") {
		t.Fatalf("output %q", stdout.String())
	}
	err := runHostEnv(ctx, args, &stdout, 0, open)
	if runtime.GOOS != "linux" {
		if err == nil || !strings.Contains(err.Error(), "runs only on Linux") {
			t.Fatalf("write off Linux: %v", err)
		}
	} else {
		if err != nil {
			t.Fatal(err)
		}
		fi, err := os.Stat(out)
		if err != nil || fi.Mode().Perm() != 0o600 {
			t.Fatalf("host.env: %v %v", fi, err)
		}
		if !strings.Contains(stdout.String(), "wrote "+out+" from the parameters for ie\n") {
			t.Fatalf("output %q", stdout.String())
		}
	}
	// The path is fixed: there is no flag to move it.
	for _, bad := range [][]string{nil, {"seed", "--deployment", "flagship", "--region", "ie"}, {"write", "--region", "ie"}, {"read"}, append(args, "--out", filepath.Join(dir, "elsewhere"))} {
		if err := runHostEnv(ctx, bad, &stdout, 0, open); err == nil || !strings.HasPrefix(err.Error(), "usage: carlos system host-env") {
			t.Fatalf("%v: %v", bad, err)
		}
	}
}

// runHostEnv's census conditions (platform-1e, region-ha-2b): write takes
// only allowlisted names, refuses values that could start a second line,
// end the file or change how systemd reads it, and writes through no
// symlinked directory. A refusal names the variable, never the value.
func TestWriteTakesOnlyAllowedNamesAndSafeValues(t *testing.T) {
	ctx := context.Background()
	p := &fakeParams{vals: map[string]string{}}
	if _, err := Seed(ctx, p, "flagship", "ie", today()); err != nil {
		t.Fatal(err)
	}
	// A name off the allowlist, under either scope, is refused by name.
	for _, name := range []string{"/carlos/flagship/ie/CARLOS_PRIVATE_IP", "/carlos/flagship/shared/CARLOS_FLEET"} {
		p.vals[name] = "10.0.0.9"
		_, err := Fetch(ctx, p, "flagship", "ie")
		short := name[strings.LastIndex(name, "/")+1:]
		if !errors.Is(err, ErrValue) || !strings.Contains(err.Error(), short) || strings.Contains(err.Error(), "10.0.0.9") {
			t.Fatalf("%s: %v", name, err)
		}
		delete(p.vals, name)
	}
	// Seeding a file with such a name writes nothing.
	odd := today()
	odd["CARLOS_POOLS"] = "gold"
	p.sets = nil
	if _, err := Seed(ctx, p, "flagship", "uk", odd); !errors.Is(err, ErrValue) || !strings.Contains(err.Error(), "CARLOS_POOLS") || len(p.sets) != 0 {
		t.Fatalf("seed with an unknown name: %v, wrote %v", err, p.sets)
	}
	// Values that would break a line, end the file early or change how
	// systemd reads it.
	for _, v := range []string{"a\nCARLOS_REGION=uk", "a\x00b", "a\rb", "$(id)", "a b", "\"quoted\""} {
		p.vals["/carlos/flagship/ie/CARLOS_HIBERNATE_PREFIX"] = v
		if _, err := Fetch(ctx, p, "flagship", "ie"); !errors.Is(err, ErrValue) || strings.Contains(err.Error(), v) {
			t.Fatalf("%q: %v", v, err)
		}
	}
}

// withHostEnvRoot points write's fixed path at a directory of the test's
// own, with an etc in it as a box has one.
func withHostEnvRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "etc"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(root, "etc"), 0o755); err != nil {
		t.Fatal(err)
	}
	was := hostEnvRoot
	hostEnvRoot = root
	t.Cleanup(func() { hostEnvRoot = was })
	return root
}

// A provider token is not on the allowlist: Assemble and Seed refuse it by
// name, and the refusal never carries its value.
func TestDNSProviderTokenIsRefusedByNameNotValue(t *testing.T) {
	const name, secret = "CARLOS_DNSIMPLE_TOKEN", "tok-9f8e7d6c"
	if Allowed(name) {
		t.Fatalf("%s is on the allowlist", name)
	}
	check := func(what string, err error) {
		t.Helper()
		if !errors.Is(err, ErrValue) || !strings.Contains(err.Error(), name) || strings.Contains(err.Error(), secret) {
			t.Fatalf("%s: %v", what, err)
		}
	}
	env := today()
	env[name] = secret
	shared, regional := Split(env)
	_, err := Assemble(shared, regional)
	check("Assemble", err)
	p := &fakeParams{vals: map[string]string{}}
	_, err = Seed(context.Background(), p, "flagship", "ie", env)
	check("Seed", err)
	if len(p.sets) != 0 {
		t.Fatalf("Seed wrote %v", p.sets)
	}
}

// The status destination overrides are off the allowlist: a group box
// reports to the deployment bucket, unprefixed, where the console reads,
// while joining and once hosting. So is the alert webhook, whose URL can
// carry a credential. Assemble and Seed refuse each by name, and the
// refusal never carries its value.
func TestStatusOverridesAndTheAlertWebhookAreRefusedByNameNotValue(t *testing.T) {
	for name, value := range map[string]string{
		"CARLOS_STATUS_BUCKET": "other-status-bucket-5c1d",
		"CARLOS_STATUS_PREFIX": "fleets-prefix-7a2b",
		"CARLOS_STATUS_REGION": "ap-southeast-9z",
		"CARLOS_ALERT_WEBHOOK": "https://hooks.example.com/services/T0/B0/s3cr3t-4e5f",
	} {
		t.Run(name, func(t *testing.T) {
			if Allowed(name) {
				t.Fatalf("%s is on the allowlist", name)
			}
			check := func(what string, err error) {
				t.Helper()
				if !errors.Is(err, ErrValue) || !strings.Contains(err.Error(), name) || strings.Contains(err.Error(), value) {
					t.Fatalf("%s: %v", what, err)
				}
			}
			env := today()
			env[name] = value
			shared, regional := Split(env)
			_, err := Assemble(shared, regional)
			check("Assemble", err)
			p := &fakeParams{vals: map[string]string{}}
			_, err = Seed(context.Background(), p, "flagship", "ie", env)
			check("Seed", err)
			if len(p.sets) != 0 {
				t.Fatalf("Seed wrote %v", p.sets)
			}
		})
	}
}

func TestSingleTenantIsAnAllowedHostEnvVariable(t *testing.T) {
	if !Allowed("CARLOS_DEPLOYMENT_SINGLE_TENANT") {
		t.Fatal("CARLOS_DEPLOYMENT_SINGLE_TENANT is not in the host.env allowlist")
	}
	if !sort.StringsAreSorted(Optional) {
		t.Error("Optional is no longer sorted")
	}
}

// TestStatusNameRegionIsAllowed: a group box's host.env can carry its
// display-name region (regional box names, 2026-10-25). Like
// STATUS_BOX_REGION it selects no authority; it only themes a name.
func TestStatusNameRegionIsAllowed(t *testing.T) {
	if !Allowed("STATUS_NAME_REGION") {
		t.Fatal("STATUS_NAME_REGION is not allowed in host.env")
	}
}

func TestDemoAPIHostEnv(t *testing.T) {
	for _, present := range []bool{false, true} {
		env := today()
		if present {
			env["CARLOS_DEMO_API_ORIGIN"] = "https://example.com"
			env["CARLOS_DEMO_API_CONSOLE_ORIGIN"] = "https://console.example.com"
		}
		p := &fakeParams{vals: map[string]string{}}
		if _, err := Seed(t.Context(), p, "shop", "ie", env); err != nil {
			t.Fatal(err)
		}
		body, err := Fetch(t.Context(), p, "shop", "ie")
		if err != nil {
			t.Fatal(err)
		}
		got, err := Parse(body)
		if err != nil {
			t.Fatal(err)
		}
		for _, k := range []string{"CARLOS_DEMO_API_ORIGIN", "CARLOS_DEMO_API_CONSOLE_ORIGIN"} {
			if got[k] != env[k] {
				t.Errorf("round trip lost %s", k)
			}
		}
	}
}

func TestDemoAPIOriginPair(t *testing.T) {
	const siteKey, consoleKey = "CARLOS_DEMO_API_ORIGIN", "CARLOS_DEMO_API_CONSOLE_ORIGIN"
	for _, group := range []bool{false, true} {
		for _, layout := range []string{"regional", "shared", "split", "reverse"} {
			for _, pair := range []struct {
				name, site, console string
				valid               bool
			}{
				{"disabled", "", "", true},
				{"enabled", "https://example.com", "https://console.example.com", true},
				{"siteOnly", "https://example.com", "", false},
				{"consoleOnly", "", "https://console.example.com", false},
				{"equal", "https://example.com", "https://example.com", false},
				{"badSite", "http://example.com", "https://console.example.com", false},
				{"badConsole", "https://example.com", "https://console.example.com/path", false},
			} {
				t.Run(fmt.Sprintf("group=%t/%s/%s", group, layout, pair.name), func(t *testing.T) {
					c, regional := groupEnvFixture()
					if !group {
						regional = today()
					}
					shared := map[string]string{}
					siteScope, consoleScope := regional, regional
					if layout == "shared" || layout == "reverse" {
						siteScope = shared
					}
					if layout == "shared" || layout == "split" {
						consoleScope = shared
					}
					siteScope[siteKey], consoleScope[consoleKey] = pair.site, pair.console
					var env map[string]string
					var err error
					if group {
						env, err = AssembleGroup(shared, regional, c, "queue")
					} else {
						env, err = Assemble(shared, regional)
					}
					if pair.valid {
						if err != nil || env[siteKey] != pair.site || env[consoleKey] != pair.console {
							t.Fatalf("valid pair: %v", err)
						}
					} else if !errors.Is(err, ErrValue) || env != nil {
						t.Fatalf("invalid pair: %v", err)
					}
				})
			}
		}
	}
}

// The W6 ingress drain's target groups (fixed-edge ingress drain spec
// §4.1): a fixed box attached to an NLB names them in
// CARLOS_INGRESS_TARGET_GROUPS. Seed and Fetch carry the value through;
// a value that is not a list of target group ARNs is refused by write and
// by seed alike, never carried to a box.
const (
	ingressTG80  = "arn:aws:elasticloadbalancing:eu-west-1:123456789012:targetgroup/shop-80/0123456789abcdef"
	ingressTG443 = "arn:aws:elasticloadbalancing:eu-west-1:123456789012:targetgroup/shop-443/fedcba9876543210"
)

func TestIngressTargetGroupsHostEnv(t *testing.T) {
	const key = "CARLOS_INGRESS_TARGET_GROUPS"
	if !Allowed(key) {
		t.Fatalf("%s is not in the host.env allowlist", key)
	}
	for _, value := range []string{"", ingressTG80, ingressTG80 + "," + ingressTG443} {
		env := today()
		if value != "" {
			env[key] = value
		}
		p := &fakeParams{vals: map[string]string{}}
		if _, err := Seed(t.Context(), p, "shop", "ie", env); err != nil {
			t.Fatalf("seed %q: %v", value, err)
		}
		if value != "" && p.vals["/carlos/shop/ie/"+key] != value {
			t.Fatalf("seed %q put it %v", value, p.vals)
		}
		body, err := Fetch(t.Context(), p, "shop", "ie")
		if err != nil {
			t.Fatalf("fetch %q: %v", value, err)
		}
		got, err := Parse(body)
		if err != nil {
			t.Fatal(err)
		}
		if got[key] != value {
			t.Errorf("round trip of %q gave %q", value, got[key])
		}
	}
}

func TestIngressTargetGroupsRefusedWhenNotTargetGroupARNs(t *testing.T) {
	const key = "CARLOS_INGRESS_TARGET_GROUPS"
	otherAccount := strings.Replace(ingressTG443, "123456789012", "210987654321", 1)
	otherRegion := strings.Replace(ingressTG443, "eu-west-1", "eu-west-2", 1)
	for name, value := range map[string]string{
		"notAnARN":       "shop-80",
		"notELB":         "arn:aws:sns:eu-west-1:123456789012:carlos-alerts",
		"loadBalancer":   "arn:aws:elasticloadbalancing:eu-west-1:123456789012:loadbalancer/net/shop/0123456789abcdef",
		"emptyEntry":     ingressTG80 + ",",
		"repeated":       ingressTG80 + "," + ingressTG80,
		"twoAccounts":    ingressTG80 + "," + otherAccount,
		"twoRegions":     ingressTG80 + "," + otherRegion,
		"onlyASeparator": ",",
		// A malformed account or region agrees with itself, so it must be
		// refused on its own form, not only by comparing entries.
		"accountNotDigits":  strings.Replace(ingressTG80, "123456789012", "abc", 1),
		"accountTooShort":   strings.Replace(ingressTG80, "123456789012", "12345678901", 1),
		"regionMalformed":   strings.Replace(ingressTG80, "eu-west-1", "EU_WEST", 1),
		"regionEmpty":       strings.Replace(ingressTG80, "eu-west-1", "", 1),
		"bothMalformedPair": strings.Replace(strings.Replace(ingressTG80, "123456789012", "x", 1), "eu-west-1", "y", 1) + "," + strings.Replace(strings.Replace(ingressTG443, "123456789012", "x", 1), "eu-west-1", "y", 1),
	} {
		t.Run(name, func(t *testing.T) {
			env := today()
			env[key] = value
			p := &fakeParams{vals: map[string]string{}}
			if _, err := Seed(t.Context(), p, "shop", "ie", env); !errors.Is(err, ErrValue) {
				t.Fatalf("seed: %v, want ErrValue", err)
			}
			if len(p.sets) != 0 {
				t.Fatalf("seed wrote %v before refusing", p.sets)
			}
			shared, regional := Split(env)
			if got, err := Assemble(shared, regional); !errors.Is(err, ErrValue) || got != nil {
				t.Fatalf("assemble: %v, want ErrValue", err)
			}
		})
	}
}

// A group box's host.env knows its account and AWS region (GroupConfig),
// so the names are checked against them as the drain would. Group members
// never arm the ingress drain (spec §4.1), but a value seeded from a fixed
// box's file must still be one the drain could read.
func TestIngressTargetGroupsInAGroupBoxHostEnv(t *testing.T) {
	const key = "CARLOS_INGRESS_TARGET_GROUPS"
	for name, c := range map[string]struct {
		value string
		valid bool
	}{
		"absent":        {"", true},
		"own":           {ingressTG80 + "," + ingressTG443, true},
		"otherAccount":  {strings.Replace(ingressTG80, "123456789012", "210987654321", 1), false},
		"otherRegion":   {strings.Replace(ingressTG80, "eu-west-1", "eu-west-2", 1), false},
		"notTargetGrps": {"shop-80", false},
	} {
		t.Run(name, func(t *testing.T) {
			gc, env := groupEnvFixture()
			if c.value != "" {
				env[key] = c.value
			}
			got, err := AssembleGroup(nil, env, gc, "queue")
			if c.valid {
				if err != nil || got[key] != c.value {
					t.Fatalf("valid %q: %v", c.value, err)
				}
			} else if !errors.Is(err, ErrValue) || got != nil {
				t.Fatalf("invalid %q: %v, want ErrValue", c.value, err)
			}
		})
	}
}

// The region NLB's private node addresses the edge trusts to send a PROXY
// protocol v2 header (edge PROXY protocol spec §4.2). Seed and Fetch
// carry the value through; anything but 1 to 16 distinct private IPv4
// addresses is refused by write and by seed alike, by name, never by
// value.
func TestProxySourcesHostEnv(t *testing.T) {
	const key = "CARLOS_INGRESS_PROXY_SOURCES"
	if !Allowed(key) {
		t.Fatalf("%s is not in the host.env allowlist", key)
	}
	for _, value := range []string{"", "172.31.29.110", "172.31.29.110,172.31.11.189"} {
		env := today()
		if value != "" {
			env[key] = value
		}
		p := &fakeParams{vals: map[string]string{}}
		if _, err := Seed(t.Context(), p, "shop", "ie", env); err != nil {
			t.Fatalf("seed %q: %v", value, err)
		}
		if value != "" && p.vals["/carlos/shop/ie/"+key] != value {
			t.Fatalf("seed %q put it %v", value, p.vals)
		}
		body, err := Fetch(t.Context(), p, "shop", "ie")
		if err != nil {
			t.Fatalf("fetch %q: %v", value, err)
		}
		got, err := Parse(body)
		if err != nil {
			t.Fatal(err)
		}
		if got[key] != value {
			t.Errorf("round trip of %q gave %q", value, got[key])
		}
	}
}

func TestProxySourcesParse(t *testing.T) {
	sixteen := make([]string, 16)
	var sixteenAddrs []netip.Addr
	for i := range sixteen {
		sixteen[i] = fmt.Sprintf("10.0.0.%d", i+1)
		sixteenAddrs = append(sixteenAddrs, netip.MustParseAddr(sixteen[i]))
	}
	for value, want := range map[string][]netip.Addr{
		"":                            nil,
		"  ":                          nil,
		"172.31.29.110":               {netip.MustParseAddr("172.31.29.110")},
		"172.31.29.110,172.31.11.189": {netip.MustParseAddr("172.31.29.110"), netip.MustParseAddr("172.31.11.189")},
		"10.1.2.3,192.168.0.9":        {netip.MustParseAddr("10.1.2.3"), netip.MustParseAddr("192.168.0.9")},
		strings.Join(sixteen, ","):    sixteenAddrs,
	} {
		got, err := ParseProxySources(value)
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("ParseProxySources(%q) = %v, %v; want %v", value, got, err, want)
		}
	}
}

func TestProxySourcesRefused(t *testing.T) {
	const key = "CARLOS_INGRESS_PROXY_SOURCES"
	seventeen := make([]string, 17)
	for i := range seventeen {
		seventeen[i] = fmt.Sprintf("172.31.1.%d", i+1)
	}
	for name, value := range map[string]string{
		"public":     "54.77.110.223",
		"repeated":   "172.31.1.1,172.31.1.1",
		"ipv6":       "fe80::1",
		"emptyEntry": "172.31.1.1,",
		"seventeen":  strings.Join(seventeen, ","),
		"cidr":       "172.31.1.1/32",
	} {
		t.Run(name, func(t *testing.T) {
			checkMessage := func(what string, err error) {
				t.Helper()
				if !strings.Contains(err.Error(), key) {
					t.Errorf("%s: %q does not name %s", what, err, key)
				}
				if strings.Contains(err.Error(), value) {
					t.Errorf("%s: %q prints the value", what, err)
				}
			}
			addrs, err := ParseProxySources(value)
			if !errors.Is(err, ErrValue) || addrs != nil {
				t.Fatalf("parse: %v, %v; want ErrValue", addrs, err)
			}
			checkMessage("parse", err)
			env := today()
			env[key] = value
			p := &fakeParams{vals: map[string]string{}}
			_, err = Seed(t.Context(), p, "shop", "ie", env)
			if !errors.Is(err, ErrValue) {
				t.Fatalf("seed: %v, want ErrValue", err)
			}
			checkMessage("seed", err)
			if len(p.sets) != 0 {
				t.Fatalf("seed wrote %v before refusing", p.sets)
			}
			shared, regional := Split(env)
			got, err := Assemble(shared, regional)
			if !errors.Is(err, ErrValue) || got != nil {
				t.Fatalf("assemble: %v, want ErrValue", err)
			}
			checkMessage("assemble", err)
		})
	}
}

// A group box's host.env is assembled by AssembleGroup, which must refuse
// a bad value the same way: group members are the boxes the region NLB
// sends PROXY headers to.
func TestProxySourcesInAGroupBoxHostEnv(t *testing.T) {
	const key = "CARLOS_INGRESS_PROXY_SOURCES"
	for name, c := range map[string]struct {
		value string
		valid bool
	}{
		"absent": {"", true},
		"pair":   {"172.31.29.110,172.31.11.189", true},
		"public": {"54.77.110.223", false},
	} {
		t.Run(name, func(t *testing.T) {
			gc, env := groupEnvFixture()
			if c.value != "" {
				env[key] = c.value
			}
			got, err := AssembleGroup(nil, env, gc, "queue")
			if c.valid {
				if err != nil || got[key] != c.value {
					t.Fatalf("valid %q: %v", c.value, err)
				}
			} else if !errors.Is(err, ErrValue) || got != nil || !strings.Contains(err.Error(), key) || strings.Contains(err.Error(), c.value) {
				t.Fatalf("invalid %q: %v, want ErrValue naming %s only", c.value, err, key)
			}
		})
	}
}

// The box-local mailer's two AWS regions (platform mail submission plan,
// Task 5) pass both assembly paths: a fixed box's host.env and a group
// box's.
func TestHostEnvAllowsMailRegion(t *testing.T) {
	for _, k := range []string{"CARLOS_MAIL_REGION", "CARLOS_DEPLOYMENT_REGION"} {
		if !Allowed(k) {
			t.Fatalf("%s is not on the allowlist", k)
		}
	}
	env := today()
	env["CARLOS_MAIL_REGION"] = "eu-west-1"
	env["CARLOS_DEPLOYMENT_REGION"] = "us-east-1"
	shared, regional := Split(env)
	got, err := Assemble(shared, regional)
	if err != nil {
		t.Fatalf("Assemble: %v", err)
	}
	if got["CARLOS_MAIL_REGION"] != "eu-west-1" || got["CARLOS_DEPLOYMENT_REGION"] != "us-east-1" {
		t.Fatalf("Assemble dropped them: %v", got)
	}
	c, genv := groupEnvFixture()
	genv["CARLOS_MAIL_REGION"] = "eu-west-1"
	genv["CARLOS_DEPLOYMENT_REGION"] = "us-east-1"
	gg, err := AssembleGroup(nil, genv, c, "queue")
	if err != nil {
		t.Fatalf("AssembleGroup: %v", err)
	}
	if gg["CARLOS_MAIL_REGION"] != "eu-west-1" || gg["CARLOS_DEPLOYMENT_REGION"] != "us-east-1" {
		t.Fatalf("AssembleGroup dropped them: %v", gg)
	}
}

// The region HA storage generations switch (spec 2026-11-12 §9) is set
// per group by the release manager through the region's parameters. It
// passes write, seed and group assembly as exactly "", "0", "off", "on"
// or "fast"; anything else is refused by all three with ErrValue naming
// the variable, never the value.
func TestGenerationsSwitchHostEnv(t *testing.T) {
	const key = "CARLOS_HA_GENERATIONS"
	if !Allowed(key) {
		t.Fatalf("%s is not in the host.env allowlist", key)
	}
	for _, c := range []struct {
		value string
		valid bool
	}{
		{"", true}, {"0", true}, {"off", true}, {"on", true}, {"fast", true},
		{"1", false}, {"ON", false}, {"true", false}, {" on", false}, {"fastest", false},
	} {
		t.Run(fmt.Sprintf("%q", c.value), func(t *testing.T) {
			refused := func(what string, err error) {
				t.Helper()
				if c.valid && err != nil {
					t.Fatalf("%s %q: %v", what, c.value, err)
				}
				if !c.valid && (!errors.Is(err, ErrValue) || !strings.Contains(err.Error(), key) || (c.value != "" && strings.Contains(err.Error(), ": "+c.value))) {
					t.Fatalf("%s %q: %v, want ErrValue naming %s only", what, c.value, err, key)
				}
			}
			env := today()
			if c.value != "" {
				env[key] = c.value
			}
			shared, regional := Split(env)
			got, err := Assemble(shared, regional)
			refused("Assemble", err)
			if c.valid && got[key] != c.value {
				t.Fatalf("Assemble gave %q", got[key])
			}
			p := &fakeParams{vals: map[string]string{}}
			_, err = Seed(t.Context(), p, "shop", "ie", env)
			refused("Seed", err)
			if c.valid && c.value != "" {
				if p.vals["/carlos/shop/ie/"+key] != c.value {
					t.Fatalf("seed put %v", p.vals)
				}
				body, err := Fetch(t.Context(), p, "shop", "ie")
				if err != nil {
					t.Fatal(err)
				}
				if back, err := Parse(body); err != nil || back[key] != c.value {
					t.Fatalf("round trip gave %q, %v", back[key], err)
				}
			}
			if !c.valid && len(p.vals) != 0 {
				t.Fatalf("a refused seed wrote %v", p.vals)
			}
			gc, genv := groupEnvFixture()
			if c.value != "" {
				genv[key] = c.value
			}
			gotGroup, err := AssembleGroup(nil, genv, gc, "queue")
			refused("AssembleGroup", err)
			if c.valid && gotGroup[key] != c.value {
				t.Fatalf("AssembleGroup gave %q", gotGroup[key])
			}
		})
	}
}

// "single" is a fixed box's value (single-box generations): a box that
// serves its region's HA instances alone. The region's parameters build a
// group member's host.env, so Seed, Fetch and AssembleGroup refuse it, and
// nothing is written. Assemble has no box reference to judge by and
// passes it on.
func TestGenerationsSingleRefusedForAGroup(t *testing.T) {
	const key = "CARLOS_HA_GENERATIONS"
	refused := func(what string, err error) {
		t.Helper()
		if !errors.Is(err, ErrValue) || !strings.Contains(err.Error(), key) {
			t.Fatalf("%s: %v, want ErrValue naming %s", what, err, key)
		}
	}
	env := today()
	env[key] = "single"
	shared, regional := Split(env)
	if got, err := Assemble(shared, regional); err != nil || got[key] != "single" {
		t.Fatalf("Assemble gave %q, %v", got[key], err)
	}
	p := &fakeParams{vals: map[string]string{}}
	_, err := Seed(t.Context(), p, "shop", "ie", env)
	refused("Seed", err)
	if len(p.vals) != 0 {
		t.Fatalf("a refused seed wrote %v", p.vals)
	}
	if _, err := Seed(t.Context(), p, "shop", "ie", today()); err != nil {
		t.Fatal(err)
	}
	p.vals["/carlos/shop/ie/"+key] = "single"
	_, err = Fetch(t.Context(), p, "shop", "ie")
	refused("Fetch", err)
	gc, genv := groupEnvFixture()
	genv[key] = "single"
	_, err = AssembleGroup(nil, genv, gc, "queue")
	refused("AssembleGroup", err)
}

// The pool caps, fair share and crawler lane modes may be delivered to a box's host.env.
func TestBackhaulPoolSettingsAllowed(t *testing.T) {
	for _, k := range []string{"CARLOS_BACKHAUL_QUEUE", "CARLOS_BACKHAUL_CRAWLER_LANE", "CARLOS_BACKHAUL_FAIR_SHARE", "CARLOS_BACKHAUL_MAX_INFLIGHT", "CARLOS_BACKHAUL_MAX_STREAMS"} {
		if !Allowed(k) {
			t.Errorf("%s is not allowed in host.env", k)
		}
	}
}
