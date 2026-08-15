package console

// buildBoxUserData (userdata.go) is the entire first boot for a
// platform-provisioned fleet box: no operator ever follows up on it, so
// these assertions pin the exact shape a cold box depends on — ordering,
// the fleet contract's exact env-key set (no more, no less), plain
// `carlos bootstrap` (never -offcloud: a managed box authenticates via its
// EC2 instance profile, -offcloud is for boxes without one), and that the
// plaintext fleet token never leaves the host.env heredoc.

import (
	"strings"
	"testing"
)

func testBoxUserDataParams() boxUserDataParams {
	return boxUserDataParams{
		Fleet:         "acme",
		Label:         "box1",
		Token:         "shhh-supersecret-token",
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

func TestBuildBoxUserDataOrderAndShape(t *testing.T) {
	p := testBoxUserDataParams()
	script := buildBoxUserData(p)

	if !strings.HasPrefix(script, "#!/bin/bash -eu\n") {
		t.Fatalf("script must start with a plain bash shebang (-eu), got prefix %q", script[:min(40, len(script))])
	}

	// The host-init shape (pinfra flagship/host-init.sh, transliterated):
	// carlos user, the three dirs, /data 0711, the tmpfiles line — in order.
	hostInitMarkers := []string{
		"useradd --system --home /opt/carlos --shell /usr/sbin/nologin carlos",
		"mkdir -p /data /opt/carlos/versions /opt/carlos/live /etc/carlos",
		"chmod 0711 /data",
		"d /run/carlos 0755 carlos carlos -",
		"systemd-tmpfiles --create",
	}

	// The host.env heredoc opener, the curl fetch, install, bootstrap,
	// and the final service start — in order, after the host-init shape.
	afterMarkers := []string{
		"cat >/etc/carlos/host.env <<'EOF'",
		"chmod 0600 /etc/carlos/host.env",
		"curl -fsS",
		"Carlos-Tunnel-Name: $CARLOS_TUNNEL_NAME",
		"Authorization: Bearer $CARLOS_TUNNEL_TOKEN",
		"$CARLOS_TUNNEL_URL/store/o/bootstrap/carlos",
		"install -m 0755",
		"/opt/carlos/carlos bootstrap",
		"systemctl start carlos-edge",
	}

	all := append(append([]string{}, hostInitMarkers...), afterMarkers...)
	last := -1
	for _, m := range all {
		idx := strings.Index(script, m)
		if idx == -1 {
			t.Fatalf("script missing expected marker %q", m)
		}
		if idx <= last {
			t.Fatalf("marker %q out of order (at %d, previous at %d)", m, idx, last)
		}
		last = idx
	}

	// Retry loop: 5 attempts, 10s sleep.
	if !strings.Contains(script, "sleep 10") {
		t.Fatalf("script missing 10s retry sleep")
	}
	if strings.Count(script, "curl -fsS") != 1 {
		t.Fatalf("expected exactly one curl invocation (inside the retry loop), got %d", strings.Count(script, "curl -fsS"))
	}

	// chmod 0600 (hygiene: the file holds a bearer token) precedes bootstrap,
	// which runs PLAIN — never -offcloud. A managed box has a real EC2
	// instance profile (Task 8's provisioner); -offcloud (bootstrap.go:116)
	// is for boxes that have none, and gates on a staged 0600
	// /etc/carlos/credentials file this box never stages.
	chmodIdx := strings.Index(script, "chmod 0600 /etc/carlos/host.env")
	bootstrapIdx := strings.Index(script, "/opt/carlos/carlos bootstrap")
	if chmodIdx == -1 || bootstrapIdx == -1 || chmodIdx >= bootstrapIdx {
		t.Fatalf("chmod 0600 /etc/carlos/host.env (%d) must precede bootstrap (%d)", chmodIdx, bootstrapIdx)
	}
	if strings.Contains(script, "-offcloud") {
		t.Fatalf("script must not pass -offcloud: a managed box authenticates via its EC2 instance profile, not a staged credentials file")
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
	script := buildBoxUserData(p)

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

func TestBuildBoxUserDataTokenOnlyInHeredoc(t *testing.T) {
	p := testBoxUserDataParams()
	script := buildBoxUserData(p)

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
