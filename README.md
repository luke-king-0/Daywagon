# Daywagon Rentals

Daywagon was previously called ReadyBorrow. Existing AWS stacks, tables, parameter paths and alarm names retain their original identifiers. The site stack tags supported resources with `Project=Daywagon`. Local AWS profiles with the `daywagon-` prefix use the same accounts as their original `readyborrow-` aliases.

Daywagon is a moving box and party rental site for Amelia and Batavia, Ohio. The site quotes a rental, takes a
card-backed booking with delivery and collection windows, lets customers verify their booking phone and manage reservations from the site header, and
has a passkey-protected admin for the day's route, approvals, refunds and date blocks. It runs on CloudFront, S3,
API Gateway, Lambda and DynamoDB.

## Local development

- Go 1.27.4, as specified in `api/go.mod` and `infra/go.mod`
- Node.js 24.15 or later in the 24.x release line, with npm
- Make and golangci-lint v2.15.0
- AWS CLI v2 for deployment

From the repository root, run `make dev` and open <http://localhost:5173>. Vite proxies `/api` to the Go server on
port 8080. When both are up, the page shows **API: ok**. Check the API directly with
`curl http://localhost:8080/api/health`.

| Command                               | What it does                                                                                   | Who may run it         |
| ------------------------------------- | ---------------------------------------------------------------------------------------------- | ---------------------- |
| `make dev`                            | Runs the API on port 8080 and the site on port 5173.                                           | Agent                  |
| `make test`                           | Runs the API, web and CDK assertion tests (`test-api`, `test-web`, `test-infra`).              | Agent                  |
| `make lint`                           | Lints and format-checks the API, web and infra code (`lint-api`, `lint-web`, `lint-infra`).    | Agent                  |
| `make build`                          | Builds the Lambda binary and the static site (`build-api`, `build-web`).                       | Agent                  |
| `make synth STAGE=dev`                | Builds the app and writes CloudFormation templates to `infra/cdk.out` without AWS credentials. | Agent                  |
| `make deploy-dev`                     | Creates the origin secret if missing, then deploys `ReadyBorrow-dev`.                          | Agent (authorized)     |
| `make destroy-dev`                    | Tears down `ReadyBorrow-dev`.                                                                  | Founder approval first |
| `make deploy-account ALERT_EMAIL=...` | Deploys the account-wide budget and cost guardrails once.                                      | Founder approval first |
| `make origin-secret STAGE=dev`        | Creates the origin-verify SSM parameter if it is missing.                                      | Founder approval first |
| `make admin-invite STAGE=dev`         | Prints a one-time admin enrol link and QR code.                                                | Founder only           |
| `make seed-inventory STAGE=dev`        | Creates missing inventory rows and preserves existing stock counts and reservations.           | Agent (authorized)     |

Agents may run checks, deploy to dev, and seed dev inventory after deployment. The remaining AWS operations
require the founder or explicit approval in chat.

GitHub Actions runs `make lint test synth` on pushes and pull requests using read-only repository access.

### Customer confirmation email

A confirmed booking queues its receipt in the same transaction. A worker runs every minute. In dev, an authorized operator can inspect the synthetic booking's `confirmationDelivery` and `confirmationCapture` attributes on the bookings table. The customer UI never exposes that private capture.

For production, verify the sender with SES in the deployment region and set `CONFIRMATION_EMAIL_FROM` at deploy time. Set `CONFIRMATION_EMAIL_IDENTITY` to the verified lowercase domain when using a domain identity. The worker keeps pending receipts while sender configuration is missing. Investigate `confirmation.email_failed` alarms using the booking's delivery status and the schedule table's `confirmation-email-attention` partition. Check the provider outcome before reissuing a receipt after an interrupted send.

### Evening owner reminders

The scheduled sweep runs at 9 pm in `America/New_York`, including after daylight saving changes. It opens
owner tasks for unmarked handoffs whose windows have ended. No balance is collected until the handoff is
recorded. The sweep can still retry outstanding balances after a recorded handoff.

