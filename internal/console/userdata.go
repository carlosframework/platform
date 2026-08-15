package console

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// boxUserDataParams is everything buildBoxUserData needs to mint the
// first-boot script for one platform-provisioned fleet box (Task 8's AWS
// provisioner passes this as EC2 UserData). Token is the plaintext fleet
// channel token minted for this walk — never stored, never logged; it lives
// only in the returned script's host.env heredoc.
type boxUserDataParams struct {
	Fleet, Label, Token  string // token PLAINTEXT — minted this walk, never stored
	TunnelURL            string // e.g. https://<edge tunnel host>
	Bucket, BucketRegion string
	ReleasePubKey        string
	StatusRegion         string // display, e.g. "eu-west-1"
}

// slugRe is the fleet/label/region grammar this script embeds unescaped
// into host.env: lowercase letters, digits, hyphen, 1-32 chars — the same
// shape internal/compute/aws.go already assumes for fleet+label, applied
// here to BucketRegion and StatusRegion too since both are equally short,
// equally structural identifiers.
var slugRe = regexp.MustCompile(`^[a-z0-9-]{1,32}$`)

// tokenHexRe matches mintFleetToken's shape (fleets.go): lowercase hex,
// hex.EncodeToString of 32 random bytes (64 chars) — bounded loosely so a
// token-format change doesn't silently start failing every launch.
var tokenHexRe = regexp.MustCompile(`^[0-9a-f]{32,128}$`)

// shellDangerous reports whether s carries a character that must never
// reach host.env unescaped. host.env is SOURCED as root
// (". /etc/carlos/host.env") right after this script writes it, so a
// quote, `$`, or backtick surviving into a value is a root code-execution
// path, not just a syntax hazard — and a newline is dangerous in a second,
// distinct way: a value containing one could smuggle a bare "EOF" line and
// truncate the heredoc mid-file, corrupting every line the script writes
// after it (a multi-line ReleasePubKey is the realistic way this happens,
// no attacker required).
func shellDangerous(s string) bool {
	return strings.ContainsAny(s, "\n'\"$`")
}

