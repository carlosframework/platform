#!/bin/bash
# 🤖 First-boot init for svc/pdf: Gotenberg (pinned image) in Docker,
# loopback-only, fronted by Caddy. Stateless by construction — this box
# has no bucket access, no database, and nothing worth backing up.
set -euo pipefail

export DEBIAN_FRONTEND=noninteractive
apt-get update -q
apt-get install -qy docker.io curl unattended-upgrades
systemctl enable --now unattended-upgrades docker

# Admin access is SSM Session Manager only.
curl -fsSL -o /tmp/amazon-ssm-agent.deb \
  "https://s3.eu-west-1.amazonaws.com/amazon-ssm-eu-west-1/latest/debian_arm64/amazon-ssm-agent.deb"
dpkg -i /tmp/amazon-ssm-agent.deb
systemctl enable --now amazon-ssm-agent

# Gotenberg, pinned, loopback only — Caddy is the only way in.
docker run -d --name gotenberg --restart=always -p 127.0.0.1:3000:3000 \
  gotenberg/gotenberg:8.21.1

# Caddy terminates TLS on the instance's internal DNS name with a
# self-signed cert (fleet-internal traffic; the caller pins basic-auth,
# not the cert). Basic-auth credentials arrive via SSM at first use —
# the operator sets /etc/caddy/pdf.env through a session.
apt-get install -qy caddy
cat >/etc/caddy/Caddyfile <<'EOF'
{
	auto_https disable_redirects
}
:443 {
	tls internal
	basic_auth {
		import /etc/caddy/pdf-basicauth
	}
	reverse_proxy 127.0.0.1:3000
}
EOF
# Placeholder until the operator writes the real bcrypt line via SSM:
# format: "<user> <bcrypt-hash>"
touch /etc/caddy/pdf-basicauth
systemctl restart caddy

echo "svc/pdf ready — set /etc/caddy/pdf-basicauth via SSM" >/etc/motd
