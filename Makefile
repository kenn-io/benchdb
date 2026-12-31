# BenchDB: Go backend + Svelte SPA + generated Go and TypeScript clients.
#
# The legacy Flask/Python application and old Python client packages are deleted
# from the maintained implementation. Active developer and CI targets below use
# the Go server, embedded SPA, generated clients, and Zensical docs.

export CGO_ENABLED := 1
export BENCHDB_DUCKDB_EXTENSION_DIR ?= $(CURDIR)/.cache/duckdb/extensions

# Compile without absolute source paths so every checkout and worktree shares
# one Go build cache instead of each compiling its own copy of every package.
# Read `go env` first so flags saved with `go env -w GOFLAGS=...` survive the
# export. GOFLAGS=-trimpath=false opts out. Debuggers need a source mapping:
# docs/site/contributing.md#debugging-trimmed-builds.
ifeq ($(origin GOFLAGS),undefined)
GOFLAGS := $(shell go env GOFLAGS)
endif
ifeq ($(filter -trimpath -trimpath=%,$(GOFLAGS)),)
override GOFLAGS += -trimpath
endif
export GOFLAGS

# Build the public documentation site locally. Zensical reads zensical.toml and
# writes the rendered reference under ./site/docs. The version is pinned in
# requirements-docs.txt and reused by CI.
ZENSICAL_VERSION := $(shell sed -n 's/^zensical==//p' requirements-docs.txt)
ZENSICAL ?= uvx --from zensical==$(ZENSICAL_VERSION) zensical
VERCEL ?= vercel
# Docs and site steps print one line each; set VERBOSE=1 to see their output.
STEP := ./scripts/run_step.sh
DOCS_PY := env PYTHONDONTWRITEBYTECODE=1 uv run --quiet --with tomli python -B

.PHONY: check-zensical-version
check-zensical-version:
	@test -n "$(ZENSICAL_VERSION)" || { echo 'requirements-docs.txt must pin zensical with zensical==<version>'; exit 1; }
	@$(STEP) "zensical $(ZENSICAL_VERSION)" sh -c '\
		actual="$$($(DOWNLOAD_RETRY) $(ZENSICAL) --version)" || exit $$?; \
		if [ "$$actual" != "$(ZENSICAL_VERSION)" ]; then \
			echo "expected zensical $(ZENSICAL_VERSION), got $$actual"; \
			exit 1; \
		fi'

.PHONY: docs-python
docs-python:
	@$(STEP) "docs Python" $(DOWNLOAD_RETRY) $(DOCS_PY) -c 'pass'

.PHONY: docs-frontmatter
docs-frontmatter:
	@bash scripts/check_docs_frontmatter.sh

.PHONY: docs-link-check
docs-link-check: docs-python
	@$(STEP) "docs checker tests" $(DOCS_PY) -m unittest \
		scripts.test_docs_links scripts.test_docs_rendered_assets scripts.test_build_docs_site
	@$(STEP) --summary "docs links" $(DOCS_PY) scripts/docs_links.py

.PHONY: docs-assets
docs-assets:
	@$(STEP) --summary "product screenshot" ./scripts/sync_docs_assets.sh

.PHONY: docs-screenshot-assets
docs-screenshot-assets:
	@$(STEP) --summary "dashboard screenshots" ./scripts/sync_docs_screenshots.sh

.PHONY: build-docs
build-docs: check-zensical-version docs-link-check docs-assets docs-screenshot-assets

.PHONY: build-docs-ci
build-docs-ci: check-zensical-version docs-link-check docs-screenshots-check docs-assets

build-docs build-docs-ci:
	@$(STEP) "build site" sh -c '\
		rm -rf site && \
		$(ZENSICAL) build && \
		$(DOCS_PY) scripts/build_docs_site.py && \
		$(DOCS_PY) scripts/docs_rendered_assets.py docs/site/assets site/docs/assets'
	@echo 'Site built at site/index.html'

.PHONY: docs-serve
docs-serve: build-docs
	python3 -m http.server 8000 --directory site

.PHONY: site-build
site-build: build-docs
	@$(STEP) --summary "Vercel output" ./scripts/build_vercel_output.sh

