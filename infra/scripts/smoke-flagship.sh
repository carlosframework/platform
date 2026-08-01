#!/bin/bash
# 🤖 B2 smoke: on the flagship box, add a static route for the shipped
# smokesite and verify the edge serves it end to end (bucket -> channel
# pointer -> verified tar -> edge). Uses sslip.io so the hostname resolves
# to the box for real ACME issuance.
# Usage: smoke-flagship.sh <aws-profile> <instance-id> <eip>
set -euo pipefail
profile=$1; instance=$2; eip=$3
host="smoke.${eip}.sslip.io"
d=$(mktemp -d)

cat > "$d/smoke.sh" <<EOF
set -e
export \$(grep -v '^#' /etc/carlos/host.env | xargs)
/opt/carlos/carlos add -app smokesite -kind static -channel canary/smoke $host
sleep 4
curl -s --max-time 20 https://$host/ | head -2
curl -s -o /dev/null -w 'docs: %{http_code}\n' https://$host/docs/
curl -s -o /dev/null -w 'missing: %{http_code}\n' https://$host/nope
EOF

jq -n --rawfile s "$d/smoke.sh" '{commands: ($s | split("\n"))}' > "$d/params.json"
cmdid=$(aws --profile "$profile" ssm send-command --instance-ids "$instance" \
  --document-name AWS-RunShellScript --parameters "file://$d/params.json" \
  --query Command.CommandId --output text)
for i in $(seq 1 24); do
  sleep 5
  status=$(aws --profile "$profile" ssm get-command-invocation --command-id "$cmdid" \
    --instance-id "$instance" --query Status --output text 2>/dev/null || echo Pending)
  [ "$status" = "Success" ] || [ "$status" = "Failed" ] && break
done
echo "status: $status"
aws --profile "$profile" ssm get-command-invocation --command-id "$cmdid" \
  --instance-id "$instance" --query '[StandardOutputContent,StandardErrorContent]' --output text | tail -12
[ "$status" = "Success" ]
