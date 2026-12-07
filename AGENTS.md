# AGENTS.md — Stocker 工作区说明

## 项目定位

个人使用的 A 股投资量化面板：Go 微服务 + React 前端，基于公开免费行情数据接口做周度多因子选股推荐，
并内置一批社区策略（选股类、ETF 择时 / 轮动 / 配置 / 网格、涨停监测）。

**核心边界（务必遵守）：**
- 只做分析与推荐，**绝不做实盘交易**：不接入券商交易接口、不下单、不操纵账户。
- 核心交付物是**每周股票推荐列表**（周五收盘后生成，下周一开盘为买入基准），用户手动下单；ETF 类策略只给出"今天该持有哪只 ETF"的分析信号，同样不代客下单。
- 数据源只用公开免费接口（东方财富 + 腾讯兜底），不引入付费数据服务，除非用户明确要求。

## 架构（已实现，改动前先理解边界）

```
浏览器 → gateway(:8080 HTTP/REST) → gRPC → market-data(:9091) / strategy(:9092) → PostgreSQL(:5432)
```

- **gateway**：对外唯一入口（gin），CORS、可选的注册 / 登录（`auth.go`：bcrypt + HMAC-SHA256 令牌，未登录回落 user_id=1，见 `docs/auth.md`）、管理令牌（`ADMIN_TOKEN` 保护 `/api/v1/admin/*`）、生产托管前端静态文件（`GATEWAY_STATIC_DIR`）。前端只访问 gateway。
- **market-data**：外部行情接口抓取与存储。`internal/marketdata/adapter`（东财+腾讯+新浪+Tushare 适配，**字段映射只改这层**）+ `internal/marketdata/sync`（回填/增量/补数/交易日历；`bydate.go` 按日补全市场行情并重算复权因子、`basics.go` 每日指标（按额度滴灌）、`etf.go` ETF 日线与复权因子还原）。ETF 标的池目录在 `pkg/etfs`。
- **strategy**：指标计算、多因子打分、周度推荐、绩效跟踪、回测。`factors.go`（EPS-TTM、分位、均值 / 波动 / 动量等纯函数 + 单测）、`factors_table.go`（截面因子表，等权与 ML 共用）、`multifactor.go`（等权）、`mlalgo.go`+`ml/`（逻辑回归/直方图 GBDT，纯 Go 自研）、`track.go`、`backtest.go`、`run.go`（推荐生成与定时批量运行）。
- **策略注册表**（`registry.go`）：全部策略的元数据与运行方式定义在代码里，启动时 `EnsureStrategies` upsert 进 `strategies` 表；**加策略 = 在注册表加一项并实现其打分 / 信号函数**，不用改前端。按 `kind` 分发：
  - `stock` 选股类（`community.go`）：周度 / 月度决策日出推荐，进 `recommendations`，走同一条打分 → 推荐 → 跟踪 → 回测流水线；
  - `etf` 择时 / 轮动 / 配置 / 网格（`etfstrategies.go`）：日频信号，只出"当前目标 + 回测 + 网格计划"，不进推荐；
  - `event` 事件类（`limitup.go`）：涨停监测名单与"次日开盘买"回测，不生成推荐。
- 服务间只走 gRPC（proto 在 `backend/pkg/proto/`，改后 `make proto`）；**已知例外**：strategy 直接读行情表（共享库取舍，写入职责归 market-data）。
- 账户体系只做到识别身份为止：gateway 有可选的注册 / 登录，但用户标识不传给 strategy / market-data，业务数据是全局一份、不按用户隔离（表里的 `user_id` 列是预留）；`strategies` 表支持多策略注册。

## 数据口径（改动涉及价格/财报/撮合前必读）

