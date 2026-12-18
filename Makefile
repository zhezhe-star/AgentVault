.PHONY: build test vet fmt lint run deploy serve-dev stop-dev

# The current branch guards the production path: only the main checkout may
# replace the live proxy on PROD_PORT. Dev worktrees must test against
# DEV_PORT with their own data dir (serve-dev), never against production.
BRANCH    := $(shell git branch --show-current)
PROD_PORT := 8787
DEV_PORT  := 8788
PROD_HOME := $(HOME)/.config/agentvault
DEV_HOME  := $(HOME)/.config/agentvault-dev

build:
	go build -o bin/agentvault ./cmd/agentvault

test:
	go test ./...

vet:
	go vet ./...

fmt:
	gofmt -w .

lint: fmt vet test

run: build
	./bin/agentvault --help

# Production upgrade — main branch only. Build is a prerequisite, so a
# failed build aborts before the running proxy is ever touched. The CLI
# deploy command (internal/deploy) starts the replacement beside the live
# instance over SO_REUSEPORT, probes readiness (200ms interval, 10s cap),
# then signals the old process and returns: the old instance closes its
# listener at once and finishes its in-flight requests in the background
# (bounded by its own --shutdown-timeout), so this target's last two steps
# run immediately; `agentvault deploy --wait-drain` waits for the old
# instance to exit instead. If the handoff bind fails (first upgrade from
# a pre-REUSEPORT binary) it falls back to stop→start, and every failure
# path restores the previous binary from bin/agentvault.prev.
# The proxy's start arguments come from scripts/serve.args — the single
# source shared with the watchdog rescue (scripts/watchdog.sh).
SERVE_ARGS := scripts/serve.args
deploy: build
	@if [ "$(BRANCH)" != "main" ]; then \
		echo "==> 拒绝部署:生产升级只允许在 main 分支(当前: $(BRANCH));开发分支请用 make serve-dev (端口 $(DEV_PORT))" >&2; \
		exit 1; \
	fi
	@if [ ! -f bin/agentvault.prev ]; then cp bin/agentvault bin/agentvault.prev; fi
	@./bin/agentvault deploy --serve-args $(SERVE_ARGS) --prev-bin bin/agentvault.prev
	@cp bin/agentvault bin/agentvault.prev
	@./bin/agentvault status

# Dev instance — test port with an isolated data dir (own pid file and DB
# copy; keychain secrets are namespaced globally and resolve in both). Safe
# to run from any worktree; it never touches the production proxy.
serve-dev: build
	@mkdir -p $(DEV_HOME)
	@if [ ! -f $(DEV_HOME)/agentvault.db ]; then \
		sqlite3 $(PROD_HOME)/agentvault.db ".backup '$(DEV_HOME)/agentvault.db'"; \
		echo "==> 已从生产库播种开发实例 DB(钥匙链全局共享,key 无需重录)"; \
	fi
	@AGENTVAULT_HOME=$(DEV_HOME) ./bin/agentvault serve --addr 127.0.0.1:$(DEV_PORT) --daemon

stop-dev:
	@kill $$(cat $(DEV_HOME)/proxy.pid) 2>/dev/null || true
	@rm -f $(DEV_HOME)/proxy.pid

# --- Fallback proxy (isolated module) -----------------------------------
# The DeepSeek fallback lives in fallback/ as its own Go module with its
# own binary, launchd label (com.agentvault.fallback) and data dir. These
# targets never touch the main proxy: no shared pid file, no shared port,
# no shared deploy path.

.PHONY: fallback-build fallback-test fallback-install fallback-uninstall

# fallback is its own Go module: it cannot be built from the root module's
# package path (github.com/zhezhe-star/AgentVault/fallback), so build from
# inside the module directory.
fallback-build:
	cd fallback && go build -o ../bin/agentvault-fallback .

fallback-test:
	cd fallback && go vet ./... && go test ./...

fallback-install: fallback-build
	./fallback/install.sh

fallback-uninstall:
	./fallback/uninstall.sh
