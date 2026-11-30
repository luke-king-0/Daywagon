# ReadyBorrow Rentals

ReadyBorrow is a moving box rental site for Amelia and Batavia, Ohio. The current dev site shows the landing page and
checks its connection to the Go API.

## Local development

- Go 1.27.4, as specified in `api/go.mod` and `infra/go.mod`
- Node.js 24.15 or later in the 24.x release line, with npm
- Make and golangci-lint v2.15.0
- AWS CLI v2 for deployment

From the repository root, run `make dev` and open <http://localhost:5173>. Vite proxies `/api` to the Go server on
port 8080. When both are up, the page shows **API: ok**. Check the API directly with
`curl http://localhost:8080/api/health`.

| Command                | What it does                                                                                   |
| ---------------------- | ---------------------------------------------------------------------------------------------- |
| `make test`            | Runs the API, web and CDK assertion tests.                                                     |
| `make lint`            | Checks Go and web lint and formatting.                                                         |
| `make build`           | Builds the Lambda binary and static site.                                                      |
| `make synth STAGE=dev`  | Builds the app and writes CloudFormation templates to `infra/cdk.out` without AWS credentials. |

GitHub Actions runs `make lint test synth` on pushes and pull requests using read-only repository access.

### Phone layout smoke check

Build the site and run the headless Chromium check at 360, 390 and 430px. Install Playwright Core in a temporary
directory and use its matching browser.

```sh
make build-web
smoke_tools="$(mktemp -d)"
npm install --prefix "$smoke_tools" playwright-core
export PLAYWRIGHT_BROWSERS_PATH="$smoke_tools/browsers"
node "$smoke_tools/node_modules/playwright-core/cli.js" install chromium --only-shell
NODE_PATH="$smoke_tools/node_modules" node web/scripts/check-mobile-quote.mjs /tmp/readyborrow-mobile
```

The script saves screenshots in the supplied directory. It serves the local build and mocks the quote API,
map and font requests in the browser. Set `CHROMIUM_PATH` when using an existing headless Chromium executable.
After a dev deployment, set `READYBORROW_PREVIEW_URL` to its HTTPS URL to check the deployed static assets
with the same mocked requests.

## Deploy dev

1. Sign in to the ReadyBorrow AWS account as a non-root administrator with `aws login`, or use `aws sso login`
   for an IAM Identity Center profile. Set the active profile's deployment region to `us-east-2`.
2. From a fresh checkout, run `make synth STAGE=dev` to build the app and install the local CDK CLI. For a new
   AWS environment, also run `(cd infra && npx cdk bootstrap)` once for the account and region.
3. Optionally deploy the account budget once with `make deploy-account ALERT_EMAIL=you@example.com`. Supply your
   alert address at deployment time. The dev site deploys independently of this budget stack.
4. Run `make deploy-dev`. Open the CloudFront address from the `ReadyBorrow-dev.SiteUrl` output to check the page.
   Use this deployed URL for phone testing. Append `/api/health` to check the API through CloudFront.

### Origin secret

CloudFront adds an `X-Origin-Verify` header to `/api/*` requests, and the Lambda rejects requests without the
matching value (JSON 403), so the API Gateway address cannot be used directly. The per-stage secret is a plain SSM
**String** parameter, `/readyborrow/<stage>/origin-verify`. It is a String, not a SecureString, because CloudFormation
does not support `{{resolve:ssm-secure:...}}` on CloudFront origin headers. The template holds only the literal
reference `{{resolve:ssm:/readyborrow/<stage>/origin-verify}}`, which CloudFormation resolves at deploy time. The
Lambda gets `ORIGIN_VERIFY_PARAM` (the name) and `ssm:GetParameter` on that one parameter, and reads the value at
cold start.

`make origin-secret STAGE=dev` creates the parameter with a random 64-hex-character value only if it is missing. It
never prints the value or puts it on a command line. `make deploy-dev` runs it first so the reference always
resolves. For prod, run `make origin-secret STAGE=prod` before the approved first prod deploy.

To rotate, put a new value (`aws ssm put-parameter --overwrite ...`, feeding the value on stdin as the Makefile does)
and then redeploy, so CloudFront picks up the new header. A deploy only updates CloudFront when the resolved value
changes, which CloudFormation detects for `{{resolve:ssm:...}}`. Running Lambdas keep the old value until a cold
start, so requests can get 403 between the CloudFront update and the Lambda refresh. The guard retries loading only
while the secret is missing, not when the cached value is stale.

### Admin sign-in (passkeys)

The owner signs in at `/#/admin` with a WebAuthn passkey. The passkey is bound to the site origin, so the Lambda needs
`ADMIN_ORIGIN` (the CloudFront URL). Putting the distribution domain in the stack would make a CloudFormation cycle, so
`make deploy-dev` looks up the existing stack's `SiteUrl` output (`infra/site-origin.sh`) and passes
`-c siteOrigin=...`. On a first deploy there is no stack yet, so `ADMIN_ORIGIN` is unset and every `/api/admin` route
answers 503 `admin_unavailable` until the next deploy. A new domain means enrolling the passkeys again.

