# Servera development tasks. Run `make help` for a list.
SHELL := /bin/bash
COMPOSE := docker compose -f deploy/dev/compose.yaml --env-file deploy/dev/.env
VERSION ?= $(shell git describe --tags --always 2>/dev/null || echo dev)

.PHONY: help
help: ## Show this help
	@grep -E '^[a-zA-Z_-]+:.*?## ' $(MAKEFILE_LIST) | awk 'BEGIN {FS = ":.*?## "}; {printf "  \033[36m%-14s\033[0m %s\n", $$1, $$2}'

deploy/dev/.env:
	@echo "Generating deploy/dev/.env with fresh secrets"
	@scripts/dev-env.sh > $@
	@chmod 600 $@

.PHONY: dev
dev: deploy/dev/.env pg-images ## Build and start the local stack (images build the dashboard)
	$(COMPOSE) up -d --build

.PHONY: pg-images
pg-images: ## Build Servera's PostgreSQL images for the local stack (ADR 0027; cached after the first)
	for m in 16 17 18; do docker build -q --build-arg PG_MAJOR=$$m -t servera/postgres:$$m-dev images/postgres >/dev/null || exit 1; done
	@echo "Dashboard: http://servera.localhost  (direct: http://localhost:8080)"

.PHONY: dev-down
dev-down: ## Stop the local stack (keeps data)
	$(COMPOSE) down

.PHONY: dev-logs
dev-logs: ## Follow logs of the local stack
	$(COMPOSE) logs -f --tail=100

.PHONY: web
web: ## Build the dashboard into web/dist
	@if [ -f web/package.json ]; then cd web && npm ci --no-audit --no-fund && npm run build; fi

# Satisfy go:embed for Go checks on a fresh checkout.
web/dist/index.html:
	@mkdir -p $(@D)
	@printf '%s\n' '<!doctype html><title>Servera</title>' > $@

.PHONY: test
test: web/dist/index.html ## Run unit tests
	go test ./...

.PHONY: lint
lint: web/dist/index.html ## Run go vet
	go vet ./...

.PHONY: build-cli
build-cli: ## Build the servera CLI into bin/servera
	CGO_ENABLED=0 go build -ldflags "-s -w -X main.version=$(VERSION)" -o bin/servera ./cmd/servera

.PHONY: cli-test
cli-test: build-cli ## End-to-end test of the CLI and MCP server against the dev stack
	scripts/cli-test.sh

.PHONY: build
build: web ## Build binaries into bin/ (dashboard included)
	CGO_ENABLED=0 go build -o bin/ ./cmd/...
