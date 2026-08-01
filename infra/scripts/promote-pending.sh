#!/bin/bash
# 🤖 Promote the two shipped-but-unpromoted releases (signing keys come
# from each account's SSM; never printed). Run when ready:
#   kass aedcae3   -> stable                    (flagship)
#   titogo ff61d3b -> canary/platform-adoption  (tito)
set -euo pipefail
carlos=${CARLOS_BIN:-./carlos}

AWS_PROFILE=keymail AWS_REGION=eu-west-1 \
CARLOS_DEPLOYMENT_BUCKET=carlos-flagship-271376211898 \
CARLOS_RELEASE_KEY=$(aws --profile keymail ssm get-parameter --name /carlos/release-key --with-decryption --query Parameter.Value --output text) \
  "$carlos" promote -app kass aedcae3 stable

AWS_PROFILE=titogo AWS_REGION=eu-west-1 \
CARLOS_DEPLOYMENT_BUCKET=carlos-tito-platform-665106592142 \
CARLOS_RELEASE_KEY=$(aws --profile titogo ssm get-parameter --name /carlos/release-key --with-decryption --query Parameter.Value --output text) \
  "$carlos" promote -app titogo ff61d3b canary/platform-adoption
