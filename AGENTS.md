# AGENTS.md — Stocker 工作区说明

## 项目定位

个人使用的 A 股投资量化面板：Go 微服务 + React 前端，基于公开免费行情数据接口做周度多因子选股推荐。

**核心边界（务必遵守）：**
- 只做分析与推荐，**绝不做实盘交易**：不接入券商交易接口、不下单、不操纵账户。
- 核心交付物是**每周股票推荐列表**（周五收盘后生成，下周一开盘为买入基准），用户手动下单。
- 数据源只用公开免费接口（东方财富 + 腾讯兜底），不引入付费数据服务，除非用户明确要求。

## 架构（已实现，改动前先理解边界）

```
浏览器 → gateway(:8080 HTTP/REST) → gRPC → market-data(:9091) / strategy(:9092) → PostgreSQL(:5432)
```

- **gateway**：对外唯一入口（gin），CORS、鉴权桩（v1 注入 user_id=1，JWT 预留）、生产托管前端静态文件（`GATEWAY_STATIC_DIR`）。前端只访问 gateway。
- **market-data**：外部行情接口抓取与存储。`internal/marketdata/adapter`（东财+腾讯适配，**字段映射只改这层**）+ `internal/marketdata/sync`（回填/增量/补数/交易日历）。
- **strategy**：指标计算、多因子打分、周度推荐、绩效跟踪、回测。`indicators/`（纯函数+单测）、`factors_table.go`（截面因子表，等权与 ML 共用）、`multifactor.go`（等权）、`mlalgo.go`+`ml/`（逻辑回归/直方图 GBDT，纯 Go 自研）、`track.go`、`backtest.go`。策略按 code 分发（strategies 表注册：multi_factor/logreg/gbdt）。
- 服务间只走 gRPC（proto 在 `backend/pkg/proto/`，改后 `make proto`）；**已知例外**：strategy 直接读行情表（共享库取舍，写入职责归 market-data）。
- 账户体系预留：业务表带 user_id、gateway 有鉴权桩、`strategies` 表支持多策略注册。

## 数据口径（改动涉及价格/财报/撮合前必读）

详见 `docs/data-conventions.md`，要点：
- `daily_bars` 存**不复权** OHLC + 复权因子（=后复权收盘/不复权收盘，历史永不漂移）；前复权价在查询层换算。
- 财务按**公告日**（announce_date）对齐取"当时可知"数据，防前视偏差；PE/PB 不落库，因子层用当时价格 + eps/bps 推导（TTM 算法见 `epsTTM`）。
- 撮合：周五收盘生成推荐，买入价 = **下一交易日开盘（前复权）**，绩效与回测同口径。
- 全系统 Asia/Shanghai；交易日历来自上证指数日线。

## 构建与测试命令

```bash
make tools          # 一次性：装 buf + protoc 插件（go install，走 goproxy.cn）
make proto          # 改 proto 后重新生成代码
make dev            # 一键全栈：podman 起 PostgreSQL + 三服务 + 前端(5173)
make db-up/db-down  # 本地 PostgreSQL 容器
make backend-build / backend-test / backend-vet
# 一次性任务（冷启动/排查）：
cd backend && go run ./cmd/market-data -sync stock_list|indexes|backfill|incremental|financials [-codes 600519,...]
cd backend && go run ./cmd/strategy -run        # 立即生成一次推荐
# 前端
cd frontend && npm run dev / npm run build
```

后端测试：`cd backend && go test ./...`（adapter/indicators/factors 有数值单测，离线）。

## 本机环境要点

- podman 5.x（无 docker）；docker.io 直连不通，镜像统一走 `docker.m.daocloud.io` 前缀（Makefile/Dockerfile 已内置）。
- Go 模块走 goproxy.cn；buf/protoc 插件装在 `~/.local/bin` 与 `~/go/bin`（Makefile 已加 PATH）。
- 数据源限流史（本机）：东财 push2/push2his 因重试风暴被封（恢复数小时）；腾讯 fqkline 在 6 QPS 下约 10 分钟触发 501。**对策已内置**：解析错误不重试、请求抖动、连续失败熔断、多源自动转移（`BARS_SOURCE=auto`：东财→腾讯→新浪）、回填两阶段（raw 与因子分离，新浪独力完成 raw）。**严禁多进程并发跑同步任务**（限速按进程叠加）。
- 环境变量见 `.env.example`（`BARS_SOURCE`、限速 ≤3、池范围开关）。

## 界面风格

Grok/GPT 风格的**玻璃拟态双主题**（可切换，顶栏按钮，localStorage 持久化 + 系统偏好初始 + 防 FOUC）：
- 浅色：DeepSeek 蓝 `#4d6bfe` 主色，冷白底 `#f4f6fb` + 淡蓝氛围光；深色：紫 `#a78bfa` 主色，近黑底 `#08080d` + 紫/蓝氛围光。
- 玻璃质感统一走 CSS 变量（`src/index.css`）：半透明填充 + `backdrop-filter` 高斯模糊 + 细白高光描边 + 柔和外阴影 + SVG 噪点纹理；氛围光斑为三个 fixed 模糊 div（缓慢漂移，`prefers-reduced-motion` 降级）。
- **涨跌色遵循 A 股惯例：红涨绿跌**——页面文字用 `utils/format.ts` 返回的 CSS 变量（`var(--up-color)` 等自动随主题）；**ECharts canvas 不能用 CSS 变量**，用 `src/theme/ThemeContext.tsx` 的 `chartPalette(mode)` 取具体色值。
- 新页面：AntD 组件直接用（token 已双主题化），卡片自动玻璃化；勿硬编码颜色，勿引入新 UI 框架。

## 沟通约定

- 用户使用中文沟通，回复与代码注释默认中文；A 股语境术语（沪深、涨跌停、复权）。
- 本仓库未启用 git；仅在用户要求时初始化/提交。

## 已知局限（对用户如实说明）

- 幸存者偏差：免费接口无退市股票历史，回测收益系统性偏高。
- 回测未模拟涨跌停/停牌无法成交（停牌持仓做了保守保留）。
- 腾讯 K 线无成交额列，Amount 以 close×volume 近似（池过滤用，误差 <2%）。
