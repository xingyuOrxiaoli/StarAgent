# AgentHarness

分支 `rom/dev/agent-harness` 承载 **AgentHarness**：基于 Go 的 Agent 运行时与评测平台（个人求职练手项目，网页是第一个 tool adapter）。

本目录 `agent-harness/` 是项目的实际根目录，与仓库根 `StarAgent/` 分离：仓库根仅保留 `.gitignore`、`LICENSE`、`README.md`（代码提交 commit 模板），全部代码、文档与客户端均在本目录下。

项目内部采用**平级多目录拆分**：`server/` 是 Go 服务端，`clients/` 是前端/客户端，两端通过本机 HTTP + SSE 契约解耦，各自独立演进。

- 全本地运行：`127.0.0.1:8080`，零服务器费用；API Key 只走本机 `server/.env`
- 单机默认零外部缓存：不做 Redis/MQ，限流用 `x/time/rate` + 有界信号量，状态与 trace 用内存态 + SQLite；本地 Docker 仅可选运行 Ollama 等模型服务。跨副本集群模式为显式可选后端，复用本机 Docker 的 Redis 6379 + PostgreSQL 5433，仍全回环、零云服务费用
- 服务端全 Go（`server/go.mod` 声明 1.23.2，由 toolchain 自动切换），无 Python 运行依赖；本地 Ollama 3B 与远程 OpenAI 兼容 API 按 `ModelRouter` 分层路由
- 核心能力：手写 Planner-Executor-Verifier 状态机、MCP 工具契约、上下文工程、三维限流、预算预扣与幂等结算、四重预算熔断、逐步 trace 回放、40 条评测集回归与三档 A/B
- 企业级工程能力：结构化 JSON 日志与 `X-Request-ID` 关联、统一错误码、恒定时间 token 比较、请求体与入参校验、客户端预算提权防护、SSE 缓冲硬上限、`Ledger.tasks` TTL 回收与容量上限、独立回环 `pprof` 剖析、优雅关闭、`/healthz?probe=ready` readiness 探针、CI 双端门禁

## 目录结构

```text
StarAgent/                      仓库根（仅 .gitignore / LICENSE / README.md）
└── agent-harness/              项目根目录（本 README 所在目录）
    ├── README.md               项目总入口
    ├── docs/                   00-07 方案文档、落地进度、集群化设计与面试边界手册
    ├── .github/workflows/ci.yml CI 定义（working-directory: agent-harness/server）
    ├── server/                 Go 服务端（独立 Go module）
    │   ├── go.mod / go.sum
    │   ├── .env.example / configs/
    │   ├── cmd/server/         服务入口
    │   ├── cmd/eval/           三档 A/B 评测入口
    │   ├── cmd/bench/          本地并发压测入口
    │   ├── cmd/gateway/        本地回环集群网关（会话一致性哈希 / 探活 / SSE 透传）
    │   ├── scripts/            cluster-local.sh 三副本一键启动
    │   ├── internal/contract/  三端共享 PageSnapshot / Action JSON Schema
    │   ├── internal/config/    本机配置与 .env 加载
    │   ├── internal/model/     OpenAI 兼容 Client + ModelRouter
    │   ├── internal/budget/    预算预扣与幂等结算
    │   ├── internal/ratelimit/ RPM / TPM / 并发三维限流
    │   ├── internal/store/     SQLite trace 与评测结果
    │   ├── internal/executor/  go-rod/rod 受控浏览器池
    │   ├── internal/tools/     mcp-go 工具层
    │   ├── internal/agent/     状态机 + 上下文工程 + PolicyGuard
    │   ├── internal/server/    net/http + SSE 接入层、中间件与指标
    │   ├── internal/pgstore/   PostgreSQL 共享持久层与任务租约（集群模式）
    │   ├── internal/clusterledger/ PG 事务幂等账本（集群模式）
    │   ├── internal/clusterlimit/  Redis Lua 三维限流（集群模式）
    │   ├── internal/clusterbus/    Redis 取消广播与 SSE Streams（集群模式）
    │   ├── internal/logx/      JSON 结构化日志
    │   ├── eval/               表驱动 EvalRunner 与 40 条评测集
    │   └── fixtures/           7 个自建测试 H5 页面
    └── clients/                客户端（与 server/ 平级）
        ├── README.md           多端目录规范与控制面契约
        ├── pc-extension/       Chrome MV3 侧边栏
        └── mobile-webview/     移动端 H5 对话面板（Android WebView 容器）
```

