#!/bin/bash
# 🤖 Generate each deployment's Ed25519 release keypair: seed to SSM
# (SecureString, never printed), pubkey to a local file for host.env.
# Run once per deployment; -overwrite is intentional only on first setup.
# Usage: provision-keys.sh <aws-profile> <pubkey-out-file>
set -euo pipefail
profile=$1; out=$2
carlos=${CARLOS_BIN:-./carlos}
kout=$("$carlos" release-keygen 2>/dev/null)
seed=$(echo "$kout" | grep '^CARLOS_RELEASE_KEY='   | cut -d= -f2-)
pub=$(echo "$kout"  | grep '^CARLOS_RELEASE_PUBKEY=' | cut -d= -f2-)
aws --profile "$profile" ssm put-parameter --name /carlos/release-key \
  --type SecureString --value "$seed" --overwrite >/dev/null
echo "$pub" > "$out"
echo "seed stored in SSM /carlos/release-key ($profile); pubkey in $out"
