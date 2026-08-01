#!/bin/bash
# 🤖 B5: Kass migration rehearsal on the flagship box — no production
# impact (old prod keeps serving; this runs a restored COPY on a
# rehearsal hostname). Prereqs: promote-pending.sh ran (kass on stable);
# restored data at /tmp/claude-1001/kass-data (or re-run the restore).
# Usage: rehearse-kass.sh
set -euo pipefail
EIP=99.81.104.219
INSTANCE=i-0da792cabf8951fda
HOST="kass.${EIP}.sslip.io"
D=${KASS_DATA_DIR:-/tmp/claude-1001/kass-data}

# 1. Stage the restored data where the box's role can read it.
AWS_PROFILE=keymail aws s3 sync "$D/" \
  s3://carlos-data-ie-271376211898/kass-restore/ --no-progress

# 2. On the box: data, env (pepper from SSM), unit, adopt, route, start.
d=$(mktemp -d)
cat > "$d/rehearse.sh" <<EOF
set -e
useradd --system --home /data/kass --shell /usr/sbin/nologin kass || true
mkdir -p /data/kass
aws s3 sync s3://carlos-data-ie-271376211898/kass-restore/ /data/kass/ --no-progress
pepper=\$(aws ssm get-parameter --name /carlos/kass/prod/pepper --with-decryption --query Parameter.Value --output text --region eu-west-1)
cat > /data/kass.env <<ENV
KASS_ADDR=127.0.0.1:8080
KASS_DATA=/data/kass
KASS_ORIGIN=https://$HOST
KASS_RPID=$HOST
KASS_PEPPER=\$pepper
ENV
# No SMTP in the rehearsal: sign-in links log to the journal instead of
# sending — validates the flow without emailing real people from a copy.
chmod 600 /data/kass.env; chown -R kass:kass /data/kass /data/kass.env
cat > /etc/systemd/system/kass.service <<'UNIT'
[Unit]
Description=Kass (CARLOS flagship tenant)
After=network-online.target
[Service]
User=kass
EnvironmentFile=/data/kass.env
ExecStart=/opt/carlos/live/$HOST serve
Restart=always
NoNewPrivileges=yes
ProtectSystem=strict
ReadWritePaths=/data
PrivateTmp=yes
[Install]
WantedBy=multi-user.target
UNIT
# Order matters: the route must exist BEFORE adopt, or the pass has
# nothing to stage (learned live 2026-08-01). /data needs traversal for
# the kass user. The live link is per-host by design.
chmod 711 /data
export \$(grep -v '^#' /etc/carlos/host.env | xargs)
/opt/carlos/carlos add -app kass -kind instance -addr 127.0.0.1:8080 -channel stable $HOST
/opt/carlos/carlos adopt
systemctl daemon-reload && systemctl restart kass
sleep 4
systemctl is-active kass
curl -s -o /dev/null -w 'api/library: %{http_code}\n' --max-time 20 https://$HOST/api/library
EOF
jq -n --rawfile s "$d/rehearse.sh" '{commands: ($s | split("\n"))}' > "$d/params.json"
cmdid=$(aws --profile keymail ssm send-command --instance-ids "$INSTANCE" \
  --document-name AWS-RunShellScript --parameters "file://$d/params.json" \
  --query Command.CommandId --output text)
for i in $(seq 1 36); do sleep 5
  s=$(aws --profile keymail ssm get-command-invocation --command-id "$cmdid" --instance-id "$INSTANCE" --query Status --output text 2>/dev/null || echo Pending)
  [ "$s" = Success ] || [ "$s" = Failed ] && break; done
echo "status: $s"
aws --profile keymail ssm get-command-invocation --command-id "$cmdid" --instance-id "$INSTANCE" \
  --query '[StandardOutputContent,StandardErrorContent]' --output text | tail -10
[ "$s" = Success ]
