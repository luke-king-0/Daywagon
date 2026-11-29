#!/bin/sh
# Prints the web ACL ARN attached to the CloudFront distribution of the given stack, or nothing.
# The CloudFront Free flat-rate plan attaches a web ACL and refuses its removal, so deploys pass it back to CDK
# (-c webAclArn=..., see StackProps.WebACLArn). Prints nothing for a stack that does not exist yet.
# Usage: infra/web-acl.sh ReadyBorrow-dev
stack="$1"
dist=$(aws cloudformation describe-stack-resources --stack-name "$stack" \
  --query 'StackResources[?ResourceType==`AWS::CloudFront::Distribution`].PhysicalResourceId' \
  --output text 2>/dev/null)
if [ -z "$dist" ] || [ "$dist" = "None" ]; then
  exit 0
fi
acl=$(aws cloudfront get-distribution-config --id "$dist" --query DistributionConfig.WebACLId --output text 2>/dev/null)
if [ -n "$acl" ] && [ "$acl" != "None" ]; then
  printf '%s' "$acl"
fi
