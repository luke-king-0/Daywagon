#!/bin/sh
# Writes a one-time admin enrol token for the given stage and prints the enrol link once, on the operator's terminal.
# Only the token's SHA-256 is stored (pk=ADMINENROL#<hash>, sk=ENROL, recordType adminEnrolToken, ttl 1 hour); the raw token appears only in the
# link line. The same link is then printed as a QR code (api/cmd/qr, which reads it from stdin so it never appears in
# the process list) for the phone to scan. Nothing is logged by the API and the token is never written to a file.
# Works for any stage whose stack is ReadyBorrow-<stage>. Usage: infra/admin-invite.sh dev
set -eu
stage="${1:-}"
if [ -z "$stage" ]; then
  echo "admin-invite: usage: admin-invite.sh <stage> (for example dev or prod)" >&2
  exit 1
fi
stack="ReadyBorrow-$stage"
site=$(sh "$(dirname "$0")/site-origin.sh" "$stack")
if [ -z "$site" ]; then
  echo "admin-invite: stack $stack not found or has no SiteUrl output. Check the stage name, or deploy it first (make deploy-dev for dev)." >&2
  exit 1
fi
table=$(aws cloudformation describe-stack-resources --stack-name "$stack" \
  --query 'StackResources[?ResourceType==`AWS::DynamoDB::Table`].PhysicalResourceId' --output text) || table=""
if [ -z "$table" ] || [ "$table" = "None" ]; then
  echo "admin-invite: stack $stack has no DynamoDB table (is it fully deployed?)" >&2
  exit 1
fi
token=$(openssl rand -hex 32)
hash=$(printf '%s' "$token" | openssl dgst -sha256 -hex | sed 's/^.*= *//')
expires=$(($(date +%s) + 3600))
aws dynamodb put-item --table-name "$table" --item \
  "{\"pk\":{\"S\":\"ADMINENROL#$hash\"},\"sk\":{\"S\":\"ENROL\"},\"recordType\":{\"S\":\"adminEnrolToken\"},\"ttl\":{\"N\":\"$expires\"}}" >/dev/null
echo "admin-invite: valid for 1 hour, single use. Open on the phone:" >&2
link="$site/#/admin/enrol?token=$token"
printf '%s\n' "$link"
# The QR is a convenience: the link is already printed, so a missing Go toolchain only skips it.
echo "admin-invite: or scan this QR code with the phone camera:" >&2
printf '%s\n' "$link" | (cd "$(dirname "$0")/../api" && go run ./cmd/qr) ||
  echo "admin-invite: could not print the QR code (needs Go, and its modules: run: cd api && go mod download). Use the link above." >&2
