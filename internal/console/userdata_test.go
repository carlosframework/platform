package console

// buildBoxUserData (userdata.go) is the entire first boot for a
// platform-provisioned fleet box: no operator ever follows up on it, so
// these assertions pin the exact shape a cold box depends on — ordering,
// the fleet contract's exact env-key set (no more, no less), plain
// `carlos bootstrap` (never -offcloud: a managed box authenticates via its
// EC2 instance profile, -offcloud is for boxes without one), the diagnostic
// breadcrumbs a box with no SSM/SSH otherwise has no way to surface,
// timeouts/lock-waits that keep a hostile network or a racing apt-daily
// from hanging first boot forever, IMDS confinement + persisted-script
// cleanup, and that every param is refused before it can reach a heredoc
// that is later SOURCED AS ROOT.

import (
	"strings"
	"testing"
)

// testToken is a valid mintFleetToken-shaped plaintext: 64 lowercase hex
// characters (hex.EncodeToString of 32 random bytes).
const testToken = "abcdef0123456789abcdef0123456789abcdef0123456789abcdef01234567"

func testBoxUserDataParams() boxUserDataParams {
	return boxUserDataParams{
		Fleet:         "acme",
		Label:         "box1",
		Token:         testToken,
		TunnelURL:     "https://edge.acme.oncarlos.com",
		Bucket:        "carlos-fleet-acme-eu-west-1",
		BucketRegion:  "eu-west-1",
		ReleasePubKey: "base64pubkeymaterial==",
		StatusRegion:  "eu-west-1",
	}
}

// heredocBody extracts the text between a `cat >path <<'EOF'` opener and its
// closing bare "EOF" line, so key-set and ordering assertions look only at
// what actually lands on disk in that file — not at comments or other
// heredocs that happen to share the delimiter name.
func heredocBody(t *testing.T, script, opener string) string {
	t.Helper()
	start := strings.Index(script, opener)
	if start == -1 {
		t.Fatalf("script missing heredoc opener %q", opener)
	}
	rest := script[start+len(opener):]
	end := strings.Index(rest, "\nEOF\n")
	if end == -1 {
		t.Fatalf("script missing closing EOF for heredoc opener %q", opener)
	}
	return rest[:end]
}

func mustBuild(t *testing.T, p boxUserDataParams) string {
	t.Helper()
	script, err := buildBoxUserData(p)
	if err != nil {
		t.Fatalf("buildBoxUserData: unexpected error: %v", err)
	}
	return script
}

func TestBuildBoxUserDataOrderAndShape(t *testing.T) {
	p := testBoxUserDataParams()
	script := mustBuild(t, p)

	if !strings.HasPrefix(script, "#!/bin/bash -eu\n") {
		t.Fatalf("script must start with a plain bash shebang (-eu), got prefix %q", script[:min(40, len(script))])
	}
	if !strings.Contains(script, "set -o pipefail") {
		t.Fatalf("script must set pipefail")
	}

	// Every element this cold box depends on, in the order it must run.
	markers := []string{
		"set -o pipefail",
		"breadcrumb() {",
		"trap 'breadcrumb \"carlos managed box — first boot FAILED at line $LINENO (exit $?)\"' ERR",
		"useradd --system --home /opt/carlos --shell /usr/sbin/nologin carlos",
		"mkdir -p /data /opt/carlos/versions /opt/carlos/live /etc/carlos",
		"chown -R carlos:carlos /data",
		"chmod 0711 /data",
		"d /run/carlos 0755 carlos carlos -",
		"systemd-tmpfiles --create",
		"apt-get -o DPkg::Lock::Timeout=120 update -q",
		"apt-get -o DPkg::Lock::Timeout=120 install -qy unattended-upgrades curl",
		"systemctl enable --now unattended-upgrades",
		"cat >/etc/carlos/host.env <<'EOF'",
		"chmod 0600 /etc/carlos/host.env",
		"curl -fsS --connect-timeout 10 --max-time 60",
		"Carlos-Tunnel-Name: $CARLOS_TUNNEL_NAME",
		"Authorization: Bearer $CARLOS_TUNNEL_TOKEN",
		"$CARLOS_TUNNEL_URL/store/o/bootstrap/carlos",
		"sleep 10",
		"install -m 0755",
		"/opt/carlos/carlos bootstrap",
		"169.254.169.254",
		"shred -u /var/lib/cloud/instance/user-data.txt",
		"systemctl start carlos-edge",
		"carlos managed box — first boot ok $CARLOS_FLEET/$CARLOS_FLEET_BOX",
	}

	last := -1
	for _, m := range markers {
		idx := strings.Index(script, m)
		if idx == -1 {
			t.Fatalf("script missing expected marker %q", m)
		}
		if idx <= last {
			t.Fatalf("marker %q out of order (at %d, previous at %d)", m, idx, last)
		}
		last = idx
	}

	if strings.Count(script, "curl -fsS") != 1 {
		t.Fatalf("expected exactly one curl invocation (inside the retry loop), got %d", strings.Count(script, "curl -fsS"))
	}

	// chmod 0600 precedes bootstrap — hygiene ordering, not a bootstrap
	// precondition (bootstrap never gates on host.env's mode).
	chmodIdx := strings.Index(script, "chmod 0600 /etc/carlos/host.env")
	bootstrapIdx := strings.Index(script, "/opt/carlos/carlos bootstrap")
	if chmodIdx == -1 || bootstrapIdx == -1 || chmodIdx >= bootstrapIdx {
		t.Fatalf("chmod 0600 /etc/carlos/host.env (%d) must precede bootstrap (%d)", chmodIdx, bootstrapIdx)
	}
	if strings.Contains(script, "-offcloud") {
		t.Fatalf("script must not pass -offcloud: a managed box authenticates via its EC2 instance profile, not a staged credentials file")
	}

	// A managed box never chowns /opt/carlos to the service user — root
	// units exec the binary directly.
	if strings.Contains(script, "chown -R carlos:carlos /data /opt/carlos") {
		t.Fatalf("script must not chown /opt/carlos to carlos — only /data needs service-user ownership")
	}

	// Heredoc delimiter must be quoted so nothing in the env values expands.
	if strings.Contains(script, "<<EOF") {
		t.Fatalf("heredoc delimiter must be quoted ('EOF'), found an unquoted <<EOF")
	}

	if len(script) >= 16*1024 {
		t.Fatalf("script is %d bytes, must stay under 16KB", len(script))
	}
}