// buildBoxUserData renders the cloud-init user-data for a fleet box as a
// plain bash script (no #cloud-config — same mechanism
// platform-infrastructure/flagship/host-init.sh already uses). This is the
// ENTIRE first boot: unlike host-init.sh, which hands off to an operator who
// stages the binary and host.env by hand later, a fleet box has no
// follow-up — it fetches its own binary through the store door and
// bootstraps itself before this script returns. Every param is validated
// before any byte of script is built (below): a bad value must fail this
// call, never surface at boot as broken bash or root code execution when
// host.env is sourced.
//
// AWS_REGION is the HIBERNATE BUCKET's region, never the box's own: the AWS
// SDK does not follow S3's cross-region PermanentRedirect (the trap pinfra
// commit 896bb12 hit), so a box launched in one region against a bucket
// created in another silently fails every S3 call unless this is set to the
// bucket's region explicitly. CARLOS_HIBERNATE_REGION carries the same
// value under a separate key for the activator's own config
// (internal/activator), a distinct consumer of the same fact.
//
// No CARLOS_DEPLOYMENT_BUCKET: a fleet box has no direct S3 access to
// releases at all, only the store door (below). No
// AWS_SHARED_CREDENTIALS_FILE: the box's EC2 instance profile is its only
// AWS credential, scoped to the hibernate bucket alone — there are no long
// -lived keys on this box.
//
// The plaintext fleet token appears exactly once in the whole script,
// inside the host.env heredoc below; every later use (the curl fetch)
// reads it back out of the file that heredoc wrote, via a sourced shell
// variable, rather than re-embedding the literal.
//
// The script also: writes a one-line breadcrumb to /dev/console and
// /etc/motd on any failure (an ERR trap) or on success, since a managed box
// has no SSM agent and no SSH — `aws ec2 get-console-output` is the only
// zero-box-access channel there is; confines IMDS (169.254.169.254) to root
// and the carlos uid after bootstrap, so no app workload on the box can read
// the instance profile's live credentials; and shreds the on-disk copies of
// this very script that cloud-init persists (they carry the fleet token).
func buildBoxUserData(p boxUserDataParams) (string, error) {
	if !slugRe.MatchString(p.Fleet) {
		return "", fmt.Errorf("fleet %q must match %s", p.Fleet, slugRe)
	}
	if !slugRe.MatchString(p.Label) {
		return "", fmt.Errorf("label %q must match %s", p.Label, slugRe)
	}
	if !slugRe.MatchString(p.BucketRegion) {
		return "", fmt.Errorf("bucket region %q must match %s", p.BucketRegion, slugRe)
	}
	if !slugRe.MatchString(p.StatusRegion) {
		return "", fmt.Errorf("status region %q must match %s", p.StatusRegion, slugRe)
	}
	if !tokenHexRe.MatchString(p.Token) {
		return "", errors.New("token must be lowercase hex, 32-128 characters")
	}
	if !bucketNameRe.MatchString(p.Bucket) {
		return "", fmt.Errorf("bucket %q is not a valid S3 bucket name", p.Bucket)
	}
	// Trailing slash: the store door dispatches on a literal "/store/"
	// prefix match, so "<url>//store/..." (a trailing slash on the tunnel
	// URL plus the leading slash below) 404s forever.
	tunnelURL := strings.TrimRight(p.TunnelURL, "/")
	if tunnelURL == "" || !strings.HasPrefix(tunnelURL, "https://") || shellDangerous(tunnelURL) {
		return "", fmt.Errorf("tunnel URL %q must be a non-empty https:// URL with no shell metacharacters", p.TunnelURL)
	}
	if p.ReleasePubKey == "" || shellDangerous(p.ReleasePubKey) {
		return "", errors.New("release pubkey must be non-empty and contain no shell metacharacters")
	}

	return fmt.Sprintf(`#!/bin/bash -eu
set -o pipefail

# First boot for a carlos fleet box (trust-placement plan). Transliterated
# from platform-infrastructure/flagship/host-init.sh's user/dirs/tmpfiles
# shape, then extended: this box has no operator follow-up, so first boot
# also fetches its own binary through the store door and bootstraps itself.

# The only diagnostic channel a managed box has: no SSM agent (the fleet
# instance profile grants no ssmmessages permissions — it could never
# connect even if installed) and no SSH. Every failure path below, plus the
# ERR trap, and success both breadcrumb here — readable with zero box access
# via `+"`aws ec2 get-console-output`"+`.
breadcrumb() {
  echo "$*" >/dev/console 2>/dev/null || true
  echo "$*" >>/etc/motd 2>/dev/null || true
}
trap 'breadcrumb "carlos managed box — first boot FAILED at line $LINENO (exit $?)"' ERR

# The service user and the three directories every carlos host has. Only
# /data needs carlos ownership here — root units exec /opt/carlos/carlos
# directly, never as the carlos user. carlos bootstrap (below) re-chmods
# /data to 0750 (authoritative) and rewrites /etc/tmpfiles.d/carlos.conf
# outright, so the 0711/tmpfiles staging in this block is transient,
# existing only until bootstrap runs moments later.
useradd --system --home /opt/carlos --shell /usr/sbin/nologin carlos || true
mkdir -p /data /opt/carlos/versions /opt/carlos/live /etc/carlos
chown -R carlos:carlos /data
# 711: tenant service users need traversal into their own /data/<app>
# subdirs; contents stay private per-owner.
chmod 0711 /data

# /run/carlos is tmpfs-backed; recreate on every boot.
cat >/etc/tmpfiles.d/carlos.conf <<'EOF'
d /run/carlos 0755 carlos carlos -
EOF
systemd-tmpfiles --create /etc/tmpfiles.d/carlos.conf

# Keep the OS patched; everything else ships through carlos channels. Lock
# timeout: cloud-init can race apt's own daily unattended-upgrade run for
# the dpkg lock on first boot; without it, -e kills the whole script on the
# first contention instead of waiting it out.
export DEBIAN_FRONTEND=noninteractive
apt-get -o DPkg::Lock::Timeout=120 update -q
apt-get -o DPkg::Lock::Timeout=120 install -qy unattended-upgrades curl
systemctl enable --now unattended-upgrades

# Host-wide config — see buildBoxUserData's doc comment for AWS_REGION vs
# CARLOS_HIBERNATE_REGION and the two omitted keys. CARLOS_TRUST_TIER=0 is
# the MOST trusted tier: 0 outranks the unconfigured default of 2 — the
# inverse of what "bigger number, more trust" reads like at a glance.
cat >/etc/carlos/host.env <<'EOF'
AWS_REGION=%s
CARLOS_DATA_DIR=/data
CARLOS_HIBERNATE_BUCKET=%s
CARLOS_HIBERNATE_REGION=%s
CARLOS_FLEET=%s
CARLOS_FLEET_BOX=%s
CARLOS_REGION=fleet/%s
CARLOS_RELEASE_PUBKEY=%s
CARLOS_TUNNEL_URL=%s
CARLOS_TUNNEL_NAME=%s/%s
CARLOS_TUNNEL_TOKEN=%s
CARLOS_TRUST_TIER=0
CARLOS_STATUS_PREFIX=fleets/%s/
STATUS_BOX_REGION=%s
EOF
chown carlos:carlos /etc/carlos/host.env
# 0600 is hygiene, not a bootstrap precondition — the file holds a bearer
# token, and CARLOS_TUNNEL_TOKEN in it is the only secret this box carries.
chmod 0600 /etc/carlos/host.env

# Load the file just written rather than re-embedding any of it below: the
# fleet token must appear nowhere in this script except the heredoc above.
set -a
. /etc/carlos/host.env
set +a

# Fetch this box's own binary through the store door (F7 sanctioned path,
# internal/edge/storedoor.go:99-115) — the only route a fleet box has to a
# release binary. Retry: the edge may not have reloaded this channel's auth
# in the first seconds after the token was minted. Timeouts: a black-holed
# edge must not hang first boot forever.
attempt=1
while true; do
  if curl -fsS --connect-timeout 10 --max-time 60 \
      -H "Carlos-Tunnel-Name: $CARLOS_TUNNEL_NAME" \
      -H "Authorization: Bearer $CARLOS_TUNNEL_TOKEN" \
      -o /opt/carlos/carlos.fetched \
      "$CARLOS_TUNNEL_URL/store/o/bootstrap/carlos"; then
    break
  fi
  if [ "$attempt" -ge 5 ]; then
    breadcrumb "carlos managed box — first boot FAILED: could not fetch the bootstrap binary after 5 attempts"
    exit 1
  fi
  attempt=$((attempt + 1))
  sleep 10
done

install -m 0755 /opt/carlos/carlos.fetched /opt/carlos/carlos
rm -f /opt/carlos/carlos.fetched
# Plain bootstrap: a managed box authenticates via its EC2 instance profile.
# The off-cloud flag (bootstrap.go:116) is for boxes with none, and it gates
# on a staged 0600 /etc/carlos/credentials file this box never stages.
/opt/carlos/carlos bootstrap

# Confine IMDS (169.254.169.254) to root and the carlos service user: any
# local uid can otherwise read the instance profile's live AWS credentials
# straight off the metadata service. Managed boxes only, and best-effort —
# an iptables failure or absence must not fail first boot, so it
# breadcrumbs instead of dying. RESIDUAL: root retains access either way;
# this defends app workloads, not root.
if command -v iptables >/dev/null 2>&1; then
  iptables -A OUTPUT -d 169.254.169.254 -m owner --uid-owner root -j ACCEPT || breadcrumb "carlos: IMDS confinement root ACCEPT rule failed"
  iptables -A OUTPUT -d 169.254.169.254 -m owner --uid-owner carlos -j ACCEPT || breadcrumb "carlos: IMDS confinement carlos ACCEPT rule failed"
  iptables -A OUTPUT -d 169.254.169.254 -j DROP || breadcrumb "carlos: IMDS confinement DROP rule failed"
else
  breadcrumb "carlos: iptables not present — IMDS not confined to root/carlos uids"
fi

# cloud-init persists this whole script — including the fleet token above —
# world-readable at these paths. The IMDS rule above closes the live
# re-fetch path; this removes the on-disk copies. Same residual as above:
# root can always read them before this line runs.
shred -u /var/lib/cloud/instance/user-data.txt 2>/dev/null || rm -f /var/lib/cloud/instance/user-data.txt 2>/dev/null || true
for f in /var/lib/cloud/instances/*/user-data.txt; do
  [ -e "$f" ] || continue
  shred -u "$f" 2>/dev/null || rm -f "$f" 2>/dev/null || true
done

systemctl start carlos-edge
breadcrumb "carlos managed box — first boot ok $CARLOS_FLEET/$CARLOS_FLEET_BOX"
`,
		p.BucketRegion,
		p.Bucket,
		p.BucketRegion,
		p.Fleet,
		p.Label,
		p.Fleet,
		p.ReleasePubKey,
		tunnelURL,
		p.Fleet, p.Label,
		p.Token,
		p.Fleet,
		p.StatusRegion,
	), nil
}
