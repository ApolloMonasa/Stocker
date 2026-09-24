# Stocker — 个人 A 股量化面板

基于公开免费行情数据接口的 A 股周度荐股系统：**只做分析与推荐，不接入任何交易接口**。每周生成推荐列表，由本人手动下单。

## 架构

Go 微服务 ×3 + React 前端（monorepo），服务间 gRPC，PostgreSQL 存储：

| 组件 | 端口 | 职责 |
|---|---|---|
| gateway | :8080 (HTTP) | 对外 REST API、CORS、鉴权桩（预留账户体系）、托管前端 |
| market-data | :9091 (gRPC) | 东财/新浪公开接口抓取：股票列表、日K、指数、财务指标 |
| strategy | :9092 (gRPC) | 多因子打分、周度推荐、绩效跟踪、回测 |
| frontend | :5173 (dev) | Vite + React 18 + TS + Ant Design 5 暗色主题 |
| postgres | :5432 | 唯一存储 |

数据口径（复权、财务公告日对齐、撮合规则）见 `docs/data-conventions.md`。

## 快速开始

依赖：Go 1.23+、Node 20+、podman 或 docker。

```bash
make tools        # 一次性：安装 buf 与 protoc 插件
make dev          # 启动 PostgreSQL + 三服务 + 前端，Ctrl-C 全部退出
```

浏览器打开 http://localhost:5173 ；健康检查 http://localhost:8080/healthz 。

## 常用命令

```bash
make proto          # 修改 proto 后重新生成代码
make backend-test   # 后端测试
make backend-build  # 编译
make db-up / db-down
```

环境变量见 `.env.example`（全部有默认值，可不配置）。

## 部署到云服务器

```bash
make image                                            # 构建全栈镜像
podman-compose -f backend/deploy/docker-compose.prod.yml --env-file .env up -d
```

完整步骤（冷启动数据回填、备份、升级）见 `docs/deploy.md`；数据口径（复权/公告日/撮合）见 `docs/data-conventions.md`。

## 目录

```
backend/    Go 微服务（cmd/ 入口、internal/ 服务实现、pkg/ 共享库、deploy/ 编排与迁移）
frontend/   React 面板
docs/       数据口径与设计文档
scripts/    开发脚本
```

## 免责

本系统仅为个人研究用途，不构成投资建议；历史回测存在幸存者偏差等局限。
