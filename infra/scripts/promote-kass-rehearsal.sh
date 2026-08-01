#!/bin/bash
# 🤖 Promote kass aedcae3 to canary/rehearsal (zero bake hold) so the B5
# rehearsal can adopt immediately; the stable promotion stays baking until
# 2026-08-05 for the real cutover, exactly as designed.
set -euo pipefail
carlos=${CARLOS_BIN:-./carlos}
AWS_PROFILE=keymail AWS_REGION=eu-west-1 \
CARLOS_DEPLOYMENT_BUCKET=carlos-flagship-271376211898 \
CARLOS_RELEASE_KEY=$(aws --profile keymail ssm get-parameter --name /carlos/release-key --with-decryption --query Parameter.Value --output text) \
  "$carlos" promote -app kass aedcae3-r2 canary/rehearsal
