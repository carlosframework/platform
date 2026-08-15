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

// tunnelURLRe and releasePubKeyRe are the last two params that used to be
// checked by a denylist of "dangerous" characters (shellDangerous) — round-2
// review (reproduced: `CARLOS_RELEASE_PUBKEY=abc;touch PWNED` sourced from
// host.env as root) showed the denylist missed `;`, `&`, `|`, `<`, `>`.
// EVERY param this file validates is now an allowlist match, no exceptions:
// a denylist only ever proves what its author thought to list.
var (
	tunnelURLRe     = regexp.MustCompile(`^https://[a-z0-9.-]+(:[0-9]+)?$`)
	releasePubKeyRe = regexp.MustCompile(`^[A-Za-z0-9+/=]{16,512}$`)
)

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
// and the carlos uid after bootstrap via an NFTABLES rule (not iptables:
// internal/host/adopt_advice.go's nftGateUIDs — run every carlos-adopt.timer
// pass — only ever reads `nft -n list ruleset`, so an iptables-only gate
// reports to that advisory as no gate at all), mirroring
// platform-infrastructure/scripts/harden-host.sh's exact rule shape (table
// carlos_imds, chain out) so the two stay idempotent against each other; and
// shreds the on-disk copies of this very script that cloud-init persists
// (they carry the fleet token).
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
	// URL plus the leading slash below) 404s forever. Trim BEFORE the
	// allowlist match, not after — a trailing "/" must never sneak past by
	// matching first and trimming a script-visible value second.
	tunnelURL := strings.TrimRight(p.TunnelURL, "/")
	if !tunnelURLRe.MatchString(tunnelURL) {
		return "", fmt.Errorf("tunnel URL %q must match %s (after trimming any trailing slash)", p.TunnelURL, tunnelURLRe)
	}
	if !releasePubKeyRe.MatchString(p.ReleasePubKey) {
		return "", fmt.Errorf("release pubkey must match %s", releasePubKeyRe)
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
# straight off the metadata service. nftables, not iptables: this is the
# gate internal/host/adopt_advice.go's nftGateUIDs reads every adopt pass,
# and the exact table/chain/rule shape platform-infrastructure's
# scripts/harden-host.sh already writes on hardened shared-pool boxes — same
# shape here so the two never fight over the ruleset. Managed boxes only,
# and best-effort: nft absent, an install failure, or any rule failing must
# not fail first boot, so it breadcrumbs instead of dying.
setup_imds_nft_gate() {
  command -v nft >/dev/null 2>&1 || apt-get -o DPkg::Lock::Timeout=120 install -qy nftables >/dev/null 2>&1 || return 1
  cuid=$(id -u carlos) || return 1
  nft add table inet carlos_imds 2>/dev/null || true
  nft flush table inet carlos_imds || return 1
  nft add chain inet carlos_imds out "{ type filter hook output priority 0 ; policy accept ; }" || return 1
  nft add rule inet carlos_imds out ip daddr 169.254.169.254 meta skuid 0 accept || return 1
  nft add rule inet carlos_imds out ip daddr 169.254.169.254 meta skuid "$cuid" accept || return 1
  nft add rule inet carlos_imds out ip daddr 169.254.169.254 drop || return 1
  # Persistence: mirror harden-host.sh's own mechanism exactly — nftables
  # has no ruleset-reload-on-boot without it. An include file (so a later
  # harden-host.sh re-run's own write to the same path stays the single
  # source) plus the enabled service is what makes the gate REBOOT
  # -PERSISTENT; nft's live "add" calls above only ever affect the running
  # kernel ruleset, gone at the next boot on their own.
  nft list table inet carlos_imds >/etc/nftables-carlos-imds.conf || return 1
  grep -q nftables-carlos-imds /etc/nftables.conf 2>/dev/null || echo 'include "/etc/nftables-carlos-imds.conf"' >>/etc/nftables.conf
  systemctl enable nftables >/dev/null 2>&1 || breadcrumb "carlos: nftables.service enable failed — IMDS gate is live THIS BOOT ONLY, will not survive a reboot"
  return 0
}
# RESIDUAL, both branches: root always keeps IMDS access (this gate defends
# app workloads, not root), and cloud-init's on-disk copies below are
# world-readable until the shred/rm lines run, whether or not the gate
# above ever takes effect.
if ! setup_imds_nft_gate; then
  breadcrumb "carlos: nft IMDS gate not established — IMDS not confined to root/carlos uids"
fi

# cloud-init persists this whole script — including the fleet token above —
# world-readable at multiple paths that vary by cloud-init version/config:
# the raw user-data blob, and on some layouts a copy of just the shell
# portion under scripts/. The IMDS gate above closes the live re-fetch
# path; this best-effort removes every on-disk copy this script knows
# about — not a guaranteed-exhaustive list, since cloud-init's layout is
# not a stable contract. Same residual as above either way.
shred -u /var/lib/cloud/instance/user-data.txt 2>/dev/null || rm -f /var/lib/cloud/instance/user-data.txt 2>/dev/null || true
for f in /var/lib/cloud/instances/*/user-data.txt /var/lib/cloud/instance/scripts/* /var/lib/cloud/instances/*/scripts/*; do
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