详见 `docs/data-conventions.md`，要点：
- `daily_bars` 存**不复权** OHLC + 复权因子 + 昨收 `pre_close`；前复权价在查询层换算。**复权因子优先按昨收链式推导**（`adj(t)=adj(prev)×close(prev)/pre_close(t)`，需 `TUSHARE_TOKEN`）——各家的后复权价基准不一致，多源混用会把因子拼坏；开发库里 2026-12 之前入库的因子就是坏的，用 `-sync bydate -beg <最早交易日>` 全量重算。
- 财务按**公告日**（announce_date）对齐取"当时可知"数据，防前视偏差；PE/PB 不落库，因子层用当时价格 + eps/bps 推导（TTM 算法见 `epsTTM`）。
  财务指标每只股票抓近 28 期（`FINANCIAL_PERIODS`，五年行情 + TTM 要用到决策日前 4 期；v1.1.2 之前固定 12 期，基本面类只能回测近三年）。
  **财务指标靠"过期自动刷新"**（`SyncFinancialsIfStale`，`FINANCIAL_SYNC_CRON` 每天三次检查）：最近一次成功同步超过
  `FINANCIAL_SYNC_DAYS`（30）天才真正抓取，一次约 40 分钟；12 小时内试过（不论成败）的不自动重试，"成功但处理了 0 只股票"
  的记录不算数（新库在同步股票列表之前点的同步）。v1.1.2 之前财务完全没有定时任务，只能手动点——2026-12-07 发现库里
  停在 2026-06-30 这一期，三季报出来一个多月都没进来。
- 撮合：周五收盘生成推荐，买入价 = **下一交易日开盘（前复权）**，绩效与回测同口径；月度策略在每月最后一个交易日决策；ETF 策略收盘出信号、次日开盘成交。
- **回测撮合按可成交性模拟**（选股 `simulateStock`，ETF `etfSim.tradable`）：调仓时继续持有的不卖不买——费率只按实际成交的金额算、
  持仓权重随涨跌漂移；开盘涨停买不进（一字板、T 字板都算，那份资金空置到下次调仓）；停牌 / 开盘跌停卖不出（记为待卖，
  之后每个交易日开盘再试）；ETF 的目标里有开盘封板的，整次换仓顺延到下一交易日。以前是整个组合先卖再买回、按开盘价照买照卖：
  周度调仓一年多扣约 5% 的费率，追涨类策略"买到"的恰恰是开盘封板、根本买不进的股票。
  **涨跌停价必须用不复权价比较**（`btStock.rawAt` / `prevCloseAt`：前复权价 ÷ 当日因子、昨收取 `pre_close`），
  涨跌停幅度与涨停监测共用 `limitPctOf` / `limitPrice`。改撮合规则时同步改 `match_test.go`，并用
  `TestDumpPortfolios`（设 `STOCKER_DUMP_DIR`）导出名单、让独立脚本另写一遍撮合比对净值。
- 社区策略的规则、数据依赖与近两个月实测结论见 `docs/data-conventions.md` 第 8 节。
- 全系统 Asia/Shanghai；交易日历来自上证指数日线。

## 构建与测试命令

```bash
make tools          # 一次性：装 buf + protoc 插件 + staticcheck（go install，走 goproxy.cn）
make proto          # 改 proto 后重新生成代码
make dev            # 一键全栈：podman 起 PostgreSQL + 三服务 + 前端(5173)
make db-up/db-down  # 本地 PostgreSQL 容器
make check          # 提交前的全套检查：gofmt / vet / staticcheck / 编译 / 测试 / 前端构建 / 桌面版类型检查
make backend-build / backend-test / backend-vet / backend-fmt
# 一次性任务（冷启动/排查）：
cd backend && go run ./cmd/market-data -sync stock_list|indexes|backfill|incremental|financials [-codes 600519,...]
cd backend && go run ./cmd/market-data -sync bydate [-beg 2021-09-22]   # 按日补全市场行情并重算复权因子（需 token）
cd backend && go run ./cmd/market-data -sync basics [-count 5]           # 每日指标：不带 count 只保证最新交易日的截面，count = 本次最多调用次数（接口限 1 次/小时、5 次/天）
cd backend && go run ./cmd/strategy -run [-strategy low_vol|div_lowvol|...]   # 立即生成一次推荐（默认 multi_factor）
# 前端
cd frontend && npm run dev / npm run build
```