Set `OWNER_REMINDER_EMAIL` in the deployment environment to add the owner's address to the stage's SNS topic.
Keep that setting on future deploys while email is enabled. The owner must confirm the SNS subscription in
their inbox before receiving reminders. Without an address, dashboard reminders and balance rules still work.
The digest contains only outstanding counts and a link to owner admin. An atomic daily claim suppresses
scheduler and Lambda replays. A confirmed SNS rejection releases the claim for a retry. If the publish result is
unknown, the failure is logged and the claim is retained to avoid a second copy. The dashboard remains available
regardless of email delivery.

**Configuration follow-up.** Use AWS Systems Manager Parameter Store for stage-specific configuration that
changes between deployments. Move the owner reminder recipient from `OWNER_REMINDER_EMAIL` to
`/readyborrow/dev/owner-reminder-email` in Sandbox and `/readyborrow/prod/owner-reminder-email` in Production.
When rolling out that change, create both parameters with the owner's approved email address and have the stack
read the parameter for its own stage when configuring the SNS subscription. Keep the address out of Git. A new
or changed email subscription still needs the owner to confirm it.

### Phone layout smoke check

Build the site and run the headless Chromium check at 320, 390, 768 and 1280px. Install Playwright Core in a temporary
directory and use its matching browser.

```sh
make build-web
smoke_tools="$(mktemp -d)"
npm install --prefix "$smoke_tools" playwright-core
export PLAYWRIGHT_BROWSERS_PATH="$smoke_tools/browsers"
node "$smoke_tools/node_modules/playwright-core/cli.js" install chromium --only-shell
NODE_PATH="$smoke_tools/node_modules" node web/scripts/check-mobile-quote.mjs /tmp/daywagon-mobile
```

The script saves screenshots in the supplied directory. It serves the local build and mocks the quote API,
map and font requests in the browser. Set `CHROMIUM_PATH` when using an existing headless Chromium executable.
After a dev deployment, set `DAYWAGON_PREVIEW_URL` to its HTTPS URL to check the deployed static assets
with the same mocked requests.

## Deploy dev

1. Sign in to the Daywagon Sandbox account (`707729288322`) as a non-root administrator. For IAM Identity Center, run
   `aws sso login --profile daywagon-sandbox` and set `AWS_PROFILE=daywagon-sandbox` in your shell.
   Set the active profile's deployment region to `us-east-2`. The Make targets that write to AWS check the
   active account. `STAGE=prod` requires the Prod account (`171160171853`).
2. From a fresh checkout, run `make synth STAGE=dev` to build the app and install the local CDK CLI. For a new
   AWS environment, also run `(cd infra && npx cdk bootstrap)` once for the account and region.
3. Optionally deploy the account budget once with `make deploy-account ALERT_EMAIL=you@example.com`. Supply your
   alert address at deployment time. The dev site deploys independently of this budget stack.
4. Run `make deploy-dev`. After the first deployment to a new account, run it again to configure the passkey
   origin. Run `make seed-inventory STAGE=dev` before trying checkout. The seed can be repeated and preserves
   existing counts and allocations.
5. Open the CloudFront address from the `ReadyBorrow-dev.SiteUrl` output for phone testing. Append `/api/health`
   to check the API through CloudFront. To check stock contention, run this against the deployed Sandbox:

   ```sh
   make check-aws-account STAGE=dev
   (cd api && TABLE_PREFIX=readyborrow-dev go test -count=1 -tags integration ./internal/stock -run Integration -v)
   ```

   The test uses a run-specific `ztest-*` inventory item and verifies cleanup.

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

### Stripe setup

In the Stripe Dashboard for the account and mode for this stage (test for dev, live for prod), add a webhook endpoint
at `<SiteUrl>/api/stripe/webhook`. Subscribe to `checkout.session.completed`, `checkout.session.expired`,
`payment_intent.succeeded`, `payment_intent.payment_failed`, and `payment_intent.canceled`.

In SSM Parameter Store in the stage's AWS account and region, create these parameters with the matching Stripe values.
Use SecureString with the default SSM key for the secret API key and webhook signing secret. Use String for the
publishable key.

| SSM parameter | Stripe value |
| --- | --- |
| `/readyborrow/<stage>/stripe/secret` | Secret API key (`sk_…`) |
| `/readyborrow/<stage>/stripe/webhook` | Endpoint signing secret (`whsec_…`) |
| `/readyborrow/<stage>/stripe/publishable` | Publishable key (`pk_…`) |

