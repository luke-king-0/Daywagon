.PHONY: test lint build dev test-api lint-api build-api dev-api

test: test-api
lint: lint-api
build: build-api
dev: dev-api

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
