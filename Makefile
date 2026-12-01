.PHONY: test lint build dev test-api lint-api build-api dev-api test-web lint-web build-web dev-web test-infra lint-infra synth check-aws-account origin-secret admin-invite seed-inventory deploy-dev destroy-dev deploy-account

test: test-api test-web test-infra
lint: lint-api lint-web lint-infra
build: build-api build-web
dev:
	$(MAKE) -j2 dev-api dev-web

# Installs only when node_modules is missing or the lockfile changed.
web/node_modules: web/package-lock.json
	cd web && npm ci
	touch web/node_modules

infra/node_modules: infra/package-lock.json
	cd infra && npm ci
	touch infra/node_modules

# deploy-dev and destroy-dev always target Sandbox.
STAGE ?= dev
STRIPE_ENABLED ?=
# The short commit becomes the API's VERSION env, so /api/health names the build. A tree with uncommitted changes
# gets "-dirty"; outside git the value is empty and the stack falls back to "dev".
GIT_COMMIT := $(shell git rev-parse --short HEAD 2>/dev/null)$(shell git diff --quiet HEAD 2>/dev/null || echo -dirty)
CDK_REQUIRE_APPROVAL ?= broadening
DEV_AWS_ACCOUNT := 707729288322
PROD_AWS_ACCOUNT := 171160171853
STAGE_AWS_ACCOUNT := $(if $(filter prod,$(STAGE)),$(PROD_AWS_ACCOUNT),$(DEV_AWS_ACCOUNT))

test-api:
	cd api && go test -race ./...

lint-api:
	cd api && golangci-lint run
	cd api && test -z "$$(gofmt -l .)" || { gofmt -d .; exit 1; }

# lambda.norpc drops the unused RPC server. Version comes from the VERSION env at runtime, not ldflags.
build-api:
	cd api && GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -tags lambda.norpc -trimpath -ldflags "-s -w" -o dist/bootstrap ./cmd/api

dev-api:
	cd api && PORT=8080 go run ./cmd/api

test-web: web/node_modules
	cd web && npm test

lint-web: web/node_modules
	cd web && npm run lint && npm run format:check

build-web: web/node_modules
	cd web && npm run build

dev-web: web/node_modules
	cd web && npm run dev

# Tests synth against temp asset dirs, so they don't need `make build`. Package `.` only: node_modules holds stray .go files.
test-infra:
	cd infra && go test .

lint-infra:
	cd infra && golangci-lint run --config ../api/.golangci.yml .
	cd infra && test -z "$$(gofmt -l *.go)" || { gofmt -d *.go; exit 1; }

# Offline: no AWS credentials or lookups needed.
synth: build infra/node_modules
	cd infra && npx cdk synth -c stage=$(STAGE) -c version=$(GIT_COMMIT) -c stripeEnabled=$(or $(STRIPE_ENABLED),false) --quiet

check-aws-account:
	@case "$(STAGE)" in \
		dev|prod) expected="$(STAGE_AWS_ACCOUNT)" ;; \
		*) echo "Invalid STAGE '$(STAGE)'. Use dev or prod." >&2; exit 1 ;; \
	esac; \
	actual=$$(aws sts get-caller-identity --query Account --output text) || exit 1; \
	test "$$actual" = "$$expected" || { echo "STAGE=$(STAGE) requires AWS account $$expected (active: $$actual)." >&2; exit 1; }

# Creates the origin-verify secret as a plain SSM String only if missing (never overwrites; rotate by hand, see README).
# The value goes from openssl straight to aws on stdin (--value file:///dev/stdin): no argv, no variable, no output.
origin-secret: check-aws-account
	@if aws ssm get-parameter --name /readyborrow/$(STAGE)/origin-verify --query Parameter.Name --output text >/dev/null 2>&1; then \
		echo "origin-secret: /readyborrow/$(STAGE)/origin-verify exists"; \
	else \
		openssl rand -hex 32 | tr -d '\n' \
			| aws ssm put-parameter --name /readyborrow/$(STAGE)/origin-verify --type String --value file:///dev/stdin >/dev/null \
			&& echo "origin-secret: created /readyborrow/$(STAGE)/origin-verify"; \
	fi

# Creates only missing inventory rows, preserving live stock counts and allocations.
seed-inventory: check-aws-account
	cd api && TABLE_PREFIX=readyborrow-$(STAGE) go run ./cmd/seed-inventory

# Founder-run only. Writes a one-time admin enrol token (hash only, 1 hour) and prints the enrol link once, then as a QR
# code for the phone. Works for any STAGE (stack ReadyBorrow-<stage>). See README.
admin-invite: check-aws-account
	@sh infra/admin-invite.sh $(STAGE)

# The founder has approved agents to run dev deployments. The secret must exist first so the dynamic reference resolves.
deploy-dev: build infra/node_modules
	$(MAKE) origin-secret STAGE=dev
	@stripe_enabled="$(STRIPE_ENABLED)"; \
	if test -z "$$stripe_enabled"; then \
		if err="$$(aws ssm get-parameter --name /readyborrow/dev/stripe/secret --query Parameter.Name --output text 2>&1 >/dev/null)"; then \
			stripe_enabled=true; \
		elif printf '%s' "$$err" | grep -q ParameterNotFound; then \
			stripe_enabled=false; \
		else \
			echo "deploy-dev: could not check /readyborrow/dev/stripe/secret: $$err" >&2; exit 1; \
		fi; \
	fi; \
	cd infra && acl="$$(sh web-acl.sh ReadyBorrow-dev)" && origin="$$(sh site-origin.sh ReadyBorrow-dev)" \
		&& npx cdk deploy ReadyBorrow-dev -c stage=dev -c version=$(GIT_COMMIT) -c stripeEnabled="$$stripe_enabled" -c targetAccount=$(DEV_AWS_ACCOUNT) -c webAclArn="$$acl" -c siteOrigin="$$origin" --require-approval "$(CDK_REQUIRE_APPROVAL)"

# Dev teardown requires explicit founder approval.
destroy-dev: build infra/node_modules
	$(MAKE) check-aws-account STAGE=dev
	cd infra && npx cdk destroy ReadyBorrow-dev -c stage=dev -c stripeEnabled=$(or $(STRIPE_ENABLED),false) -c targetAccount=$(DEV_AWS_ACCOUNT)

# Founder-run only. Deploy the budget to the account selected by STAGE.
deploy-account: check-aws-account build infra/node_modules
	@test -n "$(ALERT_EMAIL)" || { echo "deploy-account: ALERT_EMAIL is required, e.g. make deploy-account ALERT_EMAIL=<address>" >&2; exit 1; }
	cd infra && npx cdk deploy ReadyBorrow-account -c stage=$(STAGE) -c targetAccount=$(STAGE_AWS_ACCOUNT) -c alertEmail="$(ALERT_EMAIL)"