后端测试：`make backend-test`（内部是 `go test -p 1 ./...`；adapter、ml、strategy、pkg/etfs 等包有数值单测，离线）。

文档索引在 `docs/README.md`；课程交付物（立项、汇报、报告及其生成脚本）在 `docs/course/`，默认不入库。
版本号在 `desktop/package.json`，对外出的版本在 `CHANGELOG.md` 记一笔；发版步骤（推送 `v*` 标签触发 GitHub Actions
在三个平台构建并发布）见 `docs/desktop.md`「发版步骤」。

回测撮合的独立复核（改过 `simulateStock` 之后跑一遍）：
```bash
cd backend && STOCKER_TEST_DATABASE_URL=... STOCKER_DUMP_DIR=/tmp/stocker-dump go test ./internal/strategy/ -run TestDumpPortfolios -count=1 -v
python3 scripts/verify-backtest-matching.py /tmp/stocker-dump        # 直接读日线另写一遍撮合，逐日比对净值与买不进 / 延迟卖出的计数
```

策略的端到端验收（发版、改过策略注册表或推荐流水线之后跑一遍）：`python3 scripts/accept-strategies.py`——对着网关
把注册表里的全部策略逐个调一遍接口（选股类回测与推荐、ETF 当前信号、封板名单与回测），退出码 0 表示都出了结果。
默认连本机 8080；验收桌面版时把应用启动起来，再用 `ss -ltnp` 找到它动态分配的网关端口，以 `--base` 传入。

## 桌面版（desktop/）

Electron 外壳，把 gateway / market-data / strategy、前端静态文件和内嵌 PostgreSQL 打成桌面应用（Windows NSIS 安装包 / Linux deb+rpm / macOS zip+dmg），完整说明见 `docs/desktop.md`。

- **后端零改动复用**：主进程只负责拉起并监管与服务器部署相同的二进制。端口全部动态分配且只绑 127.0.0.1，不占开发环境常驻的 5432 / 8080 / 9091 / 9092。
- 页面加载 `app://stocker`，由主进程转发给 gateway（`src/main/proxy.ts`）；前端代码不需要感知自己跑在桌面里。
- 业务时区靠注入 `TZ` + `TZ_NAME` 固定为北京时间：后端为此在 `pkg/config` 提供 `config.ApplyTimezone`，各 `cmd` 入口须在启动任何 goroutine 之前调用。时区库由 `pkg/config` 里对 `time/tzdata` 的空白导入内嵌（Windows 没有系统 tzdata，不能依赖 `-tags timetzdata` 构建标记），单测会检查三个服务的依赖闭包包含它。
- 内嵌 PostgreSQL 取自 npm `@embedded-postgres/*`，由 `scripts/prepare-backend.mjs` 按依赖闭包裁剪到 `resources/<platform>-<arch>/pg`（自己解析 ELF / Mach-O / PE，不保留符号链接），不要手工往里放文件。业务表在实例自带的 `postgres` 库。
- electron-builder 里**不能**用 `${platform}` 选资源目录（它取的是构建机的平台）；`scripts/after-pack.cjs` 会校验产物里的后端资源属于目标平台与架构，打包失败先看它。
- 用户数据在系统 userData 目录（Linux `~/.config/stocker-desktop`，取自 package.json 的 `name`），用户配置写在其下的 `.env`；不要硬编码路径。
- **冒烟测试只覆盖启动后的两三秒**（它自己就在那时退出），不能代替"应用长时间运行"的验证。2026-12-08 发现无显示模式下
  不带冒烟参数启动时，主进程弹出"首次运行引导"的原生对话框，没有显示服务就 SIGTRAP，数据库和三个服务原样留在后台——
  冒烟测试跳过了对话框、又赶在崩溃之前退出，所以一直是绿的。现在 Linux 上没有显示服务时不弹原生对话框（`canShowDialog`）。
  要验证长时间运行，在真实显示环境下把打包后的可执行文件**直接作为当前 shell 的子进程**启动（`cmd &` 后的 `$!` 才是主进程；
  写成 `cd … && setsid nohup cmd … &` 时 `$!` 不是），跑一会儿再 `kill -TERM`，看 `shutdown started … shutdown complete`。
