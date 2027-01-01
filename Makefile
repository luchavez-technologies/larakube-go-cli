.PHONY: build test lint check

build:
	go build -trimpath -o bin/larakube ./cmd/larakube

test:
	go test -race ./...

lint:
	go run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.16.0 run

check: test lint
	go mod tidy -diff
	go run golang.org/x/vuln/cmd/govulncheck@v1.11.0 ./...
