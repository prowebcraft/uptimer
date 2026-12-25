.DEFAULT_GOAL := help

COMPOSE ?= docker compose
GO ?= go
BIN ?= bin/uptimer
IMAGE ?= uptimer:latest
SERVICE ?=
POSTGRES_PORT ?= 15432
# DSN for `make dev`: the app runs on the host, PostgreSQL from the local-db profile.
DEV_DB_DSN ?= postgres://uptimer:uptimer@127.0.0.1:$(POSTGRES_PORT)/uptimer?sslmode=disable
TEST_DB_DSN ?= postgres://uptimer:uptimer@127.0.0.1:$(POSTGRES_PORT)/uptimer_test?sslmode=disable
export POSTGRES_PORT

# Version from git: v1.2.3 on a tag, v1.2.3-4-gabcdef otherwise, plus -dirty.
GIT_VERSION := $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.version=$(GIT_VERSION)

HASH := \#
# Reads .env into the recipe shell without evaluating it (values may contain $ and parentheses).
LOAD_ENV = if [ -f .env ]; then \
		while IFS= read -r line || [ -n "$$line" ]; do \
			case "$$line" in ''|'$(HASH)'*) continue ;; esac; \
			export "$$line"; \
		done < .env; \
	fi

.PHONY: help env deps fmt fmt-check vet test test-race test-db check build run dev hash-password clean \
	db-up db-down up up-local down ps logs psql image

help: ## Show available commands
	@awk 'BEGIN {FS = ":.*##"; printf "Usage: make <target> [VAR=value]\n\n"} /^[a-zA-Z0-9_-]+:.*##/ {printf "  %-16s %s\n", $$1, $$2}' $(MAKEFILE_LIST)

env: ## Create .env from .env.example with a random SECRET_KEY
	@if [ -f .env ]; then \
		echo ".env already exists"; \
	else \
		key=$$(openssl rand -hex 32); \
		sed "s/^SECRET_KEY=.*/SECRET_KEY=$$key/" .env.example > .env; \
		echo "Created .env from .env.example. Set ADMIN_PASSWORD and DB_DSN"; \
	fi

# --- Go ---

deps: ## Download Go modules
	$(GO) mod download

fmt: ## Format Go code
	gofmt -w .

fmt-check: ## Fail if Go code is not formatted
	@out=$$(gofmt -l .); if [ -n "$$out" ]; then echo "Unformatted files:"; echo "$$out"; exit 1; fi

vet: ## Run go vet
	$(GO) vet ./...

test: ## Run unit tests
	$(GO) test -count=1 ./...

test-race: ## Run unit tests with the race detector
	$(GO) test -race -count=1 ./...

test-db: db-up ## Run store integration tests on local PostgreSQL (separate database uptimer_test)
	@$(COMPOSE) --profile local-db exec -T postgres sh -c \
		'psql -U uptimer -d uptimer -tAc "SELECT 1 FROM pg_database WHERE datname = '"'uptimer_test'"'" | grep -q 1 || createdb -U uptimer uptimer_test'
	TEST_POSTGRES_DSN='$(TEST_DB_DSN)' $(GO) test -race -count=1 -run Integration -v ./internal/store/

check: fmt-check vet test-race ## gofmt, vet, race tests (CI also runs store tests on real databases)

build: ## Build a static binary into bin/uptimer
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o $(BIN) ./cmd/uptimer

run: ## Run the app on the host with settings from .env
	@$(LOAD_ENV); \
	$(GO) run -ldflags "$(LDFLAGS)" ./cmd/uptimer

dev: db-up ## Start local PostgreSQL in Docker and run the app on the host against it
	@$(LOAD_ENV); \
	export DB_DSN='$(DEV_DB_DSN)'; \
	export ADMIN_PASSWORD="$${ADMIN_PASSWORD:-admin}"; \
	echo "DB: $$DB_DSN, UI: http://localhost$${LISTEN_ADDR:-:8080}"; \
	$(GO) run -ldflags "$(LDFLAGS)" ./cmd/uptimer

hash-password: ## Print a bcrypt hash for ADMIN_PASSWORD_HASH, PASSWORD=secret
	@if [ -z "$(PASSWORD)" ]; then echo "PASSWORD is required. Example: make hash-password PASSWORD=secret"; exit 1; fi
	@$(GO) run ./cmd/uptimer hash-password '$(PASSWORD)'

clean: ## Remove build artifacts
	rm -rf bin

# --- Docker ---

db-up: ## Start local PostgreSQL (profile local-db) on 127.0.0.1:POSTGRES_PORT and wait for it
	$(COMPOSE) --profile local-db up -d --wait postgres

db-down: ## Stop local PostgreSQL, keeping its data
	$(COMPOSE) --profile local-db stop postgres

up: ## Build and start uptimer in Docker (external DB from .env)
	$(COMPOSE) up -d --build

