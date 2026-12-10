.PHONY: build run worker test test-race vet fmt tidy generate check

build:
	go build ./...

run:
	go run ./cmd/clyp

worker:
	go run ./cmd/worker

test:
	go test ./...

test-race:
	go test -race ./...

vet:
	go vet ./...

fmt:
	gofmt -w .

tidy:
	go mod tidy

# Regenerate typed queries for both engines. Requires sqlc on PATH.
generate:
	sqlc generate

check: fmt vet test
