.PHONY: help tools proto db-up db-down db-logs backend-build backend-test backend-vet \
        run-gateway run-market-data run-strategy dev-frontend dev

GOPATH_BIN := $(shell go env GOPATH)/bin
export PATH := $(GOPATH_BIN):$(HOME)/.local/bin:$(PATH)

PODMAN ?= podman
# docker.io 直连不可达时使用 daocloud 镜像源；有可用网络环境可改回 postgres:16-alpine
PG_IMAGE ?= docker.m.daocloud.io/library/postgres:16-alpine
PG_CONTAINER ?= stocker-postgres

help: ## 显示可用命令
	@grep -E '^[a-zA-Z_-]+:.*?## ' $(MAKEFILE_LIST) | awk 'BEGIN {FS = ":.*?## "}; {printf "  \033[36m%-16s\033[0m %s\n", $$1, $$2}'

tools: ## 安装 buf 与 protoc 插件（一次性）
	go install google.golang.org/protobuf/cmd/protoc-gen-go@latest
	go install google.golang.org/grpc/cmd/protoc-gen-go-grpc@latest
	GOBIN=$(HOME)/.local/bin go install github.com/bufbuild/buf/cmd/buf@latest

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

db-backup: ## 备份数据库到 backups/（建议定期执行）
	@mkdir -p backups
	$(PODMAN) exec $(PG_CONTAINER) pg_dump -U stocker -d stocker | gzip > backups/stocker-$$(date +%F).sql.gz
	@ls -lh backups/ | tail -1

db-logs: ## 查看 PostgreSQL 日志
	$(PODMAN) logs -f $(PG_CONTAINER)

backend-build: ## 编译后端
	cd backend && go build ./...

backend-test: ## 运行后端测试
	cd backend && go test ./...

backend-vet: ## go vet 后端
	cd backend && go vet ./...

run-gateway: ## 单独运行 gateway
	cd backend && go run ./cmd/gateway

run-market-data: ## 单独运行 market-data
	cd backend && go run ./cmd/market-data

run-strategy: ## 单独运行 strategy
	cd backend && go run ./cmd/strategy

dev-frontend: ## 单独运行前端
	cd frontend && npm run dev

image: ## 构建生产镜像（Go 三服务 + 前端静态托管）
	$(PODMAN) build -f backend/deploy/Dockerfile -t stocker:latest .

dev: db-up ## 一键启动全栈（数据库+三服务+前端），Ctrl-C 全部退出
	./scripts/dev.sh