up-local: ## Build and start uptimer together with local PostgreSQL
	$(COMPOSE) --profile local-db up -d --build

down: ## Stop and remove all containers (data volume is kept)
	$(COMPOSE) --profile local-db down

ps: ## Show container status
	$(COMPOSE) --profile local-db ps

logs: ## Follow logs, optionally SERVICE=uptimer|postgres
	$(COMPOSE) --profile local-db logs -f $(SERVICE)

psql: ## Open a psql shell in the local postgres container
	$(COMPOSE) --profile local-db exec postgres psql -U uptimer uptimer

image: ## Build the Docker image locally, IMAGE=uptimer:latest
	docker build --build-arg VERSION=$(GIT_VERSION) -t $(IMAGE) .

# --- Release ---

# Release version. If empty, the last tag is bumped by BUMP.
VERSION ?=
BUMP ?= patch
PUSH ?= 0

# Тег ставится на HEAD текущей ветки после make check. При грязном рабочем дереве нужно
# подтверждение: незакоммиченные изменения в тег не попадут.
# В аннотацию идут заголовки коммитов с прошлого тега, кроме коммитов слияния.
# По умолчанию тег создаётся локально. PUSH=1 сразу отправит его в origin, и CI опубликует образ
# ghcr.io/<owner>/uptimer с тегами X.Y.Z и X.Y.
.PHONY: release
release: check ## Создать релизный тег. Примеры: make release, make release BUMP=minor, make release VERSION=v1.1.0 PUSH=1
	@set -eu; \
	version='$(VERSION)'; \
	bump='$(BUMP)'; \
	push='$(PUSH)'; \
	semver='^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$$'; \
	case "$$push" in 0|1) ;; *) echo "PUSH: допустимы 0 или 1"; exit 1 ;; esac; \
	dirty=$$(git -c core.quotePath=false status --porcelain=v1 --untracked-files=no --ignore-submodules=untracked); \
	if [ -n "$$dirty" ]; then \
		echo "Рабочее дерево не чистое:"; \
		printf '%s\n' "$$dirty"; \
		echo "Незакоммиченные изменения в тег не попадут."; \
		printf 'Продолжить создание тега на HEAD? [y/N]: '; \
		answer=''; \
		if ! read -r answer; then echo "Создание тега отменено."; exit 1; fi; \
		case "$$answer" in \
			y|Y|yes|YES|д|Д|да|Да|ДА) ;; \
			*) echo "Создание тега отменено."; exit 1 ;; \
		esac; \
	fi; \
	branch=$$(git rev-parse --abbrev-ref HEAD); \
	last=$$(git describe --tags --abbrev=0 2>/dev/null || true); \
	if [ -n "$$last" ]; then range="$$last..HEAD"; else range="HEAD"; fi; \
	subjects=$$(git log --no-merges --reverse --format='- %s' "$$range"); \
	if [ -z "$$subjects" ]; then \
		echo "Новых коммитов с тега $${last:-нет} не найдено, релиз не нужен."; \
		exit 1; \
	fi; \
	if [ -z "$$version" ]; then \
		if [ -n "$$last" ] && ! echo "$$last" | grep -Eq "$$semver"; then \
			echo "Последний тег $$last не в формате vMAJOR.MINOR.PATCH. Задайте VERSION явно."; \
			exit 1; \
		fi; \
		core=$${last:-v0.0.0}; core=$${core#v}; \
		major=$${core%%.*}; rest=$${core#*.}; minor=$${rest%%.*}; patch=$${rest#*.}; \
		case "$$bump" in \
			major) major=$$((major + 1)); minor=0; patch=0 ;; \
			minor) minor=$$((minor + 1)); patch=0 ;; \
			patch) patch=$$((patch + 1)) ;; \
			*) echo "BUMP: допустимы major, minor, patch. Получено: $$bump"; exit 1 ;; \
		esac; \
		version="v$$major.$$minor.$$patch"; \
	fi; \
	if ! echo "$$version" | grep -Eq "$$semver"; then \
		echo "Версия должна быть вида vMAJOR.MINOR.PATCH. Получено: $$version"; \
		exit 1; \
	fi; \
	if git rev-parse -q --verify "refs/tags/$$version" >/dev/null; then \
		echo "Тег $$version уже существует."; \
		exit 1; \
	fi; \
	printf '%s\n\n%s\n' "$$version" "$$subjects" | git tag -a "$$version" -F -; \
	echo "Создан тег $$version на $$(git rev-parse --short HEAD), ветка $$branch."; \
	echo; \
	git tag -l --format='%(contents)' "$$version"; \
	echo; \
	if [ "$$push" = 1 ]; then \
		git push origin "$$version"; \
		echo "Тег отправлен, CI соберёт и опубликует образ."; \
	else \
		echo "Отправить (CI опубликует образ): git push origin $$version"; \
	fi
