BINARY_NAME ?= minigo

.DEFAULT_GOAL := build
.PHONY: all build run tidy test test-race vet check fmt clean

all: build

run:
	go run ./cmd/server

build:
	CGO_ENABLED=0 go build -trimpath -o build/$(BINARY_NAME) ./cmd/server

tidy:
	go mod tidy

test:
	CGO_ENABLED=0 go test ./...

test-race:
	CGO_ENABLED=1 go test -race ./...

vet:
	go vet ./...

check: test vet

fmt:
	gofmt -w cmd internal pkg

clean:
	go clean
	rm -f -- build/$(BINARY_NAME)