> CI 说明：GitHub Actions 只扫描仓库根 `.github/workflows/`，如需在 GitHub 上自动触发，将 `agent-harness/.github/workflows/ci.yml` 复制到仓库根 `.github/workflows/ci.yml` 即可，`working-directory: agent-harness/server` 已按仓库根解析配置好。

## 快速开始

```bash
cd agent-harness/server
cp .env.example .env                       # 填写 REMOTE_API_KEY
cp configs/local.yaml.example configs/local.yaml
go test ./... -count=1                     # 单元 + 评测回归
go run ./cmd/server                        # 需本机有 Chromium
```

客户端联调：Chrome 加载 `agent-harness/clients/pc-extension`，或在浏览器打开 `agent-harness/clients/mobile-webview/index.html`；两端均需填写 `HARNESS_LOCAL_TOKEN`。

服务端接口（均只监听 `127.0.0.1`）：

| 接口 | 说明 |
|---|---|
| `GET /healthz?probe=ready` | 存活/就绪探针；`ready` 模式检查 SQLite，异常返回 `503` |
| `POST /tasks` | 提交任务（幂等 `task_id`），返回 `202`；已存在返回 `200` 幂等结果；三维限流触发时同步 `429`（`Retry-After` / `dimension` / `rate_limited`，不落库可直接重试） |
| `GET /tasks?limit=20` | 历史任务列表（叠加内存实时态） |
| `GET /tasks/{id}` | 单个任务状态与结果 |
| `GET /tasks/{id}/events` | SSE 流式进度，支持 `Last-Event-ID` 续传；缓冲过期返回 `410` 引导走 trace |
| `GET /tasks/{id}/trace` | 逐步 trace 回放 |
| `GET /tasks/{id}/usage` | 预算账本：已用 token/成本/步数、剩余额度与逐步明细 |
| `GET /metrics` | 运行时指标：并发/SSE 订阅/`rate_limited` 计数/限流水位/预算消耗/账本回收水位/`profiling` 状态/零外部缓存标记 |
| `POST /tasks/{id}/cancel` | 显式沿 `context` 取消传播；客户端断开 SSE 不会取消任务 |

本地 token 通过 `Authorization: Bearer <token>` 校验；EventSource 支持 `?token=` 查询参数（仅回环监听）。

## 账本 TTL 回收与 pprof 剖析

`Ledger.tasks` 是内存态账本（`/tasks/{id}/usage` 的数据源）：已结算账户默认保留 `600s`，超过 `4096` 个已结算账户时淘汰最旧项；未结算的僵死账户在「TTL + 任务墙钟上限 + 60s 宽限期」后兜底回收。后台 janitor 每 `60s` 扫一次，请求准入与 `/metrics` 也会触发惰性回收；全局远程累计用量不随回收清零，避免绕过远程预算上限。回收后历史任务仍可通过 SQLite 的 `/tasks/{id}`、`/tasks/{id}/trace` 查询。可用 `HARNESS_LEDGER_TTL_SEC` / `HARNESS_LEDGER_MAX_TASKS` / `HARNESS_LEDGER_SWEEP_INTERVAL_SEC` 调整。

`pprof` 默认开在独立回环端口 `127.0.0.1:6060`（不混入主 SSE 端口，配置强制回环校验），可通过 `HARNESS_PPROF_ENABLED=false` 关闭或 `HARNESS_PPROF_ADDR` 改端口；启用 `HARNESS_LOCAL_TOKEN` 时需附带 `?token=` 或 Bearer 头：

```bash
go tool pprof "http://127.0.0.1:6060/debug/pprof/profile?seconds=30"          # CPU
go tool pprof "http://127.0.0.1:6060/debug/pprof/heap?gc=1"                   # 堆内存
curl "http://127.0.0.1:6060/debug/pprof/goroutine?debug=1&token=$HARNESS_LOCAL_TOKEN"
```

## 跨副本集群模式（可选）

`cluster.enabled=false` 时是完全零 Redis 的单机运行时；设为 `true` 后复用本机 Docker 的 Redis 6379（协调面：Lua 三维限流、租约、取消广播、SSE Streams）与 PostgreSQL 5433（持久面：任务/trace/幂等账本/全局远程预算），客户端契约与 429/usage/trace 完全不变。`config.Validate` 强制所有地址仅回环，DSN 只从 `.env` 的 `HARNESS_POSTGRES_DSN` 读取：

