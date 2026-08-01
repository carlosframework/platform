#!/bin/bash
# 🤖 First-boot init for a carlos flagship host (Debian arm64). Deliberately
# minimal: the carlos binary arrives via bootstrap after the box is up —
# this script only prepares the ground the binary expects.
set -euo pipefail

# The service user and the three directories every carlos host has.
useradd --system --home /opt/carlos --shell /usr/sbin/nologin carlos || true
mkdir -p /data /opt/carlos/versions /opt/carlos/live /etc/carlos
chown -R carlos:carlos /data /opt/carlos
# 711: tenant service users (kass, ...) need traversal into their own
# /data/<app> subdirs; contents stay private per-owner.
chmod 0711 /data

# /run/carlos is tmpfs-backed; recreate on every boot.
cat >/etc/tmpfiles.d/carlos.conf <<'EOF'
d /run/carlos 0755 carlos carlos -
EOF
systemd-tmpfiles --create /etc/tmpfiles.d/carlos.conf

# Keep the OS patched; everything else ships through carlos channels.
export DEBIAN_FRONTEND=noninteractive
apt-get update -q
apt-get install -qy unattended-upgrades curl awscli
systemctl enable --now unattended-upgrades

# Admin access is SSM Session Manager only — no SSH ingress exists.
curl -fsSL -o /tmp/amazon-ssm-agent.deb \
  "https://s3.eu-west-1.amazonaws.com/amazon-ssm-eu-west-1/latest/debian_arm64/amazon-ssm-agent.deb"
dpkg -i /tmp/amazon-ssm-agent.deb
systemctl enable --now amazon-ssm-agent

echo "carlos host ready — awaiting bootstrap" >/etc/motd
