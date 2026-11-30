#!/bin/sh
# Indexes existing bookings into the schedule (pk=SCHEDULE#<yyyy-mm>). Dry run unless the second argument is -apply.
# It scans the table with the operator's own AWS credentials (the Lambda role has no Scan) and prints counts only.
# Usage: infra/backfill-schedule.sh dev [-apply]
set -eu
stage="${1:-}"
if [ -z "$stage" ]; then
  echo "backfill-schedule: usage: backfill-schedule.sh <stage> [-apply] (for example dev)" >&2
  exit 1
fi
shift
stack="ReadyBorrow-$stage"
table=$(aws cloudformation describe-stack-resources --stack-name "$stack" \
  --query 'StackResources[?ResourceType==`AWS::DynamoDB::Table`].PhysicalResourceId' --output text)
if [ -z "$table" ] || [ "$table" = "None" ]; then
  echo "backfill-schedule: stack $stack not found or not deployed" >&2
  exit 1
fi
cd "$(dirname "$0")/../api"
go run ./cmd/backfill-schedule -table "$table" "$@"