func TestBuildBoxUserDataHostEnvKeys(t *testing.T) {
	p := testBoxUserDataParams()
	script := mustBuild(t, p)

	body := heredocBody(t, script, "cat >/etc/carlos/host.env <<'EOF'")

	wantKeysInOrder := []string{
		"AWS_REGION",
		"CARLOS_DATA_DIR",
		"CARLOS_HIBERNATE_BUCKET",
		"CARLOS_HIBERNATE_REGION",
		"CARLOS_FLEET",
		"CARLOS_FLEET_BOX",
		"CARLOS_REGION",
		"CARLOS_RELEASE_PUBKEY",
		"CARLOS_TUNNEL_URL",
		"CARLOS_TUNNEL_NAME",
		"CARLOS_TUNNEL_TOKEN",
		"CARLOS_TRUST_TIER",
		"CARLOS_STATUS_PREFIX",
		"STATUS_BOX_REGION",
	}

	// Exact key set: split each non-empty heredoc line on "=" and compare
	// the ordered key list to wantKeysInOrder exactly — no more, no less,
	// no reordering.
	var gotKeys []string
	for _, line := range strings.Split(strings.TrimSpace(body), "\n") {
		if line == "" {
			continue
		}
		k, _, ok := strings.Cut(line, "=")
		if !ok {
			t.Fatalf("host.env line not in KEY=value form: %q", line)
		}
		gotKeys = append(gotKeys, k)
	}
	if len(gotKeys) != len(wantKeysInOrder) {
		t.Fatalf("host.env has %d keys %v, want %d keys %v", len(gotKeys), gotKeys, len(wantKeysInOrder), wantKeysInOrder)
	}
	for i, k := range wantKeysInOrder {
		if gotKeys[i] != k {
			t.Fatalf("host.env key[%d] = %q, want %q (full order got=%v want=%v)", i, gotKeys[i], k, gotKeys, wantKeysInOrder)
		}
	}

	// Exact values that matter structurally.
	wantLines := []string{
		"AWS_REGION=eu-west-1",              // BUCKET's region, never the box's own
		"CARLOS_HIBERNATE_REGION=eu-west-1", // same bucket region, separate consumer/key
		"CARLOS_REGION=fleet/acme",
		"CARLOS_TUNNEL_NAME=acme/box1",
		"CARLOS_TRUST_TIER=0",
		"CARLOS_STATUS_PREFIX=fleets/acme/",
		"STATUS_BOX_REGION=eu-west-1",
		"CARLOS_HIBERNATE_BUCKET=carlos-fleet-acme-eu-west-1",
		"CARLOS_RELEASE_PUBKEY=base64pubkeymaterial==",
		"CARLOS_TUNNEL_TOKEN=" + testToken,
	}
	for _, want := range wantLines {
		if !strings.Contains(body, want) {
			t.Fatalf("host.env heredoc missing line %q; body:\n%s", want, body)
		}
	}

	// Forbidden keys: instance profile serves the hibernate bucket, the
	// store door serves everything else.
	for _, forbidden := range []string{"CARLOS_DEPLOYMENT_BUCKET=", "AWS_SHARED_CREDENTIALS_FILE="} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("host.env heredoc must not set %s (instance profile, not keys)", forbidden)
		}
	}
}