Run `make deploy-dev` after saving all three dev parameters. It enables Stripe when the dev secret parameter exists.
Set `STRIPE_ENABLED=true` or `STRIPE_ENABLED=false` to override detection. Offline synthesis defaults to Stripe off.

### Admin sign-in (passkeys)

The owner signs in at `/#/admin` with a WebAuthn passkey. The passkey is bound to the site origin, so the Lambda needs
`ADMIN_ORIGIN` (the CloudFront URL). Putting the distribution domain in the stack would make a CloudFormation cycle, so
`make deploy-dev` looks up the existing stack's `SiteUrl` output (`infra/site-origin.sh`) and passes
`-c siteOrigin=...`. On a first deploy there is no stack yet, so `ADMIN_ORIGIN` is unset and every `/api/admin` route
answers 503 `admin_unavailable` until the next deploy. A new domain means enrolling the passkeys again.

`make admin-invite STAGE=dev` is founder-run. It creates a random token with `openssl`, writes only its SHA-256 to the
table (`kind=enrol-token`, `id=<hash>`, `deleteAfter` 1 hour) and prints the enrol link
`<SiteUrl>/#/admin/enrol?token=<token>` once, then the same link as a QR code in the Terminal, so you can scan it with
the phone camera instead of typing it. The QR comes from `api/cmd/qr` (the `rsc.io/qr` encoder, no network), which
reads the link from stdin so the token is never in the process list. It needs Go, as `make` does anyway; if it fails the
link above is still printed. `STAGE` is any deployed stage, for example `make admin-invite STAGE=prod`: the stack is
`ReadyBorrow-<stage>`, and a missing stack stops with a clear error. The link works once. The token is not logged or
stored anywhere else, so run the target again if you lose the link. The first enrolment shows 10
recovery codes once: print them. "Regenerate recovery codes" (`POST /api/admin/recovery-codes/regenerate`) replaces the
set. A viewer-request CloudFront Function on `/api/*` sets `x-rb-viewer-ip`, which the API uses for the per-visitor
attempt limit (10 failures per 15 minutes, IPv6 grouped by /64). After signing in, "Add a backup phone" makes a 15-minute link for a second phone.

`make destroy-dev` deletes the dev stack and its data. The account budget is managed by its own stack.
Prod retains the tables on stack deletion. To deploy a fresh stack with the same names, import the retained
tables or choose new physical names before deploying.

### Inspect data in DynamoDB

In the Sandbox AWS console, select **Ohio (us-east-2)** and open **DynamoDB → Tables**. Choose the named table
below, open **Explore table items**, and select **Query**. Enter the partition key value and any sort key
condition. Use the corresponding `readyborrow-prod-*` tables in the Prod account.

| Table | Partition key equals | Sort key condition | What to look at |
| --- | --- | --- | --- |
| `readyborrow-dev-inventory` | `itemId = bigTotes` | | `owned`, `version`, and the current `allocations` map. |
| `readyborrow-dev-reservations` | `itemId = bigTotes` | Optional `reservationId > 2026-12-05T00:00` | Range rows and their `startsAt`, `endsAt`, `quantity`, `status`, and `holdId`. To narrow to a window, also filter `startsAt` to before the end of the window. |
| `readyborrow-dev-holds` | `holdId = <holdId>` | | `status`, `expiresAt`, `lines`, `trip`, and the claiming `bookingId`. Query the `pending-by-expiry` index with `pendingQueue = pending` to list pending holds by expiration. |
| `readyborrow-dev-bookings` | `bookingId = <bookingId>` | | Status, trip dates and windows, deposit, quote, contact, and history. Keep booking IDs and manage tokens private. |
| `readyborrow-dev-schedule` | `serviceMonth = 2026-12` | `stopId` begins with `2026-12-05#` | Stops and window block records share the service date prefix. The `2026-12-05#block#day` row stores per-window crew counts in `slotCounts`, window block flags, and the optional whole-day block. Each transaction checks or updates one row per affected service date. A 30-SKU reschedule across four dates uses up to 100 actions. Query adjacent months separately. |
| `readyborrow-dev-admin` | `kind = credential` | Optional `id = <credentialId>` | Passkey credentials. Other kinds include `recovery-code`, `meta`, `enrol-token`, `session`, `ceremony`, and `login-attempts`. |
| `readyborrow-dev-webhooks` | `eventId = <Stripe event ID>` | | Processing marker and its `deleteAfter`. |
| `readyborrow-dev-analytics` | `kind = funnel#2026-12`, `demand#2026-12`, or `waitlist#seating` | Optional day for funnel, timestamp prefix for demand or waitlist | One funnel row per day, and individual demand or waitlist entries. |

