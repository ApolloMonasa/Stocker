# Stocker 全栈镜像：Go 三服务 + 前端静态文件（gateway 托管）。
# 在仓库根目录构建（上下文为仓库根）：
#   podman build -f backend/deploy/Dockerfile -t stocker:latest .
# 基础镜像源可按网络环境覆盖（默认国内 daocloud；海外/畅通网络用官方 docker.io）：
#   podman build --build-arg REGISTRY_MIRROR=library -t stocker:latest .        # docker.io
#   podman build --build-arg REGISTRY_MIRROR=docker.1ms.run/library -t stocker . # 其它镜像源
# 单镜像多角色：compose 通过 command 指定服务入口。

# ---- Stage 1: Go 编译 ----
ARG REGISTRY_MIRROR=docker.m.daocloud.io/library
FROM ${REGISTRY_MIRROR}/golang:1.26-alpine AS go-build
ARG GOPROXY=https://goproxy.cn,direct
ENV CGO_ENABLED=0 GOOS=linux
WORKDIR /src
COPY backend/go.mod backend/go.sum ./
RUN go mod download
COPY backend/ ./
RUN go build -ldflags="-s -w" -o /out/market-data ./cmd/market-data \
 && go build -ldflags="-s -w" -o /out/strategy ./cmd/strategy \
 && go build -ldflags="-s -w" -o /out/gateway ./cmd/gateway

# ---- Stage 2: 前端构建 ----
FROM ${REGISTRY_MIRROR}/node:22-alpine AS web-build
ARG NPM_REGISTRY=https://registry.npmmirror.com
WORKDIR /web
COPY frontend/package.json frontend/package-lock.json ./
RUN npm config set registry $NPM_REGISTRY && npm ci
COPY frontend/ ./
RUN npm run build

# ---- Stage 3: 运行镜像 ----
FROM ${REGISTRY_MIRROR}/alpine:3.20
RUN apk add --no-cache ca-certificates tzdata && \
    cp /usr/share/zoneinfo/Asia/Shanghai /etc/localtime && \
    echo "Asia/Shanghai" > /etc/timezone && \
    adduser -D -u 10001 stocker
WORKDIR /app
RUN mkdir -p /app/data/providers && chown 10001 /app/data/providers && chmod 700 /app/data/providers
COPY --from=go-build /out/ /app/bin/
COPY --from=web-build /web/dist/ /app/web/
USER stocker
ENV GATEWAY_STATIC_DIR=/app/web \
    GATEWAY_HTTP_ADDR=:8080 \
    MARKET_DATA_GRPC_ADDR=:9091 \
    STRATEGY_GRPC_ADDR=:9092
EXPOSE 8080
# 默认启动 gateway（含静态托管）；compose 中用 command 覆盖为其他服务
ENTRYPOINT ["/app/bin/gateway"]
