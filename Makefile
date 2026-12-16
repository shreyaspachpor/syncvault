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
# Repo path as Docker sees it (pwd -W gives C:/... under MSYS make; the MSYS2_ARG_CONV_EXCL stops /src being rewritten).
HOST_PWD := $(shell pwd -W 2>/dev/null || pwd)
# Client targets for `make build`: os/arch pairs.
PLATFORMS := windows/amd64 windows/arm64 darwin/amd64 darwin/arm64 linux/amd64 linux/arm64

.DEFAULT_GOAL := help
.PHONY: help dev dev-down server web proto proto-lint sqlc test lint build sim bench load tidy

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

sqlc: ## Generate server/internal/db from server/queries with sqlc (Docker)
	MSYS2_ARG_CONV_EXCL="*" docker run --rm -v "$(HOST_PWD)/server:/src" -w /src sqlc/sqlc:1.31.1 generate

# syncthing/notify is built without checkptr and without race instrumentation (that package only). checkptr rejects
# its Windows ReadDirectoryChangesW buffer casts, and the race detector flags its completion-port loop reading a
# grip that another watch is still setting up, an order the kernel guarantees but the detector cannot see.
test: ## Run all Go tests with the race detector
	go test -race "-gcflags=github.com/syncthing/notify=-d=checkptr=0 -race=false" $(GO_PKGS)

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

# Deterministic simulator (sim/). `make sim` runs SIM_SEEDS seeds from SIM_FROM; `make sim SEED=<n>` replays one
# seed exactly (add SIM_TRACE=1 for every call and the engines' logs). `make test` runs a quick 20.
# Target-specific: with the bare `export` above, global defaults would reach `make test` too.
sim: SIM_SEEDS ?= 1000
sim: SIM_FROM ?= 1
sim: ## Run the sync simulator (SEED=<n> to replay one seed)
	SEED=$(SEED) SIM_SEEDS=$(SIM_SEEDS) SIM_FROM=$(SIM_FROM) go test -count=1 -timeout 120m -run TestSeeds -v ./sim/

# Writes docs/bench/results.md (the README's numbers come from there). Needs Docker; SV_BENCH_MIB=<n> for a quicker run.
bench: ## Run chunking, delta-sync, dedup and compression benchmarks
	go test -run '^$$' -bench . ./pkg/...
	SV_BENCH=1 SV_BENCH_MIB=$(SV_BENCH_MIB) go test -count=1 -timeout 20m -run '^TestDeltaSyncBench$$' -v ./server/cmd/server
	@cat docs/bench/results.md

# k6 load test of the metadata RPCs against a running `make server` (spec: p95 under 100 ms at 200 req/s).
# Needs the k6 binary on PATH; K6_DURATION and K6_RATE override the defaults (60s, 200).
load: ## Run the k6 metadata load test
	k6 run -e DURATION=$(or $(K6_DURATION),60s) -e RATE=$(or $(K6_RATE),200) deploy/k6/metadata.js

tidy: ## go mod tidy in every module
	@set -e; for m in $(MODULES); do (cd $$m && go mod tidy); done

.PHONY: e2e
# Needs `make dev` and a free :8080 (stop `make server`). Builds and starts the API with a high
# login rate limit, runs Playwright (desktop + phone projects), then stops the API.
e2e: wasm ## Run Playwright end-to-end tests against a freshly built API server
	go build -o bin/ ./server/cmd/server
	@set -e; LOGIN_RATE_LIMIT_PER_MINUTE=1000 ./bin/server & pid=$$!; trap 'kill $$pid' EXIT; \
	for i in $$(seq 30); do curl -sf http://localhost:8080/healthz >/dev/null && break; sleep 1; done; \
	npm --prefix web run e2e

# TinyGo >= 0.45 (needs wasm-opt from binaryen on PATH). Conservative GC: BLAKE3 allocates per call,
# so -gc=leaking grew wasm memory ~128 MiB per GiB hashed; this stays flat at 16 MiB. -opt=2 over -opt=z:
# ~190 vs ~120 MiB/s chunk+hash in Node for +3 KB (22 KB module).
TINYGO_FLAGS := -target=wasm-unknown -opt=2 -no-debug -scheduler=none -gc=conservative
# zstd (pkg/compress) uses -gc=leaking: under the conservative GC, klauspost's per-call allocations
# caused multi-second pauses. Memory grows ~15 MiB per 4 MiB chunk, so web/src/chunker/zstd.ts swaps
# in a fresh instance past 256 MiB. -opt=z: 229 KB (~110 KB gzipped).
ZSTD_FLAGS := -target=wasm-unknown -opt=z -no-debug -scheduler=none -gc=leaking

.PHONY: wasm test-wasm
wasm: ## Build pkg/chunker and pkg/compress to WebAssembly with TinyGo (web/public/*.wasm)
	tinygo build $(TINYGO_FLAGS) -o web/public/chunker.wasm ./pkg/wasm
	tinygo build $(ZSTD_FLAGS) -o web/public/zstd.wasm ./pkg/wasm/zstd
	@wc -c web/public/chunker.wasm web/public/zstd.wasm | head -2

test-wasm: wasm ## Check the WASM chunker and zstd against the Go golden vectors
	npm --prefix web run test:wasm
