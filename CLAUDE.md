# ReadyBorrow Rentals

## Layout

- `api/` is a Go module with a chi router shared by the local server and the API Gateway HTTP API Lambda adapter.
- `web/` is the static Preact and TypeScript site, built with Vite and tested with Vitest.
- `infra/` is a separate Go module for the AWS CDK stacks. The site uses CloudFront and private S3. The API uses
  Lambda and DynamoDB.

## Checks

Run `make test`, `make lint` and `make build` from the repo root. Use `make synth STAGE=dev` to verify CDK
templates offline and `make dev` for the local site on port 5173 and API on port 8080.

`make build-api` cross-compiles `api/dist/bootstrap` for Linux arm64 with CGO disabled and the `lambda.norpc` build
tag. CDK zips the directory as the asset for the Lambda `provided.al2023` runtime.

## Conventions

- Use `log/slog` in the API and the shared `writeJSON` helper for JSON responses.
- Keep API and web dependencies in their respective modules. Use the existing `<verb>-<area>` pattern for scoped
  Make targets.
- Use integer cents for money and `America/New_York` for local dates and times. Fake third-party clients in tests.

## Deployments and Git

Use the dev CloudFront URL for phone testing. The founder has authorized agents to run `make deploy-dev` and `make seed-inventory STAGE=dev`.
Get explicit approval in chat for other AWS changes, including `make destroy-dev`, `make deploy-account`, production
deployments and CDK bootstrap. GitHub Actions runs checks only.

Get approval before pushing. See the [README](README.md) for the credential helper, deployment steps and budget
recovery.