Reservation times use local America/New_York time. `endsAt` is exclusive and includes the turnaround buffer.
Filter on `endsAt` as well if a reservation's key shares the window start. The inventory map drives live capacity,
and reservation rows provide history. Each moving kit reserves 25 large 27-gallon totes and one dolly, using the inventory keys `bigTotes` and `dollies`.

`deleteAfter` is DynamoDB's asynchronous cleanup time in epoch seconds. Released holds and webhook markers
expire after 30 days, and demand rows after 400 days. Admin enrolment, session, ceremony and login-attempt
rows have their own expiry windows. The API checks hold and manage-link expiry during requests. Expired
pending holds still occupy stock until a release or sweep removes their allocations.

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
| filter event in ["stock.hold", "booking.transition", "payment.webhook", "payment.charge", "payment.refund"]
| sort @timestamp desc
| limit 50
```

To see everything that needs a look, filter on level and count by event. WARN is something to read (a card decline, a
booking in `needs_attention`, a failing-open limiter). ERROR is a failure.

```text
fields @timestamp, level, event, operation, outcome, kind, request_id
| filter level in ["ERROR", "WARN"]
| sort @timestamp desc
| limit 50
```

```text
filter level in ["ERROR", "WARN"]
| stats count() by level, event
```

API events include `service`, `stage`, `version`, and `level`. Request logs use route templates like
`/api/manage/{token}` and omit customer details and token values. Use the booking record's history for the
details of an individual booking.

Field rules: `event` names the source and `operation` is an imperative verb for what was attempted (`confirm`,
`approve`, `refund`). `outcome` is the past-tense result or new state (`confirmed`, `held`, `needs_attention`), or
`failed`. `kind` is an error class or an AWS or Stripe code, never a message. A Stripe error adds `stripe_code`,
`stripe_type` and `stripe_status` (Stripe's HTTP status; `status` is only the API's own response on `http.request`).
Request-path code never logs an `err` key; the operator CLIs in `api/cmd` are terminal tools and may.

| Event | Meaning |
| --- | --- |
| `http.request` | One completion line per request: `route`, `method`, `status`, `duration_ms`. |
| `stock.hold` | Checkout hold acquire, release, extend, confirm, reschedule and the expiry sweep. |
| `stock.row_budget`, `stock.inventory_missing` | WARN: an inventory row is at its byte budget, or has no row (run `make seed-inventory`). Both read as sold out. |
| `booking.transition` | A booking status change was stored, or failed. `needs_attention` logs at WARN. |
| `payment.webhook` | Stripe webhook delivery, processing and refunds of duplicate or late payments. |
| `payment.charge` | The owner's off-session charge on approve, for example `needs_pay_link` after a decline (WARN). |
| `payment.refund` | An approve lost a race after the charge: `started` (ERROR) then `failed` if the refund or the save failed. |
| `quote.route` | A quote or booking address with no drivable route (`no_route`, WARN). |
| `places.resolve` | A place id that does not exist (INFO). |
| `dependency.error` | A store, Stripe, route or map call failed. `kind` says which error. WARN when the request survives. |
| `security.csp_violation` | A browser reported a CSP violation (scheme and host only). |
| `schedule.orphan` | A schedule stop whose booking is missing. |
| `confirmation.email_failed` | Confirmation email delivery needs attention. Check the recorded reason before retrying. |
| `origin.secret_unavailable` | The origin-verify secret could not be read or is unusable. |
| `startup.*` | Lambda or server start: `listening`, `server_failed`, `aws_config_failed`, `table_unset`, `admin_disabled`, `payments_disabled`, `fake_payments`, `self_pickup_disabled`, `invalid_hub_coord`, `timezone_unavailable`. |
| `cli.*` | `cli.qr_failed`, `cli.seed_failed` and `cli.seed_complete`, from the operator tools (terminal only). |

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