func TestBuildBoxUserDataTunnelURLTrailingSlashTrimmed(t *testing.T) {
	p := testBoxUserDataParams()
	p.TunnelURL = "https://edge.acme.oncarlos.com/"
	script := mustBuild(t, p)

	body := heredocBody(t, script, "cat >/etc/carlos/host.env <<'EOF'")
	if !strings.Contains(body, "CARLOS_TUNNEL_URL=https://edge.acme.oncarlos.com\n") {
		t.Fatalf("trailing slash on TunnelURL must be trimmed before it lands in host.env; body:\n%s", body)
	}
	if strings.Contains(body, "oncarlos.com/\n") {
		t.Fatalf("host.env still carries the trailing slash — the store door's literal /store/ prefix match would 404 forever")
	}
}

func TestBuildBoxUserDataTokenOnlyInHeredoc(t *testing.T) {
	p := testBoxUserDataParams()
	script := mustBuild(t, p)

	body := heredocBody(t, script, "cat >/etc/carlos/host.env <<'EOF'")

	total := strings.Count(script, p.Token)
	inHeredoc := strings.Count(body, p.Token)
	if total == 0 {
		t.Fatalf("token never appears in the script at all")
	}
	if total != inHeredoc {
		t.Fatalf("plaintext token appears %d times in the script but only %d are inside the host.env heredoc — it must appear ONLY there (never echoed, never in a filename, never in the curl URL)", total, inHeredoc)
	}
	if inHeredoc != 1 {
		t.Fatalf("token should appear exactly once inside the heredoc (CARLOS_TUNNEL_TOKEN=...), got %d", inHeredoc)
	}

	// The curl auth header must reference the token via the sourced env,
	// not re-embed the plaintext.
	if !strings.Contains(script, "Authorization: Bearer $CARLOS_TUNNEL_TOKEN") {
		t.Fatalf("curl Authorization header must reference $CARLOS_TUNNEL_TOKEN, not a re-embedded literal")
	}
}

func TestBuildBoxUserDataBreadcrumbsAndDiagnostics(t *testing.T) {
	p := testBoxUserDataParams()
	script := mustBuild(t, p)

	for _, want := range []string{
		// No SSM/SSH: every failure path plus success write a console +
		// motd breadcrumb, the only zero-box-access diagnostic channel.
		"echo \"$*\" >/dev/console",
		"echo \"$*\" >>/etc/motd",
		"trap 'breadcrumb \"carlos managed box — first boot FAILED at line $LINENO (exit $?)\"' ERR",
		"could not fetch the bootstrap binary after 5 attempts",
		"carlos managed box — first boot ok $CARLOS_FLEET/$CARLOS_FLEET_BOX",
		// No SSM agent install — the fleet instance profile has no
		// ssmmessages permissions, named as the reason in-script.
		"no ssmmessages permissions",
	} {
		if !strings.Contains(script, want) {
			t.Fatalf("script missing diagnostics marker %q", want)
		}
	}

	// No SSM agent install block (dropped from host-init.sh's shape).
	if strings.Contains(script, "amazon-ssm-agent") {
		t.Fatalf("script must not install the SSM agent — the fleet instance profile grants no ssmmessages permissions")
	}
}

func TestBuildBoxUserDataAptLockAndCurlTimeouts(t *testing.T) {
	p := testBoxUserDataParams()
	script := mustBuild(t, p)

	// apt-get update, apt-get install (base packages), and the nftables
	// install fallback inside the IMDS gate setup — all three wait out the
	// dpkg lock rather than dying on first contention with apt-daily.
	if strings.Count(script, "-o DPkg::Lock::Timeout=120") != 3 {
		t.Fatalf("every apt-get invocation must wait out the dpkg lock, got %d occurrences", strings.Count(script, "-o DPkg::Lock::Timeout=120"))
	}
	if !strings.Contains(script, "--connect-timeout 10") || !strings.Contains(script, "--max-time 60") {
		t.Fatalf("curl fetch must bound both connect and total time so a black-holed edge cannot hang first boot forever")
	}
}