- **前端页面里不能有内联脚本**：桌面版给页面附带了 `script-src 'self'` 的内容安全策略，内联脚本会被拦截（首帧前恢复主题的脚本
  因此放在 `frontend/public/theme-init.js`）。冒烟测试从窗口创建起就收集控制台的报错与警告，这类拦截会让它失败。
  旧写法只在页面加载完成后才开始收集，漏掉了这条。

```bash
make desktop            # 当前平台的安装包 → desktop/release/
make desktop-all        # win + linux + mac
make desktop-win        # Linux 上出 Windows 安装包：electron-builder 放进 wine 容器跑（需 podman/docker）
make desktop-dev        # 运行开发态桌面版
make desktop-smoke      # 用打包后的应用实跑一遍（无显示环境加 STOCKER_SMOKE_HEADLESS=1）
cd desktop && node scripts/smoke.mjs   # 开发态冒烟测试
```

## 本机环境要点

- podman 5.x（无 docker）；docker.io 直连不通，镜像统一走 `docker.m.daocloud.io` 前缀（Makefile/Dockerfile 已内置）。
- Go 模块走 goproxy.cn；buf/protoc 插件装在 `~/.local/bin` 与 `~/go/bin`（Makefile 已加 PATH）。
- 数据源限流史（本机）：东财 push2/push2his 因重试风暴被封（恢复数小时）；腾讯 fqkline 在 6 QPS 下约 10 分钟触发 501。**对策已内置**：解析错误不重试、请求抖动、连续失败熔断、多源自动转移（`BARS_SOURCE=auto`：东财→腾讯→新浪）、回填两阶段（raw 与因子分离，新浪独力完成 raw）。**严禁多进程并发跑同步任务**（限速按进程叠加）。
- 环境变量见 `.env.example`（`BARS_SOURCE`、限速 ≤3、池范围开关）。
- **开发库每天 23:30 自动备份**：systemd 用户定时器 `stocker-backup.timer`（单元文件在 `~/.config/systemd/user/`）调用 `scripts/db-backup.sh`，
  备份到 `backups/` 并保留最近 14 份；容器停着会先启动它，导出不完整的文件会被丢弃。本机的 crontab 被 PAM 禁用（`apollo` 用户不允许使用），
  所以用的是用户定时器——它只在用户登录期间运行（没开 lingering）。手动备份用 `make db-backup`。
- **cron 表达式是 5 字段**（分 时 日 月 周）：`0 17 * * 1-5` 是工作日 17:00，开头的 0 是分钟不是秒。写成 6 字段会解析失败，定时任务整个挂不上（曾因此让每日指标的定时任务静默失效）。
- **ETF 必须用复权价做回测，但因子不能取"复权价 ÷ 不复权价"**：腾讯 / 东财给 ETF 的复权价是加性口径（前复权 = 原始价 × scale − 此后每份现金分红），
  比值随价格漂移、会造出 ±1% 的假涨跌。`sync/etf.go` 从原始价与前复权价里还原出拆分 / 折算 / 分红，再按交易所口径构造乘法因子（详见 `docs/data-conventions.md` 第 5 节）。
  看到 ETF 回测里有离谱的单日涨跌（如近一年 −60%），先查 `etf_bars.adj_factor` 与因子跳变清单。
- **"每 N 个交易日检查一次"的 ETF 策略，检查日按交易日历序号固定，不能从回测区间第一天数起**（`etfEveryDue`）：从区间第一天数起时，
  同一区间换个起始日结果就不同，实时信号也无从知道哪天该检查——三标的轮动的近一年曾在 −10% ~ +35% 之间随起点变化，页面碰巧显示了最好的一个。
  现在回测与实时信号用同一套日历（非检查日沿用上一次检查的结果），回测带各相位的区间收益（`phase_returns`）供页面展示。给带 `every` 参数的策略改调度前先看这条。
