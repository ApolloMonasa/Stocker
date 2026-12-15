# Stocker — 个人 A 股量化面板

基于公开免费行情数据接口的 A 股量化面板：**只做分析与推荐，不接入任何交易接口**。每周生成推荐列表，由本人手动下单。

内置三类策略：多因子 / 机器学习与 13 个社区选股策略（低波动、低估值、红利低波、均线多头、MACD 金叉……）、
11 个 ETF 择时 / 轮动 / 配置 / 网格策略（二八轮动、双均线择时、RSRS 轮动、全天候……），以及涨停监测。规则、数据依赖与实测结论见 `docs/data-conventions.md` 第 8 节。

## 架构

Go 微服务 ×3 + React 前端（monorepo），服务间 gRPC，PostgreSQL 存储：

| 组件 | 端口 | 职责 |
|---|---|---|
| gateway | :8080 (HTTP) | 对外 REST API、CORS、统一注册 / 登录、会话鉴权、托管前端 |
| market-data | :9091 (gRPC) | 公开接口抓取：股票列表、日K、指数、ETF、财务指标、每日指标（股息率/市值） |
| strategy | :9092 (gRPC) | 策略注册表、选股打分、周度 / 月度推荐、ETF 信号、绩效跟踪、回测 |
| frontend | :5173 (dev) | Vite + React 18 + TS + Ant Design 5 双主题 |
| postgres | :5432 | 唯一存储 |

数据口径（复权、财务公告日对齐、撮合规则）见 `docs/data-conventions.md`。

## 快速开始

依赖：Go 1.26+、Node 20+、podman 或 docker。

```bash
make tools        # 一次性：安装 buf、protoc 插件与 staticcheck
make dev          # 启动 PostgreSQL + 三服务 + 前端，Ctrl-C 全部退出
```

浏览器打开 http://localhost:5173 ；健康检查 http://localhost:8080/healthz 。

- 打开面板先注册或登录，账号在本实例内通用。所有已登录账号共享推荐和绩效，均能执行管理操作（见 [docs/auth.md](docs/auth.md)）。
- 首次登录后，打开 **运行状态 → 一键初始化**。不用先填 Token，首次下载可能需要数小时。可以离开页面，桌面版请保持应用开启。中断后可回到原页继续。
- 需要股息率、市值等每日指标时，按 [首次使用与 Tushare 配置图解](docs/getting-started.md) 获取自己的 Token，在 **运行状态 → 配置 Tushare** 中验证并保存。

## 常用命令

```bash
make proto          # 修改 proto 后重新生成代码
make check          # 提交前检查：格式、vet、staticcheck、编译、后端测试、前端构建、桌面版类型检查
make backend-test   # 后端测试（设置 STOCKER_TEST_DATABASE_URL 时连库测试一并运行）
make backend-build  # 编译
make db-up / db-down
make db-backup     # 备份数据库到 backups/，保留最近 14 份（DB_BACKUP_KEEP 可改）；脚本 scripts/db-backup.sh 可交给定时任务
python3 scripts/accept-strategies.py   # 端到端验收：逐个策略调一遍接口（回测 / 当前信号 / 封板名单），全部出结果才返回 0
```

全部命令见 `make help`。

东方财富、腾讯和新浪的公开接口无需 Token。Tushare 可以提供按日补全市场、交易日历、股票列表和每日指标等能力，各接口有独立权限。
每日指标按额度先取最新数据，再补历史决策日，红利、小市值和高增长等策略只能回测已有数据覆盖的区间。
如需通过环境变量管理，见 `.env.example`。已有的 `TUSHARE_TOKEN` 优先于页面设置。

## 页面

| 页面 | 内容 |
|---|---|
| 选股策略推荐 | 按策略查看每周（红利类为每月）推荐列表、指标明细与收益跟踪，附组合优化 |
| ETF 策略 | 每个策略当前该持有哪只 ETF、近一年回测；点开看区间净值、调仓记录与网格计划 |
| 涨停监测 | 某日收盘封板名单（连板数、一字 / T 字形态）与"次日开盘买"可执行口径回测 |
| 策略回测 | 任一策略的自定义区间回测，对比沪深 300；选股类附「换一批股票」随机对照与可成交性统计 |
| 运行状态 | 一键初始化、Tushare 配置、进度与结果、手动同步和运行策略 |

## 部署到云服务器

```bash
make image                                            # 构建全栈镜像
podman-compose -f backend/deploy/docker-compose.prod.yml --env-file .env up -d
```

完整步骤（冷启动数据回填、备份、升级）见 `docs/deploy.md`；数据口径（复权/公告日/撮合）见 `docs/data-conventions.md`。

## 桌面版（Windows / Linux / macOS）

`desktop/` 下是 Electron 打包的桌面版：三个 Go 服务、前端和一份内嵌 PostgreSQL 随应用分发，装好即用，不需要自己装数据库。
在 [GitHub Releases](https://github.com/ApolloMonasa/Stocker/releases) 下载 Stocker v1.3.1。Windows 提供 x64 安装程序，
Linux 提供 x64 和 arm64 的 deb / rpm 包，macOS 提供 Apple Silicon 和 Intel 的 zip / dmg 包。安装包由 GitHub Actions 构建，附 `SHA256SUMS`。
安装包未签名：Windows 可能提示“未知发布者”，macOS 首次打开需在系统设置里放行。

想自己打包：

```bash
make desktop            # 打包当前平台的安装包 → desktop/release/
make desktop-all        # Windows 安装包 + Linux deb/rpm + macOS zip/dmg 一起出
make desktop-win        # 在 Linux 上单独出 Windows 安装包（需要 podman 或 docker）
```

构建方式、签名、用户数据位置与已知限制见 `docs/desktop.md`。

## 目录

```
backend/    Go 微服务（cmd/ 入口、internal/ 服务实现、pkg/ 共享库、deploy/ 编排与迁移）
frontend/   React 面板
desktop/    Electron 桌面版（打包配置、主进程、构建与校验脚本）
docs/       项目文档：数据口径、云部署、桌面版、登录；课程交付物在 docs/course/
scripts/    开发与运维脚本：本地启动、重启后恢复、重跑当周推荐、回测撮合的独立复核
```

各文档的索引见 [docs/README.md](docs/README.md)，版本变更见 [CHANGELOG.md](CHANGELOG.md)。

## 许可证

[MIT](LICENSE)。本仓库的代码可自由使用、修改与分发；`desktop/build/THIRD-PARTY-NOTICES.txt` 另列出了桌面版安装包内第三方组件各自的许可。

## 免责

本系统仅为个人研究用途，不构成投资建议；历史回测存在幸存者偏差等局限。
