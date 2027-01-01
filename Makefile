.PHONY: build test lint

build:
	go build -trimpath -o bin/larakube ./cmd/larakube

test:
	go test -race ./...

lint:
	go run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.16.0 run