```bash
cd agent-harness/server
export HARNESS_POSTGRES_DSN='postgres://<user>:<pass>@127.0.0.1:5433/postgres?sslmode=disable'
export HARNESS_LOCAL_TOKEN='change-me-local-token'
./scripts/cluster-local.sh          # 3 副本 8081-8083 + 网关 8080，pprof 6061-6063
curl http://127.0.0.1:8080/gateway/healthz
HARNESS_TEST_POSTGRES_DSN="$HARNESS_POSTGRES_DSN" go test -tags=integration -p 1 ./... -count=1
```

会话级执行器按 `session_id` 长驻 tab：同 URL 复用、URL 变更或新 owner 接管时重建并发送 `SESSION_REBOUND` 事件；租约过期后健康副本在客户端同 `task_id` 幂等重试时自动接管（`auto_takeover=true`、`max_attempts=3`，超限标记 `failed(LEASE_EXPIRED)`），通过每步 owner 校验与 `step_seq` 单调续写防双跑。

实测（真实 Redis/PG，64 并发 / `max_concurrent=8`）：`accepted=8`、`429=56`、`max_inflight=8`、零租约泄漏、每任务恰 1 条 trace；接管实测 `attempt=2`、旧主 `ErrLeaseLost` 不覆盖状态/不关 SSE 流；设计、分期与边界详见 `docs/06-跨副本集群化方案.md`。

## 三档 A/B 评测

40 条全自建本地 fixtures（`form_fill 14 / extract 10 / exception 8 / convergence 8`），规则断言、零外网依赖（在 `agent-harness/server/` 下执行）：

```bash
cd agent-harness/server
go run ./cmd/eval -stub -policy hybrid -db ""                 # 离线确定性自检
go run ./cmd/eval -policy remote_only -run-id baseline-remote  # 真实 Chromium + 远程 API
go run ./cmd/eval -policy local_only  -run-id baseline-local   # 本机 Ollama 3B
go run ./cmd/eval -policy hybrid      -run-id baseline-hybrid  # 本地摘要 + 远程规划
go run ./cmd/eval -compare baseline-local,baseline-hybrid,baseline-remote
```

成绩单写入 `agent-harness/server/data/harness.db`（成功率 / 平均步数 / 平均 token / 成本 / 熔断率 / P95），`-out` 可导出 JSON。

## 本地并发压测

`cmd/bench` 默认在进程内起 stub 运行时（不需要 Chromium、模型 API 或 Redis），也可 `-target http://127.0.0.1:8080` 压测真实服务：

```bash
cd agent-harness/server
go run ./cmd/bench -requests 64 -concurrency 16 -max-concurrent 8 -tpm 10000000 -out ./data/bench-limited.json
go run ./cmd/bench -requests 64 -concurrency 16 -max-concurrent 32 -tpm 10000000 -out ./data/bench-relaxed.json
HARNESS_POSTGRES_DSN='postgres://<user>:<pass>@127.0.0.1:5433/postgres?sslmode=disable' \
  go run ./cmd/bench -cluster -requests 64 -concurrency 16 -max-concurrent 8 -tpm 10000000
```

输出成功率、`rate_limited`（HTTP 429 快速拒绝数）、吞吐、P50/P95/P99 延迟与 `/metrics` 水位；`-cluster` 进程内拉起多副本连本机 Redis+PG 并自动清理数据，stub 模式数字仅反映接入层与治理链路，不含真实模型与浏览器耗时。

## 客户端交互（PC 扩展 / 移动端 H5）

两端共用同一套设计系统与 HTTP+SSE 契约：深浅主题、连接就绪探针、token 显隐、字数统计与快捷示例、提交加载态、`Ctrl+Enter` 提交、结构化日志与时间标签、自动滚动/复制/清空、`/usage` 成本与预算进度条、历史搜索与状态筛选、trace 一键回看、Toast 反馈与键盘可达。PC 端 `manifest.json` 要求 Chrome ≥ 114；移动端支持 `window.HarnessBridge.getConfig()` 注入本机地址与 token。

## 面试高频边界与处理

`docs/07-面试高频边界与处理手册.md` 按 8 大类（接入安全、并发限流、预算幂等、Agent 循环与上下文、模型路由、SSE 与取消、集群一致性、现场验证命令）整理了 37 个高频边界问题，每题给出处理机制、精确代码锚点与验证方式，并单独列出明确未覆盖的边界。
