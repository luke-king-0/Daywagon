.PHONY: test lint build dev test-api lint-api build-api dev-api test-web lint-web build-web dev-web

test: test-api test-web
lint: lint-api lint-web
build: build-api build-web
dev:
	$(MAKE) -j2 dev-api dev-web

# Installs only when node_modules is missing or the lockfile changed.
web/node_modules: web/package-lock.json
	cd web && npm ci
	touch web/node_modules

test-api:
	cd api && go test -race ./...

lint-api:
	cd api && golangci-lint run
	cd api && test -z "$$(gofmt -l .)" || { gofmt -d .; exit 1; }

# lambda.norpc drops the unused RPC server. Version comes from the VERSION env at runtime, not ldflags.
build-api:
	cd api && GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -tags lambda.norpc -trimpath -ldflags "-s -w" -o dist/bootstrap ./cmd/api

dev-api:
	cd api && go run ./cmd/api

test-web: web/node_modules
	cd web && npm test

lint-web: web/node_modules
	cd web && npm run lint && npm run format:check

build-web: web/node_modules
	cd web && npm run build

dev-web: web/node_modules
	cd web && npm run dev
