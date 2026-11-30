.PHONY: test lint build dev test-api lint-api build-api dev-api test-web lint-web build-web dev-web test-infra lint-infra synth origin-secret admin-invite backfill-schedule deploy-dev destroy-dev deploy-account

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

# Selects the stage for synth, origin-secret, admin-invite and backfill-schedule; deploy-dev/destroy-dev are fixed to dev by name.
STAGE ?= dev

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
	cd infra && npx cdk synth -c stage=$(STAGE) --quiet

# Creates the origin-verify secret as a plain SSM String only if missing (never overwrites; rotate by hand, see README).
# The value goes from openssl straight to aws on stdin (--value file:///dev/stdin): no argv, no variable, no output.
origin-secret:
	@if aws ssm get-parameter --name /readyborrow/$(STAGE)/origin-verify --query Parameter.Name --output text >/dev/null 2>&1; then \
		echo "origin-secret: /readyborrow/$(STAGE)/origin-verify exists"; \
	else \
		openssl rand -hex 32 | tr -d '\n' \
			| aws ssm put-parameter --name /readyborrow/$(STAGE)/origin-verify --type String --value file:///dev/stdin >/dev/null \
			&& echo "origin-secret: created /readyborrow/$(STAGE)/origin-verify"; \
	fi

# Founder-run only. Writes a one-time admin enrol token (hash only, 1 hour) and prints the enrol link once, then as a QR
# code for the phone. Works for any STAGE (stack ReadyBorrow-<stage>). See README.
admin-invite:
	@sh infra/admin-invite.sh $(STAGE)

# Founder-run only. Indexes existing bookings into the schedule. A dry run that prints counts; add APPLY=-apply to write.
backfill-schedule:
	@sh infra/backfill-schedule.sh $(STAGE) $(APPLY)

# The founder has approved agents to run dev deployments. The secret must exist first so the dynamic reference resolves.
deploy-dev: build infra/node_modules
	$(MAKE) origin-secret STAGE=dev
	cd infra && acl="$$(sh web-acl.sh ReadyBorrow-dev)" && origin="$$(sh site-origin.sh ReadyBorrow-dev)" \
		&& npx cdk deploy ReadyBorrow-dev -c stage=dev -c webAclArn="$$acl" -c siteOrigin="$$origin"

# Dev teardown requires explicit founder approval.
destroy-dev: build infra/node_modules
	cd infra && npx cdk destroy ReadyBorrow-dev -c stage=dev

# Founder-run only. Account-wide budget and cost guardrails; deploy once. The account stack ignores the stage; `-c stage=dev`
# only satisfies the CDK app's required context. Usage: make deploy-account ALERT_EMAIL=<address>
deploy-account: build infra/node_modules
	@test -n "$(ALERT_EMAIL)" || { echo "deploy-account: ALERT_EMAIL is required, e.g. make deploy-account ALERT_EMAIL=<address>" >&2; exit 1; }
	cd infra && npx cdk deploy ReadyBorrow-account -c stage=dev -c alertEmail=$(ALERT_EMAIL)
