#!/bin/bash
# 🤖 Promote the platform marketing site draft to canary/site (zero bake
# hold — it's a draft for Paul's review, served at the real hostname
# because review happens on something deployed, never localhost).
set -euo pipefail
carlos=${CARLOS_BIN:-./carlos}
AWS_PROFILE=keymail AWS_REGION=eu-west-1 \
CARLOS_DEPLOYMENT_BUCKET=carlos-flagship-271376211898 \
CARLOS_RELEASE_KEY=$(aws --profile keymail ssm get-parameter --name /carlos/release-key --with-decryption --query Parameter.Value --output text) \
  "$carlos" promote -app platform-site site1 canary/site