- **每周检查的 ETF 策略（行业轮动），实时信号在周中沿用上一周检查的结果**（`etfWeeklySchedule`），并写明下次检查日：
  回测里两次检查之间拿着的一直是上一次检查的信号，页面上却曾每天都按"今天收盘"重新排名——周一到周四显示的是今天的第一名，
  照着操作就成了每天轮动。"是不是本周最后一个交易日"与周度选股策略共用 `IsLastTradeDayOfWeek`（日历没延伸时按工作日推断）。
- **「最新交易日」不能取交易日历里的最大日期**，要限定在今天及以前：配了 token 后日历延伸到明年年底，最大日期是未来的某一天。
  每日指标的滴灌曾因此拿当天仅有的一次额度去取 2027-12-31（接口返回 0 行），当天的真实截面没取到。`latestDataDate`、
  `basicsPlan`、`LoadBasicsProgress` 都带这个限定；只有判断"本周 / 本月之后还有没有交易日"和 ETF 的检查日程才看未来的日期。
- **"是不是本周 / 本月最后一个交易日"依赖交易日历里的未来日期**：由指数日线生成的日历只到最新行情日，配了 token 才会由「同步指数」
  向后延伸（Tushare `trade_cal`，1 次/小时）。改调度判断前先看 `noMoreOpenDays` 的注释；以前"只看日历里之后有没有开市日"的写法
  让月度策略每周生成、周度策略的定时任务从不触发。
- **股票池必须要求决策日当天有行情**（`passPoolFilter`）：否则停牌、退市的股票凭几个月前的"最后 20 根 K 线"一直留在池子里，
  被超跌、低波这类价格策略选中。给测试造 `StockSeries` 时 `Dates` 的最后一天要等于打分日。
- **连库测试要 `go test -p 1 ./...`**：strategy 与 market-data/sync 两个包都有连库测试（`STOCKER_TEST_DATABASE_URL`），
  并行时会在同一张表上互等锁（事务里设了 5 秒锁超时，会直接失败）。
  **连库测试要能在空库上跑**（CI 带一个空的 PostgreSQL）：读交易日历 / 日线 / 股票的用例靠 `newBasicsRunner` 在库里
  没有这些数据时补的最小夹具（`sync/fixtures_test.go`），开发库上有真实数据时什么都不写。新写连库测试时别默认库里有
  某段真实数据——要么自己造，要么照 `fixtures_test.go` 补，不要用 skip 绕过去；也别假设行情停在哪一天
  （`TestBasicsPlanIgnoresFutureCalendar` 曾只在行情停在周五的日子才通过）。真正需要历史行情的用例数据不足时才跳过。
- **统计量里的 NaN / Inf 必须在 gRPC 出口归零**：JSON 序列化不了 NaN，gin 写出 200 之后才失败，页面只会拿到空响应（全程空仓的策略夏普分母为 0，曾因此拿不到回测）。
- **Tushare 各接口的限频按实测为准，报错原文最可靠**：`daily_basic`（每日指标）是每分钟 1 次、每小时 1 次、每天 5 次（滚动 24 小时），**被拒的调用同样计数**；
  `adj_factor`、`stock_basic`、`index_daily` 低积分档每小时 1 次；`daily` 可高频。探测限频时别反复试——每被拒一次都可能把窗口往后推，先看 `sync_runs.detail` 里的原文。
  每日指标的调用记在库里的 `api_calls` / `api_backoffs`，排查"为什么没同步"先查这两张表。
  接口对最近 7 天内的截面返回 0 行是"还没发布"：不记进度、下次再取；更早的日期返回 0 行记成"已完整、0 行"，补数继续往更早走。
- **回测、推荐的结果必须逐位可复现，不能跟着 Go 的 map 遍历顺序走**：训练样本按代码升序（`buildWeekFeatures`）、候选同分按代码升序
  （`lessCandidate`）、按金额累加与逐只卖出按代码升序（`sortedKeys`）。以前逻辑回归同一区间的回测三次是 −1.2% / −8.8% / −10.5%
  （mini-batch 按下标打乱，样本顺序每次不同）；净值也会差在第十四位有效数字上。新增遍历 map 的计算前先想清楚顺序会不会影响结果。
