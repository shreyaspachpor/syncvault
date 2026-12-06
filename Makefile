# SyncVault developer commands. Run `make help` for the list.
# Windows: run MSYS2's make (C:\msys64\usr\bin\make.exe) from PowerShell or an MSYS2 shell, with
# C:\msys64\usr\bin on PATH. Not from Git Bash: its msys runtime clashes with MSYS2's and drops TMP/TEMP.

-include .env
export

MODULES  := pkg server client sim
GO_PKGS  := $(foreach m,$(MODULES),./$(m)/...)
# Called through node, not the .bin shim, so it also works from PowerShell.
BUF      := node web/node_modules/@bufbuild/buf/bin/buf
COMPOSE  := docker compose -f deploy/docker-compose.yml
# Client targets for `make build`: os/arch pairs.
PLATFORMS := windows/amd64 windows/arm64 darwin/amd64 darwin/arm64 linux/amd64 linux/arm64

.DEFAULT_GOAL := help
.PHONY: help dev dev-down server web proto proto-lint test lint build sim bench tidy

help: ## List targets
	@grep -E '^[a-z-]+:.*## ' $(MAKEFILE_LIST) | awk -F':.*## ' '{printf "  %-11s %s\n", $$1, $$2}'

dev: ## Start Postgres, SeaweedFS, Valkey, Prometheus, Grafana (creates .env from .env.example if missing)
	@test -f .env || cp .env.example .env
	$(COMPOSE) --env-file .env up -d --wait

dev-down: ## Stop the dev stack (volumes are kept)
	$(COMPOSE) down

server: ## Run the API server on :8080 with hot reload (air)
	cd server && go tool air -c .air.toml

web: ## Run the Vite dev server on :5173 with HMR
	npm --prefix web run dev

proto: ## Generate Go and TS code from pkg/proto with buf
	$(BUF) generate

proto-lint: ## Lint the .proto files
	$(BUF) lint

test: ## Run all Go tests with the race detector
	go test -race $(GO_PKGS)

lint: proto-lint ## golangci-lint per module, buf lint, ESLint, Prettier
	@set -e; for m in $(MODULES); do echo "golangci-lint $$m"; (cd $$m && golangci-lint run ./...); done
	npm --prefix web run lint
	npm --prefix web run format:check

build: ## Build the server, the client for every platform, and the web app into bin/ and web/dist
	go build -o bin/ ./server/cmd/server
	@set -e; for p in $(PLATFORMS); do \
		os=$${p%/*}; arch=$${p#*/}; ext=; [ $$os = windows ] && ext=.exe; \
		echo "client $$os/$$arch"; \
		CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch go build -o bin/syncvault-$$os-$$arch$$ext ./client/cmd/syncvault; \
	done
	npm --prefix web run build

# The deterministic simulator lands in CP7; until then this runs the (empty) sim package. Replay: make sim SEED=<n>.
sim: ## Run the sync simulator (SEED=<n> to replay one seed)
	SEED=$(SEED) go test -count=1 -run . ./sim/...

bench: ## Run chunking and delta-sync benchmarks
	go test -run '^$$' -bench . ./pkg/...

tidy: ## go mod tidy in every module
	@set -e; for m in $(MODULES); do (cd $$m && go mod tidy); done

# TinyGo >= 0.45 (needs wasm-opt from binaryen on PATH). Conservative GC: BLAKE3 allocates per call,
# so -gc=leaking grew wasm memory ~128 MiB per GiB hashed; this stays flat at 16 MiB. -opt=2 over -opt=z:
# ~190 vs ~120 MiB/s chunk+hash in Node for +3 KB (22 KB module).
TINYGO_FLAGS := -target=wasm-unknown -opt=2 -no-debug -scheduler=none -gc=conservative

.PHONY: wasm test-wasm
wasm: ## Build pkg/chunker to WebAssembly with TinyGo (web/public/chunker.wasm)
	tinygo build $(TINYGO_FLAGS) -o web/public/chunker.wasm ./pkg/wasm
	@wc -c < web/public/chunker.wasm | awk '{printf "chunker.wasm: %d bytes\n", $$1}'

test-wasm: wasm ## Check the WASM chunker against the Go golden vectors
	npm --prefix web run test:wasm