.PHONY: site-deploy
site-deploy: site-build
	@echo "Deploying to Vercel..."
	@$(VERCEL) deploy --prebuilt --prod

.PHONY: docs-screenshots
docs-screenshots:
	./scripts/capture_docs_screenshots.sh

.PHONY: docs-screenshots-check
docs-screenshots-check:
	@$(STEP) --summary "dashboard screenshot checks" bash ./scripts/check_docs_screenshots.sh

.PHONY: clean-local
clean-local:
	rm -rf bin site .cache web/node_modules web/playwright-report web/test-results
	find . -type d \( -name "__pycache__" -o -name ".pytest_cache" -o -name ".ruff_cache" \) -prune -exec rm -rf {} +
	@if [ -d web/dist ]; then find web/dist -mindepth 1 ! -name .gitkeep -exec rm -rf {} +; fi
	@if command -v go >/dev/null 2>&1; then go clean -cache; fi
	echo 'clean-local: removed generated local artifacts'


# The version string representing the current checkout / working directory. The
# default `dev` suffix represents a local dev environment. Override
# CHECKOUT_VERSION_STRING with a different suffix (e.g. `ci`) in the CI
# environment so that the version string attached to build artifacts reveals
# the environment that the build artifact was created in.
export CHECKOUT_VERSION_STRING ?= $(shell git rev-parse --short=9 HEAD)-dev
DOCKER_REPO_ORG ?= benchdb
CONTAINER_IMAGE_SPEC=$(DOCKER_REPO_ORG)/benchdb:$(CHECKOUT_VERSION_STRING)


.PHONY: build-benchdb-container-image
build-benchdb-container-image:
	docker build . -f Dockerfile.server --build-arg BENCHDB_REVISION=$(shell git rev-parse HEAD) -t ${CONTAINER_IMAGE_SPEC}
	echo "Size of docker image:"
	docker images --format "{{.Size}}" ${CONTAINER_IMAGE_SPEC}
	# docker push ${CONTAINER_IMAGE_SPEC}


.PHONY: go-deploy-manifest-check
go-deploy-manifest-check:
	scripts/check_go_deploy_manifests.sh

# Bring up only the ephemeral dev Postgres for local work against the schema.
.PHONY: dev-db
dev-db:
	docker compose -p benchdb_backend_dev -f docker-compose.backend-dev.yml up -d db

SERVER_COMPOSE := docker compose -p benchdb_server -f docker-compose.server.yml
SERVER_CONTAINER_SMOKE_HOST_PORT ?= 127.0.0.1:18080
SERVER_CONTAINER_SMOKE_URL ?= http://127.0.0.1:18080

.PHONY: server-container-build
server-container-build:
	$(DOWNLOAD_RETRY) $(SERVER_COMPOSE) build server

.PHONY: server-container-up
server-container-up: server-container-build
	$(SERVER_COMPOSE) up --no-build --wait --detach

.PHONY: server-container-down
server-container-down:
	$(SERVER_COMPOSE) down -v --remove-orphans

# Load the image's packaged DuckDB extensions with networking disabled.
.PHONY: server-image-extension-check
server-image-extension-check: server-container-build
	docker build --file Dockerfile.server --target extension-check .

.PHONY: server-container-smoke
server-container-smoke: server-container-build
	@set -e; \
	trap 'status=$$?; if [ $$status -ne 0 ]; then $(SERVER_COMPOSE) logs --since 30m; fi; $(SERVER_COMPOSE) down -v --remove-orphans >/dev/null 2>&1 || true; exit $$status' EXIT; \
	$(SERVER_COMPOSE) down -v --remove-orphans; \
	DCOMP_BENCHDB_SERVER_HOST_PORT="$(SERVER_CONTAINER_SMOKE_HOST_PORT)" $(SERVER_COMPOSE) up --no-build --wait --detach; \
	curl -fsS "$(SERVER_CONTAINER_SMOKE_URL)/api/ping" >/dev/null; \
	curl -fsS "$(SERVER_CONTAINER_SMOKE_URL)/metrics" | grep -F "benchdb_up 1" >/dev/null; \
	curl -fsS "$(SERVER_CONTAINER_SMOKE_URL)/docs" >/dev/null; \
	curl -fsS "$(SERVER_CONTAINER_SMOKE_URL)/" >/dev/null

