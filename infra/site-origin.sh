#!/bin/sh
# Prints the SiteUrl output (https://<distribution domain>) of the given stack. Prints nothing, and succeeds, only
# when the stack does not exist yet (a first deploy). Any other AWS failure (expired SSO login, no permission, no
# network) prints the error and exits non-zero, so `make deploy-dev` stops instead of deploying without ADMIN_ORIGIN.
# The Lambda's ADMIN_ORIGIN (the passkey origin) can't be wired inside the stack without a CloudFormation cycle, so
# deploys pass it back to CDK (-c siteOrigin=..., see StackProps.SiteOrigin).
# Usage: infra/site-origin.sh ReadyBorrow-dev
stack="$1"
err=$(mktemp)
trap 'rm -f "$err"' EXIT
if ! url=$(aws cloudformation describe-stacks --stack-name "$stack" \
  --query 'Stacks[0].Outputs[?OutputKey==`SiteUrl`].OutputValue' --output text 2>"$err"); then
  if grep -q "does not exist" "$err"; then
    exit 0
  fi
  echo "site-origin: describe-stacks failed for $stack:" >&2
  cat "$err" >&2
  exit 1
fi
if [ -n "$url" ] && [ "$url" != "None" ]; then
  printf '%s' "$url"
fi
