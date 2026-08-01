#!/bin/bash
# 🤖 B4 step 1: copy Kass's irreplaceable SSM parameters into the flagship
# account, byte-verifying each. The peppers are the single point of data
# loss for the whole Kass migration — restoring a registry without the
# original pepper orphans every account, by design, with no recovery path.
# Values never touch disk or the terminal; only OK/MISMATCH is printed.
set -euo pipefail

for p in /kass/prod/pepper /kass/devbox/pepper /kass/prod/smtp-user /kass/prod/smtp-pass; do
  v=$(aws --profile kass ssm get-parameter --name "$p" --with-decryption \
        --query Parameter.Value --output text)
  aws --profile keymail ssm put-parameter --name "/carlos$p" \
    --type SecureString --value "$v" --overwrite >/dev/null
  n=$(aws --profile keymail ssm get-parameter --name "/carlos$p" \
        --with-decryption --query Parameter.Value --output text)
  if [ "$v" = "$n" ]; then
    echo "/carlos$p OK (byte-verified)"
  else
    echo "/carlos$p MISMATCH — STOP, do not proceed with migration" >&2
    exit 1
  fi
done
echo "all secrets copied and verified"