`make admin-invite STAGE=dev` is founder-run. It creates a random token with `openssl`, writes only its SHA-256 to the
table (`pk=ADMINENROL#<hash>`, `sk=ENROL`, TTL 1 hour) and prints the enrol link
`<SiteUrl>/#/admin/enrol?token=<token>` once, then the same link as a QR code in the Terminal, so you can scan it with
the phone camera instead of typing it. The QR comes from `api/cmd/qr` (the `rsc.io/qr` encoder, no network), which
reads the link from stdin so the token is never in the process list. It needs Go, as `make` does anyway; if it fails the
link above is still printed. `STAGE` is any deployed stage, for example `make admin-invite STAGE=prod`: the stack is
`ReadyBorrow-<stage>`, and a missing stack stops with a clear error. The link works once. The token is not logged or
stored anywhere else, so run the target again if you lose the link. The first enrolment shows 10
recovery codes once: print them. "Regenerate recovery codes" (`POST /api/admin/recovery-codes/regenerate`) replaces the
set. A viewer-request CloudFront Function on `/api/*` sets `x-rb-viewer-ip`, which the API uses for the per-visitor
attempt limit (10 failures per 15 minutes, IPv6 grouped by /64). After signing in, "Add a backup phone" makes a 15-minute link for a second phone.

`make backfill-schedule STAGE=dev` indexes bookings that confirmed before the schedule index existed
(`pk=SCHEDULE#<yyyy-mm>`, one item per stop). It is founder-run, a dry run that prints counts only by default, and
writes only with `make backfill-schedule STAGE=dev APPLY=-apply`. It scans the table with your own SSO credentials,
since the Lambda role has no Scan. It is safe to repeat.

`make destroy-dev` deletes the dev stack and its data. The account budget is managed by its own stack.

### Inspect data in DynamoDB

In the AWS console, open **CloudFormation → ReadyBorrow-dev → Resources** in the deployment region. Follow the
physical ID of the DynamoDB table to **Explore table items**, then select **Query**. Enter the partition key
(`pk`) and sort key (`sk`) conditions from the table below. Use an authorized account and keep booking and hold IDs
private, since they can grant access to customer flows.

| To find | Partition key equals | Sort key condition | What to look at |
| --- | --- | --- | --- |
| Large totes reserved per day, Dec 5–12 | `STOCK#bigTotes` | Between `DAY#2026-12-05` and `DAY#2026-12-12` | `equipmentSku`, `inventoryDate`, and `held` |
| A booking | `BOOKING#<bookingId>` | Equals `BOOKING` | `bookingId`, `status`, drop-off and pickup dates and windows, `depositCents`, and any payment or history fields |
| Owner's stops on Dec 5 | `SCHEDULE#2026-12` | Begins with `2026-12-05#` | `serviceDate`, `kind`, `windowId`, `status`, and `bookingId` |

Dates in these keys are local to America/New_York. For a stock query, `held` is the total quantity reserved by
checkout holds and bookings, including occupied turnaround dates. A missing day row means zero reserved. Use
`STOCK#smallTotes` or `STOCK#dollies` for those items. The usable quantities currently come from the API's stock
configuration. For the calendar, query each month separately and use the stop's `bookingId` to look up its booking.

Older rows can lack `recordType` and newer readable attributes. The same key queries still work. Read the equipment
SKU and inventory date from the stock keys, the booking ID from the booking partition key, and the service date
from the existing `date` field on a stop.

### Trace a request in CloudWatch

In **CloudFormation → ReadyBorrow-dev → Resources**, find the API log group (`AWS::Logs::LogGroup`). Select that
group in **CloudWatch → Logs Insights**. Copy `X-Request-Id` from the API response headers and enter it in the
query below to see the completion event and any related API diagnostics.

```text
fields @timestamp, event, route, status, duration_ms, operation, outcome, kind
| filter request_id = "paste-response-request-id"
| sort @timestamp asc
```

To see recent checkout, booking, and payment activity, use the event names as filters.

```text
fields @timestamp, event, operation, outcome, kind, request_id
| filter event in ["stock.hold", "booking.transition", "payment.webhook"]
| sort @timestamp desc
| limit 50
```

API events include `service`, `stage`, `version`, and `level`. Request logs use route templates like
`/api/manage/{token}` and omit customer details and token values. Use the booking record's history for the
details of an individual booking.

### Account budget and deployment lock

`ReadyBorrow-account` sends email alerts at 50%, 80% and 100% of the $5 monthly budget in actual spending, and at
100% of the budget in forecast spending. For a new email recipient, open the AWS Budgets verification email and
sign in to the account that added the recipient to activate alerts. An address already verified in the account
can be reused. [AWS Budgets email recipients](https://docs.aws.amazon.com/cost-management/latest/userguide/budgets-email-recipients.html)

At $10 in actual monthly spend, AWS Budgets applies a deny policy to the CDK bootstrap deploy and CloudFormation
execution roles in the deployment region. Charges can still accrue while these roles are blocked from deploying.

After investigating the spend, open **Billing and Cost Management → Budgets → ReadyBorrow-monthly**. Open the $10
alert's action and reverse the completed action from **Action history** to detach the policy. Choose **Reset** after
reversing it if you want AWS Budgets to evaluate the action again during the current month. Reset can reapply the
policy if spending still meets the threshold. [AWS Budgets action history](https://docs.aws.amazon.com/cost-management/latest/userguide/budgets-action-review.html)

## Push to GitHub

Keep your Git author settings local to this repository. With the GitHub CLI signed in, use its credential helper for
an approved push.

```sh
git -c credential.helper='!gh auth git-credential' push
```
