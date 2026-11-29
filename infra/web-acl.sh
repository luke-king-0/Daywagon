#!/bin/sh
# Prints the web ACL ARN attached to the CloudFront distribution of the given stack, or nothing.
# The CloudFront Free flat-rate plan attaches a web ACL and refuses its removal, so deploys pass it back to CDK
# (-c webAclArn=..., see StackProps.WebACLArn). Prints nothing, and succeeds, only for a stack that does not exist
# yet. Any other AWS failure prints the error and exits non-zero, so `make deploy-dev` stops instead of deploying
# without the ACL (which fails and rolls back).
# Usage: infra/web-acl.sh ReadyBorrow-dev
stack="$1"
err=$(mktemp)
trap 'rm -f "$err"' EXIT
if ! dist=$(aws cloudformation describe-stack-resources --stack-name "$stack" \
  --query 'StackResources[?ResourceType==`AWS::CloudFront::Distribution`].PhysicalResourceId' \
  --output text 2>"$err"); then
  if grep -q "does not exist" "$err"; then
    exit 0
  fi
  echo "web-acl: describe-stack-resources failed for $stack:" >&2
  cat "$err" >&2
  exit 1
fi
if [ -z "$dist" ] || [ "$dist" = "None" ]; then
  exit 0
fi
if ! acl=$(aws cloudfront get-distribution-config --id "$dist" --query DistributionConfig.WebACLId --output text 2>"$err"); then
  echo "web-acl: get-distribution-config failed for $stack:" >&2
  cat "$err" >&2
  exit 1
fi
if [ -n "$acl" ] && [ "$acl" != "None" ]; then
  printf '%s' "$acl"
fi