# Run the backend dev loop: persistent dev Postgres + benchdb serve (applies
# the schema if missing, seeds deterministic demo data, serves the API). Ctrl-C
# stops the server; the db keeps running. Re-runnable.
.PHONY: dev
dev:
	scripts/dev.sh

# Stop the backend dev Postgres. For a full reset, see docs/site/contributing.md;
# the database and archive must be reset together.
.PHONY: dev-down
dev-down:
	docker compose -p benchdb_backend_dev -f docker-compose.backend-dev.yml down

# Regenerate the typed Go data layer from numbered migrations + query/*.sql.
.PHONY: sqlc
sqlc:
	sqlc generate

# Generated-code drift gate (CI + local): fail if the sqlc output is stale.
.PHONY: sqlc-check
sqlc-check:
	sqlc diff

.PHONY: migration-history-check
migration-history-check:
	go run ./tools/migrationhistorycheck

# Go backend tooling. These operate on the Go module (cmd/ + internal/).
# `go-lint` fixes in place; `go-lint-ci` is check-only.
.PHONY: go-fmt
go-fmt:
	gofmt -w cmd internal tools

# fastgcl builds custom-gcl: golangci-lint with the plugins in .custom-gcl.yml and a
# faster engine. Each fastgcl release supports exactly one golangci-lint version,
# so update both together.
FASTGCL_VERSION := v0.0.6

# The host's suffix, not GOEXE: CI's Windows lint pass sets GOOS=windows on Linux.
CUSTOM_GCL := .cache/golangci-lint/custom-gcl$(if $(filter Windows_NT,$(OS)),.exe)

# This file pins fastgcl.
$(CUSTOM_GCL): .custom-gcl.yml Makefile
	GOOS= GOARCH= $(DOWNLOAD_RETRY) go run go.kenn.io/fastgcl@$(FASTGCL_VERSION) -destination .cache/golangci-lint -name custom-gcl

.PHONY: go-lint
go-lint: $(CUSTOM_GCL)
	$(CUSTOM_GCL) run --fix ./...

.PHONY: go-lint-ci
go-lint-ci: $(CUSTOM_GCL)
	$(CUSTOM_GCL) run ./...

.PHONY: huma-check
huma-check: lint-workflow-retries
	go run go.kenn.io/kit/cmd/huma-check@v0.82.0 ./...

.PHONY: go-vet
go-vet:
	go vet ./...

# Full Go suite. Postgres-backed tests use testcontainers and skip when Docker
# is unavailable. The archive package alone took up to 20 minutes on a
# loaded host, so the limit is 30 minutes.
.PHONY: go-test
go-test: duckdb-extensions
	go test $(GO_TEST_FLAGS) -shuffle=on -timeout 30m ./...

# Fast Go tests: -short skips the Postgres-backed tests (no Docker needed).
.PHONY: go-test-short
go-test-short: duckdb-extensions
	go test -short -shuffle=on ./...

# Codegen pipeline: huma -> OpenAPI -> typed clients. The Go structs are the
# source of truth; scripts/openapi_emit.go emits the spec without compiling
# generated-client-dependent CLI commands, and
# api/openapi.yaml is the reviewed, checked-in contract artifact. Clients are
# generated FROM that artifact. api/openapi-3.0.yaml is an optional downgrade of the same
# document for tools that still require OpenAPI 3.0.
# `make codegen-check` regenerates everything and fails on any diff, proving the
# artifacts match the server and the clients match the artifacts.
CODEGEN_PATHS := api/openapi.yaml api/openapi-3.0.yaml web/src/lib/api sdk/go/benchdb/client.gen.go
# renovate: datasource=go depName=github.com/doordash-oss/oapi-codegen-dd/v3
OAPI_CODEGEN_VERSION := v3.76.5

.PHONY: openapi
openapi:
	go run ./scripts/openapi_emit.go > api/openapi.yaml
	go run ./scripts/openapi_emit.go --downgrade > api/openapi-3.0.yaml

# TypeScript client: Orval generates typed operations and models.
.PHONY: codegen-ts
codegen-ts:
	cd web && $(DOWNLOAD_RETRY) bun install --frozen-lockfile
	cd web && bun run codegen

