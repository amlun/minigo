BINARY_NAME ?= minigo
MIGRATIONS_DIR ?= migrations
MIGRATION_TIMEOUT ?= 5m

.DEFAULT_GOAL := build
.PHONY: all build run tidy test test-race vet check fmt clean dev-up dev-redis-up dev-down dev-logs dev-app dev-app-redis test-integration migration migrate migration-status migrate-status migration-rollback migrate-rollback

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

# Development services retain named volumes when stopped.
dev-up:
	docker compose up -d --wait postgres

dev-redis-up:
	docker compose --profile redis up -d --wait postgres redis

dev-app:
	CACHE_DRIVER=memory SESSION_STORE=memory docker compose --profile app up -d --build --wait

dev-app-redis:
	CACHE_DRIVER=redis SESSION_STORE=redis docker compose --profile app --profile redis up -d --build --wait

dev-down:
	docker compose --profile app --profile redis down

dev-logs:
	docker compose --profile app --profile redis logs -f --tail=100

# Versioned PostgreSQL migrations; configuration is loaded by cmd/migrate.
migration migrate:
	go run ./cmd/migrate up --dir "$(MIGRATIONS_DIR)" --timeout "$(MIGRATION_TIMEOUT)"

migration-status migrate-status:
	go run ./cmd/migrate status --dir "$(MIGRATIONS_DIR)" --timeout "$(MIGRATION_TIMEOUT)"

migration-rollback migrate-rollback:
	go run ./cmd/migrate rollback --dir "$(MIGRATIONS_DIR)" --timeout "$(MIGRATION_TIMEOUT)"

test-integration:
	MINIGO_INTEGRATION=1 go test ./internal/infrastructure/migration ./internal/infrastructure/repository ./internal/interfaces/http -run Integration -count=1

clean:
	go clean
	rm -f -- build/$(BINARY_NAME)
