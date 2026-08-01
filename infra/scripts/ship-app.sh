#!/bin/bash
# 🤖 Ship and promote a release to a deployment. The signing key is read
# from SSM inside this script and exported only to the promote call —
# it never appears in a terminal or transcript.
# Usage: ship-app.sh <aws-profile> <deployment-bucket> <app> <version> <channel> <kind> <file-or-dir>
set -euo pipefail
profile=$1; bucket=$2; app=$3; ver=$4; channel=$5; kind=$6; artifact=$7
carlos=${CARLOS_BIN:-./carlos}
export AWS_PROFILE=$profile AWS_REGION=eu-west-1 CARLOS_DEPLOYMENT_BUCKET=$bucket
"$carlos" ship -app "$app" -kind "$kind" -version "$ver" "$artifact"
CARLOS_RELEASE_KEY=$(aws ssm get-parameter --name /carlos/release-key \
  --with-decryption --query Parameter.Value --output text) \
  "$carlos" promote -app "$app" "$ver" "$channel"
