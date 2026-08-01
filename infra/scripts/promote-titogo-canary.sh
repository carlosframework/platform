#!/bin/bash
# 🤖 Promote titogo ff61d3b-r2 (target-keyed re-ship) to its adoption
# canary channel on the Tito deployment. Key from SSM, never printed.
set -euo pipefail
carlos=${CARLOS_BIN:-./carlos}
AWS_PROFILE=titogo AWS_REGION=eu-west-1 \
CARLOS_DEPLOYMENT_BUCKET=carlos-tito-platform-665106592142 \
CARLOS_RELEASE_KEY=$(aws --profile titogo ssm get-parameter --name /carlos/release-key --with-decryption --query Parameter.Value --output text) \
  "$carlos" promote -app titogo ff61d3b-r2 canary/platform-adoption
