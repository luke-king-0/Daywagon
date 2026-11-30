#!/bin/sh
# Writes a one-time admin enrol token for the given stage and prints the enrol link once, on the operator's terminal.
# Only the token's SHA-256 is stored (pk=ADMINENROL#<hash>, sk=ENROL, ttl 1 hour); the raw token appears only in the
# link on the last line. Nothing is logged by the API. Usage: infra/admin-invite.sh dev
set -eu
stage="$1"
stack="ReadyBorrow-$stage"
site=$(sh "$(dirname "$0")/site-origin.sh" "$stack")
table=$(aws cloudformation describe-stack-resources --stack-name "$stack" \
  --query 'StackResources[?ResourceType==`AWS::DynamoDB::Table`].PhysicalResourceId' --output text)
if [ -z "$site" ] || [ -z "$table" ] || [ "$table" = "None" ]; then
  echo "admin-invite: stack $stack not found or not deployed (run make deploy-dev first)" >&2
  exit 1
fi
token=$(openssl rand -hex 32)
hash=$(printf '%s' "$token" | openssl dgst -sha256 -hex | sed 's/^.*= *//')
expires=$(($(date +%s) + 3600))
aws dynamodb put-item --table-name "$table" --item \
  "{\"pk\":{\"S\":\"ADMINENROL#$hash\"},\"sk\":{\"S\":\"ENROL\"},\"ttl\":{\"N\":\"$expires\"}}" >/dev/null
echo "admin-invite: valid for 1 hour, single use. Open on the phone:" >&2
printf '%s/#/admin/enrol?token=%s\n' "$site" "$token"