func TestBuildBoxUserDataIMDSConfinementAndCleanup(t *testing.T) {
	p := testBoxUserDataParams()
	script := mustBuild(t, p)

	// The gate is nftables, not iptables: internal/host/adopt_advice.go's
	// nftGateUIDs (read every carlos-adopt.timer pass) only ever parses
	// `nft -n list ruleset`, so an iptables-only gate would report as no
	// gate at all to that advisory. The word "iptables" itself may still
	// appear in an explanatory comment (why nft was chosen instead) — what
	// must be absent is an actual iptables INVOCATION.
	if strings.Contains(script, "iptables -A") || strings.Contains(script, "command -v iptables") {
		t.Fatalf("IMDS gate must be nftables — an iptables-only gate is invisible to internal/host/adopt_advice.go's nftGateUIDs")
	}
	if !strings.Contains(script, "command -v nft") {
		t.Fatalf("script must tolerate a box with no nft rather than failing first boot")
	}
	for _, want := range []string{
		// Mirrors platform-infrastructure/scripts/harden-host.sh's exact
		// rule shape (table carlos_imds, chain out) so the advisory's own
		// parser recognizes it and a later harden-host.sh re-run stays
		// idempotent against this script's gate rather than laying a
		// second, divergent one.
		"nft add table inet carlos_imds",
		"nft add chain inet carlos_imds out",
		"nft add rule inet carlos_imds out ip daddr 169.254.169.254 meta skuid 0 accept",
		`nft add rule inet carlos_imds out ip daddr 169.254.169.254 meta skuid "$cuid" accept`,
		"nft add rule inet carlos_imds out ip daddr 169.254.169.254 drop",
		// Persistence: mirrors harden-host.sh's own mechanism — an
		// nftables.conf include plus the enabled service, since nft's live
		// "add" calls alone are gone at the next reboot.
		"nft list table inet carlos_imds >/etc/nftables-carlos-imds.conf",
		`include "/etc/nftables-carlos-imds.conf"`,
		"systemctl enable nftables",
		"nft IMDS gate not established",
	} {
		if !strings.Contains(script, want) {
			t.Fatalf("script missing IMDS confinement marker %q", want)
		}
	}
	if !strings.Contains(script, "RESIDUAL") {
		t.Fatalf("script must state the residual (root retains IMDS/file access either way)")
	}
	if !strings.Contains(script, "will not survive a reboot") {
		t.Fatalf("script must state what does NOT survive a reboot if enabling nftables.service itself fails")
	}

	// The persisted user-data / script copies (which carried the plaintext
	// token) are shredded, best-effort, across cloud-init's known layouts.
	for _, want := range []string{
		"shred -u /var/lib/cloud/instance/user-data.txt",
		"/var/lib/cloud/instances/*/user-data.txt",
		"/var/lib/cloud/instance/scripts/*",
		"/var/lib/cloud/instances/*/scripts/*",
	} {
		if !strings.Contains(script, want) {
			t.Fatalf("script missing persisted-user-data cleanup marker %q", want)
		}
	}

	// IMDS confinement + cleanup both run AFTER bootstrap, per the review
	// ruling, and BEFORE the service starts.
	bootstrapIdx := strings.Index(script, "/opt/carlos/carlos bootstrap")
	imdsIdx := strings.Index(script, "169.254.169.254")
	shredIdx := strings.Index(script, "shred -u /var/lib/cloud/instance/user-data.txt")
	startIdx := strings.Index(script, "systemctl start carlos-edge")
	if bootstrapIdx == -1 || imdsIdx == -1 || shredIdx == -1 || startIdx == -1 {
		t.Fatalf("missing one of bootstrap/IMDS/shred/start markers")
	}
	if !(bootstrapIdx < imdsIdx && imdsIdx < shredIdx && shredIdx < startIdx) {
		t.Fatalf("expected bootstrap < IMDS confinement < shred cleanup < service start, got %d, %d, %d, %d", bootstrapIdx, imdsIdx, shredIdx, startIdx)
	}
}