- **选股类回测带「换一批股票」的随机对照**（`random_returns` / `random_candidates`，`randomPortfolioReturns`）：每个决策日从进入排序的
  全部候选里随机抽同样只数、重复 30 次。只筛不排的策略（满足条件的有几百只、只买 10 只）单次回测的数字主要反映挑中了哪几只，
  要结合这个区间读：规则的结果落在区间内，说明换个挑法结果差不多。改选股逻辑时别把它弄丢。
- GitHub 直连不通：桌面版依赖的 Electron、NSIS、fpm 等二进制走 npmmirror 镜像（`desktop/.npmrc` 已配置；手工运行 electron-builder 时设 `ELECTRON_BUILDER_BINARIES_MIRROR=https://registry.npmmirror.com/-/binary/electron-builder-binaries/`）。electron-builder 自带的 wine 工具包缺文件不可用，出 Windows 安装包用 `make desktop-win`（官方 builder:wine 镜像）。浏览器打不开 GitHub，但 `git push` 走的 SSH 与已登录的 `gh` 命令行是通的（`gh run watch`、`gh release view`）。
- **GitHub 托管的 runner 与本机不一样**（`desktop.yml` 首次实跑时逐个暴露，脚本里都已处理）：Linux runner 上 Electron 没有
  可用的 SUID 沙箱、也没有显示服务，生成图标与冒烟测试要带 `--no-sandbox`；Windows 上直接 spawn `npm` 找不到 `npm.cmd`，要经 shell；
  未配置 Secrets 时工作流注入的是**空字符串**而不是未设置，`scripts/dist.mjs` 会把空的签名变量删掉（electron-builder 把空的
  `CSC_LINK` 当成证书路径去解析）。runner 标签会下线（`macos-14` 已不可用，现为 `macos-15`），可用镜像见 actions/runner-images。
  工作流改完先 `gh workflow run desktop.yml` 实跑一遍再打标签；`download-artifact` 开 `merge-multiple` 后产物平铺在同一个目录，
  各平台自带的 `SHA256SUMS` 同名会互相覆盖，所以 Release 任务对着安装包重新算校验和。

## 界面风格

Grok/GPT 风格的**玻璃拟态双主题**（可切换，顶栏按钮，localStorage 持久化 + 系统偏好初始 + 防 FOUC——预恢复脚本在 `public/theme-init.js`，不能写成内联）：
- 浅色：DeepSeek 蓝 `#4d6bfe` 主色，冷白底 `#f4f6fb` + 淡蓝氛围光；深色：紫 `#a78bfa` 主色，近黑底 `#08080d` + 紫/蓝氛围光。
- 玻璃质感统一走 CSS 变量（`src/index.css`）：半透明填充 + `backdrop-filter` 高斯模糊 + 细白高光描边 + 柔和外阴影 + SVG 噪点纹理；氛围光斑为三个 fixed 模糊 div（缓慢漂移，`prefers-reduced-motion` 降级）。
- **涨跌色遵循 A 股惯例：红涨绿跌**——页面文字用 `utils/format.ts` 返回的 CSS 变量（`var(--up-color)` 等自动随主题）；**ECharts canvas 不能用 CSS 变量**，用 `src/theme/ThemeContext.tsx` 的 `chartPalette(mode)` 取具体色值。
- 新页面：AntD 组件直接用（token 已双主题化），卡片自动玻璃化；勿硬编码颜色，勿引入新 UI 框架。
- 页面：选股策略推荐（`/`，策略下拉从 `GET /strategies` 注册表取并按类别分组）、ETF 策略（`/etf`）、涨停监测（`/limit-up`）、策略回测（`/backtest`）、运行状态（`/status`）。后端按 proto3 序列化会**省略取值为 0 的数值字段**，前端在请求层统一补 0（`client.ts` 的 `withZeros`）。

## 沟通约定

- 用户使用中文沟通，回复与代码注释默认中文；A 股语境术语（沪深、涨跌停、复权）。
- 本仓库用 git 管理；仅在用户要求时提交。

## 已知局限（对用户如实说明）

