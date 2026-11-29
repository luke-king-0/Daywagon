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

## Deploy dev

1. Sign in to the ReadyBorrow AWS account as a non-root administrator with `aws login`, or use `aws sso login`
   for an IAM Identity Center profile. Set the active profile's deployment region to `us-east-2`.
2. From a fresh checkout, run `make synth STAGE=dev` to build the app and install the local CDK CLI. For a new
   AWS environment, also run `(cd infra && npx cdk bootstrap)` once for the account and region.
3. Optionally deploy the account budget once with `make deploy-account ALERT_EMAIL=you@example.com`. Supply your
   alert address at deployment time. The dev site deploys independently of this budget stack.
4. Run `make deploy-dev`. Open the CloudFront address from the `ReadyBorrow-dev.SiteUrl` output to check the page.
   Use this deployed URL for phone testing. Append `/api/health` to check the API through CloudFront.

`make destroy-dev` deletes the dev stack and its data. The account budget is managed by its own stack.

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
