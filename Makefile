.PHONY: help tools proto db-up db-down db-backup db-logs backend-build backend-test backend-vet \
        backend-fmt backend-fmt-check backend-lint frontend-build desktop-typecheck check \
        init-pki run-gateway run-market-data run-strategy dev-frontend dev image

GOPATH_BIN := $(shell go env GOPATH)/bin
export PATH := $(GOPATH_BIN):$(HOME)/.local/bin:$(PATH)

PODMAN ?= podman
# docker.io 直连不可达时使用 daocloud 镜像源；有可用网络环境可改回 postgres:16-alpine
PG_IMAGE ?= docker.m.daocloud.io/library/postgres:16-alpine
PG_CONTAINER ?= stocker-postgres

help: ## 显示可用命令
	@grep -E '^[a-zA-Z_-]+:.*?## ' $(MAKEFILE_LIST) | awk 'BEGIN {FS = ":.*?## "}; {printf "  \033[36m%-16s\033[0m %s\n", $$1, $$2}'

tools: ## 安装 buf、protoc 插件与 staticcheck（一次性）
	go install google.golang.org/protobuf/cmd/protoc-gen-go@latest
	go install google.golang.org/grpc/cmd/protoc-gen-go-grpc@latest
	GOBIN=$(HOME)/.local/bin go install github.com/bufbuild/buf/cmd/buf@latest
	go install honnef.co/go/tools/cmd/staticcheck@latest

proto: ## 生成 gRPC 代码（修改 proto 后执行）
	cd backend && buf lint && buf generate

PG_VOLUME ?= stocker-pgdata

db-up: ## 启动本地 PostgreSQL（命名卷持久化，幂等）
	@$(PODMAN) inspect $(PG_CONTAINER) >/dev/null 2>&1 && $(PODMAN) start $(PG_CONTAINER) || \
	$(PODMAN) run -d --name $(PG_CONTAINER) \
		-e POSTGRES_USER=stocker -e POSTGRES_PASSWORD=stocker -e POSTGRES_DB=stocker \
		-v $(PG_VOLUME):/var/lib/postgresql/data \
		-p 5432:5432 $(PG_IMAGE)

db-down: ## 停止本地 PostgreSQL
	@$(PODMAN) stop $(PG_CONTAINER) 2>/dev/null || true

DB_BACKUP_KEEP ?= 14  # 本地备份保留份数

db-backup: ## 备份数据库到 backups/，保留最近 DB_BACKUP_KEEP 份（脚本 scripts/db-backup.sh 可直接放进 crontab）
	PG_CONTAINER=$(PG_CONTAINER) ./scripts/db-backup.sh $(DB_BACKUP_KEEP)

db-logs: ## 查看 PostgreSQL 日志
	$(PODMAN) logs -f $(PG_CONTAINER)

backend-build: ## 编译后端
	cd backend && go build ./...

# -p 1：设置 STOCKER_TEST_DATABASE_URL 时连库测试会在同一张表上互等锁，不能并行跑；未设置时连库测试自动跳过。
# 连库测试在空库上也能跑：读交易日历 / 日线 / 股票的用例在库里没有这些数据时会补一份最小的夹具。
backend-test: ## 运行后端测试（设了 STOCKER_TEST_DATABASE_URL 时连库测试一并运行，空库即可）
	cd backend && go test -p 1 ./...

backend-vet: ## go vet 后端
	cd backend && go vet ./...

backend-fmt: ## 用 gofmt 格式化后端代码
	cd backend && gofmt -w .

backend-fmt-check: ## 只检查后端代码格式，不改动文件
	@cd backend && out=$$(gofmt -l .) && if [ -n "$$out" ]; then echo "以下文件未经 gofmt 格式化（make backend-fmt 可修复）："; echo "$$out"; exit 1; fi

backend-lint: ## 后端静态检查（staticcheck；未安装时先执行 make tools）
	@command -v staticcheck >/dev/null || { echo "未找到 staticcheck：先执行 make tools"; exit 1; }
	cd backend && staticcheck ./...

frontend-build: ## 构建前端（TypeScript 类型检查 + 打包）
	cd frontend && npm run build

desktop-typecheck: ## 桌面版主进程代码的 TypeScript 类型检查
	cd desktop && npm run typecheck

check: backend-fmt-check backend-vet backend-lint backend-build backend-test frontend-build desktop-typecheck ## 提交前检查：格式、vet、staticcheck、编译、后端测试、前端构建、桌面版类型检查
	python3 -m unittest discover -s scripts -p 'test_*.py'

init-pki:
	cd backend && go run ./cmd/gateway -init-pki

run-gateway: init-pki ## 单独运行 gateway
	cd backend && go run ./cmd/gateway

run-market-data: init-pki ## 单独运行 market-data
	cd backend && go run ./cmd/market-data

run-strategy: init-pki ## 单独运行 strategy
	cd backend && go run ./cmd/strategy

dev-frontend: ## 单独运行前端
	cd frontend && npm run dev

image: ## 构建生产镜像（Go 三服务 + 前端静态托管）
	$(PODMAN) build -f backend/deploy/Dockerfile -t stocker:latest .

dev: db-up ## 一键启动全栈（数据库+三服务+前端），Ctrl-C 全部退出
	./scripts/dev.sh

# ---- 桌面版（desktop/：Electron 外壳 + Go 三服务 + 内嵌 PostgreSQL），详见 docs/desktop.md ----
.PHONY: desktop desktop-all desktop-win desktop-dev desktop-smoke desktop-clean
# 在 Linux / macOS 上出 Windows 安装包时，electron-builder 需要在 wine 里运行，放进官方构建镜像：
# docker.io 直连不可达时用 daocloud 镜像源（同 PG_IMAGE）
WINE_BUILDER_IMAGE ?= docker.m.daocloud.io/electronuserland/builder:wine
desktop-deps = [ -d desktop/node_modules ] || (cd desktop && npm ci --no-audit --no-fund)

desktop: ## 打包当前平台的桌面安装包（desktop/release/）
	@$(desktop-deps)
	cd desktop && npm run dist

desktop-all: ## 三平台安装包：Windows NSIS、Linux deb+rpm、macOS zip（在 Mac 上构建时另有 dmg）
	@$(desktop-deps)
	cd desktop && npm run dist all

desktop-win: ## 出 Windows 安装包：放进 wine 容器里跑 electron-builder（需 podman 或 docker）
	@$(desktop-deps)
	cd desktop && STOCKER_BUILDER_IMAGE=$(WINE_BUILDER_IMAGE) npm run dist win

desktop-dev: ## 运行开发态桌面版（先构建前端与当前平台的后端资源）
	@$(desktop-deps)
	cd desktop && npm run prepare:web && npm run prepare:backend && npm start

desktop-smoke: ## 用打包后的应用实跑一次（建库→起服务→渲染页面→调接口→退出）；无显示环境加 STOCKER_SMOKE_HEADLESS=1
	cd desktop && node scripts/smoke.mjs --app release/linux-unpacked/Stocker

desktop-clean: ## 清理桌面版构建产物与缓存
	rm -rf desktop/release desktop/resources desktop/dist desktop/.cache