func TestBuildBoxUserDataParamRefusals(t *testing.T) {
	base := testBoxUserDataParams()

	cases := []struct {
		name    string
		mutate  func(p *boxUserDataParams)
		wantErr bool
	}{
		{"valid params round-trip", func(p *boxUserDataParams) {}, false},
		{"fleet with newline", func(p *boxUserDataParams) { p.Fleet = "acme\nrm -rf /" }, true},
		{"fleet with uppercase", func(p *boxUserDataParams) { p.Fleet = "Acme" }, true},
		{"fleet with slash", func(p *boxUserDataParams) { p.Fleet = "acme/evil" }, true},
		{"fleet empty", func(p *boxUserDataParams) { p.Fleet = "" }, true},
		{"fleet too long", func(p *boxUserDataParams) { p.Fleet = strings.Repeat("a", 33) }, true},
		{"label with dollar", func(p *boxUserDataParams) { p.Label = "box$(whoami)" }, true},
		{"label with backtick", func(p *boxUserDataParams) { p.Label = "box`id`" }, true},
		{"label with space", func(p *boxUserDataParams) { p.Label = "box 1" }, true},
		{"bucket region with quote", func(p *boxUserDataParams) { p.BucketRegion = "eu-west-1'" }, true},
		{"status region invalid", func(p *boxUserDataParams) { p.StatusRegion = "eu west 1" }, true},
		{"token not hex", func(p *boxUserDataParams) { p.Token = "shhh-supersecret-token" }, true},
		{"token too short", func(p *boxUserDataParams) { p.Token = "abc123" }, true},
		{"token uppercase hex", func(p *boxUserDataParams) { p.Token = strings.ToUpper(testToken) }, true},
		{"bucket with double underscore invalid shape", func(p *boxUserDataParams) { p.Bucket = "Not_A_Bucket" }, true},
		{"bucket empty", func(p *boxUserDataParams) { p.Bucket = "" }, true},
		{"tunnel url not https", func(p *boxUserDataParams) { p.TunnelURL = "http://edge.acme.oncarlos.com" }, true},
		{"tunnel url empty", func(p *boxUserDataParams) { p.TunnelURL = "" }, true},
		{"tunnel url with backtick", func(p *boxUserDataParams) { p.TunnelURL = "https://edge`id`.oncarlos.com" }, true},
		{"tunnel url only slashes", func(p *boxUserDataParams) { p.TunnelURL = "https://" }, true}, // TrimRight strips ALL trailing "/", leaving "https:" — no longer has the https:// prefix
		// Round-2 review: the old denylist (shellDangerous) missed ; & | < >
		// entirely — reproduced as root code execution via a
		// CARLOS_RELEASE_PUBKEY value sourced from host.env. Both remaining
		// free-form params are allowlist regexes now, so every one of these
		// must fail on the character never being in the allowed class, not
		// on being specifically blocked.
		{"tunnel url with semicolon (reviewer repro shape)", func(p *boxUserDataParams) {
			p.TunnelURL = "https://edge.acme.oncarlos.com;touch PWNED"
		}, true},
		{"tunnel url with double ampersand", func(p *boxUserDataParams) {
			p.TunnelURL = "https://edge.acme.oncarlos.com&&touch PWNED"
		}, true},
		{"tunnel url with pipe", func(p *boxUserDataParams) {
			p.TunnelURL = "https://edge.acme.oncarlos.com|touch PWNED"
		}, true},
		{"tunnel url with redirect", func(p *boxUserDataParams) {
			p.TunnelURL = "https://edge.acme.oncarlos.com>/etc/passwd"
		}, true},
		{"release pubkey empty", func(p *boxUserDataParams) { p.ReleasePubKey = "" }, true},
		{"release pubkey with embedded EOF line (newline)", func(p *boxUserDataParams) {
			p.ReleasePubKey = "abc\nEOF\nCARLOS_TUNNEL_TOKEN=stolen"
		}, true},
		{"release pubkey with dollar", func(p *boxUserDataParams) { p.ReleasePubKey = "abc$(evil)" }, true},
		{"release pubkey with semicolon (reviewer repro: abc;touch PWNED)", func(p *boxUserDataParams) {
			p.ReleasePubKey = "abcdefgh12345678;touch PWNED"
		}, true},
		{"release pubkey with double ampersand", func(p *boxUserDataParams) {
			p.ReleasePubKey = "abcdefgh12345678&&touch PWNED"
		}, true},
		{"release pubkey with pipe", func(p *boxUserDataParams) {
			p.ReleasePubKey = "abcdefgh12345678|touch PWNED"
		}, true},
		{"release pubkey with redirect", func(p *boxUserDataParams) {
			p.ReleasePubKey = "abcdefgh12345678>/etc/passwd"
		}, true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := base
			tc.mutate(&p)
			script, err := buildBoxUserData(p)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("buildBoxUserData(%+v): expected an error, got none (script len %d)", p, len(script))
				}
				if script != "" {
					t.Fatalf("buildBoxUserData: expected empty script on error, got %d bytes", len(script))
				}
				return
			}
			if err != nil {
				t.Fatalf("buildBoxUserData(%+v): unexpected error: %v", p, err)
			}
		})
	}
}