# Go client: oapi-codegen-dd generates operations and models from OpenAPI 3.1.
# Run `go mod tidy` after changing the spec.
.PHONY: codegen-go
codegen-go:
	$(DOWNLOAD_RETRY) go run github.com/doordash-oss/oapi-codegen-dd/v3/cmd/oapi-codegen@$(OAPI_CODEGEN_VERSION) \
		-config sdk/go/benchdb/oapi-codegen.yaml api/openapi.yaml

.PHONY: codegen
codegen: openapi codegen-ts codegen-go

# Drift gate: regenerate the spec and all clients, then fail if anything in the
# codegen paths changed (modified or newly generated). Proves the artifact
# matches the server and the clients match the artifact.
.PHONY: codegen-check
codegen-check: codegen
	@if [ -n "$$(git status --porcelain -- $(CODEGEN_PATHS))" ]; then \
		echo "codegen drift: run 'make codegen' and commit the result:"; \
		git status --porcelain -- $(CODEGEN_PATHS); \
		exit 1; \
	fi
	@echo "codegen-check: clean"

# web-build compiles the SPA into web/dist with Bun. Vite empties web/dist on
# each build, deleting the tracked .gitkeep embed placeholder, so we restore it
# whether the build succeeds or fails -- a failed build would otherwise leave
# the placeholder deleted and break the Go embed until restored by hand. The
# build's exit status is preserved so a failed web build still fails the target.
.PHONY: web-build
web-build:
	cd web && $(DOWNLOAD_RETRY) bun install --frozen-lockfile
	cd web && bun run build; status=$$?; git -C "$(CURDIR)" checkout -- web/dist/.gitkeep; exit $$status

.PHONY: duckdb-extensions
duckdb-extensions:
	$(DOWNLOAD_RETRY) scripts/install_duckdb_extensions.sh "$(BENCHDB_DUCKDB_EXTENSION_DIR)"

.PHONY: build
build: web-build duckdb-extensions
	go build -o bin/benchdb ./cmd/benchdb

# e2e runs the keystone end-to-end check: boots the built server + ephemeral
# seeded Postgres, submits via the CLI, and runs the Playwright checks. Opt-in
# and Docker-required (no graceful skip); CI placement is 5zh0.
.PHONY: e2e
e2e:
	./scripts/e2e.sh

# Workflow actions run at the commits in .github/workflows/actions.lock,
# including actions that other actions call. The organization requires
# SHA-pinned actions, and the lockfile is what satisfies that for nested refs.
# The version comes from constraints.ghActionsLock in renovate.json.
# Renovate uses the same version when it regenerates the lockfile after
# bumping an action.
GH_ACTIONS_LOCK_VERSION ?= $(shell sed -nE "s/^[[:space:]]*\"?ghActionsLock\"?:[[:space:]]*[\"']([^\"']*)[\"'].*/\1/p" renovate.json)

.PHONY: gh-actions-lock-install actions-lock actions-lock-check-local actions-lock-check

gh-actions-lock-install:
	@test -n "$(GH_ACTIONS_LOCK_VERSION)" || { echo "constraints.ghActionsLock is missing from renovate.json" >&2; exit 1; }
	@if [ "$$(gh actions-lock --version 2>/dev/null)" != "actions-lock version $(GH_ACTIONS_LOCK_VERSION)" ]; then \
		gh extension remove actions-lock >/dev/null 2>&1 || true; \
		gh extension install github/gh-actions-lock --pin $(GH_ACTIONS_LOCK_VERSION); \
	fi

# Lock every workflow action after adding or bumping a `uses:` line
actions-lock: gh-actions-lock-install
	gh actions-lock --no-interactive

# Offline check that every workflow action has a lockfile entry
actions-lock-check-local: gh-actions-lock-install
	gh actions-lock --verify-local

# Network check that the lockfile is complete and every locked commit is still valid
actions-lock-check: gh-actions-lock-install
	gh actions-lock --verify

.PHONY: lint-workflow-retries
lint-workflow-retries:
	CGO_ENABLED=0 GOOS= GOARCH= go run go.kenn.io/kit/cmd/kennlint@v0.47.3 workflow-retries
