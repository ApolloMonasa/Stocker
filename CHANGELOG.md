# 变更日志

格式参照 [Keep a Changelog](https://keepachangelog.com/zh-CN/1.1.0/)，版本号与桌面版安装包一致（`desktop/package.json`）。

说明：git 标签在 `v1.0.0` 之后直到 `v1.1.3` 才补上。1.1.0 ~ 1.1.2 是先出安装包、代码在 2026-12-07 才整理入库，
所以这几版的功能对应的是那一天按子系统划分的一组提交，而不是逐版本的提交；`v1.0.0` 与 `1.1.0` 之间的补充版本
（登录、因子中性化、桌面版起步）没有逐版记录，合并写在「1.0.x」一节。从 1.1.3 起，安装包由 GitHub Actions
（`desktop.yml`）在三个平台的原生环境里构建，推送 `v*` 标签即发布。

## [未发布]

（暂无）

## [1.1.3] - 2026-12-08

### 变更（仓库整理）

这是第一个由 GitHub Actions 构建并发布的版本：`desktop.yml` 在三个平台的原生 runner 上打包，并对打包后的可执行文件跑冒烟测试
（Windows x64、Linux x64、macOS arm64 通过；Linux arm64 与 macOS Intel 的包为交叉构建，未实际运行）。

- 许可证：新增 MIT `LICENSE`（代码可自由使用、修改与分发），`desktop/package.json` 的 `license` 同步改为 MIT。
- 后端：`gofmt` 全量通过，`go mod tidy`；删除 staticcheck 查出的死代码（`realtimeProvider`、`errNoSource`、`signalDue`、`avg2`、`todoLater` 等），行为不变。
- 部署：生产编排 `docker-compose.prod.yml` 把 `AUTH_SECRET` 传给 gateway（此前 `.env` 里配了也不生效，线上一直用默认密钥签发登录令牌）。
- 配置：`.env.example` 补齐 `FEE_BPS`、`TUSHARE_QPS`、`INDUSTRY_CAP`、`MIN_LIST_DAYS`、`MIN_AVG_AMOUNT`、`GATEWAY_STATIC_DIR`，并注明 `BARS_SOURCE` 的代码默认值是 `eastmoney`。
- 构建：Makefile 新增 `backend-fmt`、`backend-fmt-check`、`backend-lint`、`frontend-build`、`desktop-typecheck` 与一键检查 `make check`；`backend-test` 改为 `-p 1`（连库测试不能并行）；`make tools` 一并安装 staticcheck。
- 备份：`scripts/db-backup.sh` 备份开发库并只保留最近 N 份，导出不完整的文件会被丢弃，容器停着时先启动它；`make db-backup` 改为调用它。
- 持续集成：新增 `.github/workflows/ci.yml`，推送与合并请求时跑格式、vet、staticcheck、后端测试（带一个空的 PostgreSQL，连库测试一并运行）、前端构建与桌面版类型检查。两个工作流里的 actions 升级到当前最新主版本。
- 测试：连库测试可以在空库上运行了——原先读开发库真实数据的 8 个用例，现在在库里没有交易日历 / 日线 / 股票时补一份最小的夹具；`TestBasicsPlanIgnoresFutureCalendar` 不再只在行情停在周五的日子才通过。
- 修复：
  - 桌面版流水线在 GitHub runner 上打包失败的三处问题：Linux 上生成图标时 Electron 因没有可用的 SUID 沙箱而中止；Windows 上直接 spawn `npm` 找不到 `npm.cmd`；macOS 的 runner 标签 `macos-14` 已不被支持。另外 electron-builder 在 CI 里会隐式发布、空的 `CSC_LINK` 会被当成证书路径，打包脚本里一并处理。
  - 数据源尝试链上没有源实现某项能力时，报"没有可用的数据源实现该能力"而不是"全部处于冷却期"。
  - Nginx 示例对登录 / 注册接口限流（每个 IP 每秒 2 次、突发 5 次）。
  - 前端产物按用途拆成几个文件（原先是一个 2.4MB 的文件），第三方库可以长期缓存。
- 文档：`docs/` 分区——技术文档在根、设计图在 `diagrams/`、课程交付物在 `course/`（目录里只有清单入库）；新增 `docs/README.md`（索引）与 `docs/auth.md`（登录与管理令牌）；README、`AGENTS.md`、`deploy.md` 里过时的描述按现状改正。
- 清理：删除过期脚本 `scripts/verify_v3.sh`（9 月因子补齐时的一次性验证）与 `scripts/factors_resume.sh`（强制关闭 token 走逐股复权因子路径，与现行口径相反）；`.gitignore` 改为整目录忽略课程交付物，并覆盖 Office / Python 临时文件；新增 `.editorconfig`。

## [1.1.2] - 2026-12-07

### 变更

- 回测撮合按"照着推荐列表操作"模拟：继续持有的不卖不买，费率只按实际成交金额计；开盘涨停买不进（资金空置到下次调仓），停牌或开盘跌停卖不出（之后每个交易日开盘再试）；ETF 的目标里有开盘封板的，整次换仓顺延。此前每次调仓按整个组合的换手计费，也不模拟涨跌停与停牌。
- 回测结果新增可成交性统计（`blocked_buys`、`deferred_sells`），回测页展示并说明口径。
- 财务指标每只股票抓 28 期（`FINANCIAL_PERIODS`，此前固定 12 期），基本面类与机器学习策略可以回测满五年。
- 财务指标自动刷新：`FINANCIAL_SYNC_CRON` 每天检查三次，最近一次成功同步超过 `FINANCIAL_SYNC_DAYS`（30）天才重抓。此前没有定时任务、只能手动触发——2026-12-07 发现库里停在半年报那一期，三季报出来一个多月都没进来。

### 修复

- 网关的回测接口有 10 分钟上限：超时返回 504 并在页面提示缩短区间（梯度提升树的五年窗口要跑 12 分钟，页面上跑不了）。

### 文档

- `docs/data-conventions.md` 第 8.5 节补入 2022 ~ 2026 的长样本回测结论；全部策略的风险提示按实测结果重写。
- 新增独立复核脚本 `scripts/verify-backtest-matching.py`（另写一遍撮合，逐日比对净值与买不进 / 延迟卖出的计数）。

## [1.1.1] - 2026-12-07

### 修复

- 交易日 0 点到行情同步完成之前"今天是交易日却没有行情"引起的三类问题：每日指标的滴灌去取未来的日期、推荐生成 0 只、回测"至今"显示 −100%。"最新交易日"改为限定在今天及以前并且行情已到齐。

## [1.1.0] - 2026-12-06

### 新增

- 策略注册表（`registry.go`）：全部策略在代码里登记，启动时写入 `strategies` 表，前端从 `GET /strategies` 读取并按类别分组；新增策略只需在注册表加一项并实现打分 / 信号函数。
- 13 个社区选股策略：红利低波、低波动、低估值、高股息、高 ROE、高增长、高增长 + 低估值、小市值、超跌反弹、动量、均线多头排列、放量突破、MACD 金叉。
- 11 个 ETF 策略：二八轮动、三标的轮动、13 日动量轮动、RSRS 评分轮动、行业 ETF 动量轮动、双均线择时、绝对动量、红利低波 ETF 持有、股债 20/80、全天候（简化）、沪深 300ETF 网格。日频信号，只给出"今天该持有哪只 ETF"与回测、网格计划。
- 涨停监测：收盘封板名单（连板数、一字 / T 字形态）与"次日开盘买"的回测。
- 每日指标（股息率 / 市值，Tushare `daily_basic`）同步：按接口限频（每小时 1 次、每天 5 次）滴灌，先补最新交易日再补历史决策日；红利、小市值、高增长策略依赖它。
- ETF 的复权因子还原（`sync/etf.go`）：从原始价与前复权价里还原拆分 / 折算 / 分红，按交易所口径构造乘法因子。
- 选股类回测的"换一批股票"随机对照。

### 修复

- 决策日判断：此前只看日历里之后有没有开市日，月度策略每周都生成、周度策略的定时任务从不触发。
- 股票池要求决策日当天有行情：此前已退市的股票凭几个月前的 K 线一直留在池子里。
- 回测的买入费率此前没有真正扣掉。

## [1.0.x] - 2026-10 至 2026-12（未打标签）

没有逐版记录，以下是这一段时间落地的功能：

- 登录：注册 / 登录 / 当前用户三个接口，bcrypt 存储口令，HMAC-SHA256 签名令牌；不登录时按默认个人用户使用（见 `docs/auth.md`）。
- 因子中性化（`neutralize.go`）：行业 / 市值中性化，以 20 日日均成交额作为规模代理。
- 桌面版起步：Electron 外壳 + 内嵌 PostgreSQL 的打包流程（`desktop/`）。
- 运行策略弹窗的单选失效修复（提交 `61ce671`）。

## [1.0.0] - 2026-10-21

首个发布版本（提交 `79f78df`；初始提交 `aac8ff2`，2026-09-24）。

- Go 三微服务（gateway / market-data / strategy，gRPC）+ React 前端 + PostgreSQL。
- 策略：等权多因子、逻辑回归、梯度提升树；组合优化。
- 周度推荐、绩效跟踪、区间回测；定时任务：交易日 17:00 增量同步、每周五 18:00 生成周度推荐、交易日 18:00 更新绩效。
- 公网部署支持：Dockerfile、docker-compose、Nginx 反向代理示例、管理令牌（`ADMIN_TOKEN`）。