- 幸存者偏差：免费接口无退市股票历史，回测收益系统性偏高。
- 回测已模拟涨跌停买不进 / 卖不出与停牌，但仍是日线级的近似：只在开盘价上成交一次，不模拟盘中开板后的买入、成交量冲击与滑点；
  买不进的那份资金按空置到下次调仓处理（实际可能第二天追进去，结果取决于行情）。ST 状态只有当前的，历史上曾 ST 的主板股票按 10% 算。
- 腾讯 K 线无成交额列，Amount 以 close×volume 近似（池过滤用，误差 <2%）。
- 没有 `TUSHARE_TOKEN` 时：红利 / 小市值 / 高增长策略（要每日指标）无法运行，复权因子走逐股 hfq 路径（有多源拼接风险），增量同步是逐股的（慢）。
- `daily_basic` 限 1 次/小时、5 次/天：配了 token 也要等——最新截面当天到，历史决策日靠定时任务逐日补，5 年约 290 个决策日要两个月左右；在此之前这几类策略只能回测已有截面的区间（页面会提示）。
- 只取 10 只、且满足条件的股票有几百只的策略（均线多头排列、MACD 金叉），回测结果取决于并列时选到哪 10 只，换个排序同一区间能差二三十个百分点；不要拿它们的单次回测数字下结论。
- 社区策略先做过近两个月一段下跌市的实测（样本小），后来补了 2022 ~ 2026 的长样本（`docs/data-conventions.md` 第 8.5 节；2026-12-07 用
  可成交性撮合 + 28 期财务重跑，结论写在那一节）：低波动是唯一各个中长期窗口都站得住的（近五年 +46%、回撤 17%）；
  基本面类五年合计只有低估值和等权多因子为正，收益集中在 2024 ~ 2025；追涨类（均线多头排列、放量突破、动量、MACD 金叉）
  近五年 −87% ~ −99%，周度调仓下不成立；机器学习的数字对数据范围与撮合口径非常敏感。财务指标现在有 28 期，
  基本面类与机器学习能跑满五年；每日指标的历史截面还在逐日补，红利类 / 小市值 / 高增长做不了长样本。
- **网关对回测接口有 10 分钟上限**（前端同样）：梯度提升树的五年窗口要跑 12 分钟，页面上跑不了，会提示缩短区间。
  要跑这种长窗口用 `STOCKER_ML_RUN=gbdt:起始:截止` 运行 `TestMLBacktestDump`（结果写到 `STOCKER_DUMP_DIR`）。
- 回测费率只按实际成交的金额算（v1.1.2 之前每次调仓按整个组合的换手计费，周度一年约 5%，数字普遍略低）；不模拟手续费之外的冲击成本。
- **交易日 0 点到行情同步完成之前，"今天"是交易日却没有行情**：推荐的数据截止日、每日指标的计划、回测的净值都不能默认"今天有行情"
  （`latestDataDate` 看行情是否到齐；回测里没有 K 线的持仓与基准按最近收盘价估值）。v1.1.1 之前的三个问题都出在这里：
  每日指标滴灌去取未来日期、推荐 0 只、回测"至今"显示 -100%。
- 本机开发库 2026-12-05 之前入库的 `adj_factor` 曾因多源后复权基准拼接而损坏，已用 `-sync bydate` 从最早交易日全量重算（2026-12-06 复核：659 万行无异常值，链式校验 0 不匹配）；其他在这之前建的库仍需重算，新装的库没有这个问题。
- 股票列表只有东财 push2 和 Tushare 两个来源（Tushare `stock_basic` 按小时限次，低积分档 1 次/小时）：东财被封且没配 `TUSHARE_TOKEN` 时，冷启动第一步「同步股票列表」就会失败，K 线的自动转移帮不上。
- 桌面版：定时任务只在应用运行时触发（错过的在「运行状态」页手动补）；在 Linux / Windows 上打出的 macOS 包未签名，需在 Mac 上放行，正式分发应走 GitHub Actions（`.github/workflows/desktop.yml`）；Windows 安装包未配证书时不签名。
