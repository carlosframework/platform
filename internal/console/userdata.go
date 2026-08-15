package console

import "fmt"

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

// buildBoxUserData renders the cloud-init user-data for a fleet box as a
// plain bash script (no #cloud-config — same mechanism
// platform-infrastructure/flagship/host-init.sh already uses). This is the
// ENTIRE first boot: unlike host-init.sh, which hands off to an operator who
// stages the binary and host.env by hand later, a fleet box has no
// follow-up — it fetches its own binary through the store door and
// bootstraps itself before this script returns.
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
func buildBoxUserData(p boxUserDataParams) string {
	return fmt.Sprintf(`#!/bin/bash -eu
# First boot for a carlos fleet box (trust-placement plan). Transliterated
# from platform-infrastructure/flagship/host-init.sh's user/dirs/tmpfiles
# shape, then extended: this box has no operator follow-up, so first boot
# also fetches its own binary through the store door and bootstraps itself.

# The service user and the three directories every carlos host has.
useradd --system --home /opt/carlos --shell /usr/sbin/nologin carlos || true
mkdir -p /data /opt/carlos/versions /opt/carlos/live /etc/carlos
chown -R carlos:carlos /data /opt/carlos
# 711: tenant service users need traversal into their own /data/<app>
# subdirs; contents stay private per-owner.
chmod 0711 /data

# /run/carlos is tmpfs-backed; recreate on every boot.
cat >/etc/tmpfiles.d/carlos.conf <<'EOF'
d /run/carlos 0755 carlos carlos -
EOF
systemd-tmpfiles --create /etc/tmpfiles.d/carlos.conf

# Keep the OS patched; everything else ships through carlos channels.
export DEBIAN_FRONTEND=noninteractive
apt-get update -q
apt-get install -qy unattended-upgrades curl
systemctl enable --now unattended-upgrades

# Host-wide config — see buildBoxUserData's doc comment for AWS_REGION vs
# CARLOS_HIBERNATE_REGION and the two omitted keys.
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
# in the first seconds after the token was minted.
attempt=1
while true; do
  if curl -fsS \
      -H "Carlos-Tunnel-Name: $CARLOS_TUNNEL_NAME" \
      -H "Authorization: Bearer $CARLOS_TUNNEL_TOKEN" \
      -o /opt/carlos/carlos.fetched \
      "$CARLOS_TUNNEL_URL/store/o/bootstrap/carlos"; then
    break
  fi
  if [ "$attempt" -ge 5 ]; then
    echo "carlos: failed to fetch the bootstrap binary after 5 attempts" >&2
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
systemctl start carlos-edge
`,
		p.BucketRegion,
		p.Bucket,
		p.BucketRegion,
		p.Fleet,
		p.Label,
		p.Fleet,
		p.ReleasePubKey,
		p.TunnelURL,
		p.Fleet, p.Label,
		p.Token,
		p.Fleet,
		p.StatusRegion,
	)
}
