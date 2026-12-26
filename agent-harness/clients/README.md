# clients/ · 多端客户端目录

AgentHarness 在项目根目录采用 **server/ 与 clients/ 平级分离**：

```text
.                       项目根目录
├── server/             Go 服务端（独立 Go module，含 cmd/ internal/ eval/ fixtures/）
├── clients/            ← 所有客户端/前端都放这里
│   ├── pc-extension/   PC Chrome MV3 侧边栏（对话下单 / SSE 进度 / 停止取消）
│   ├── mobile-webview/ 移动端 H5 对话面板（Android WebView 容器加载）
│   └── desktop/        [预留] 桌面壳
├── docs/               方案文档与进度
└── README.md           总入口
```

## 分离边界

- `server/` 是自包含的 Go module（go.mod 在 `server/` 下），`go test ./...` 在 `server/` 内执行；
- `clients/` 与 `server/` 平级，不含任何 Go 代码，只通过本机 HTTP + SSE 契约通信；
- 两端可独立演进：后续若要拆成独立仓库，直接分别推送 `server/` 与 `clients/` 即可，无需再改路径。

## 统一控制面契约（所有客户端共用）

所有客户端只说同一套 HTTP + SSE 协议，不直接依赖 Go 内部包：

| 接口 | 用途 |
|---|---|
| `POST /tasks` | 提交任务，返回 `task_id`（幂等键）；重复提交返回已完成结果而非重跑；三维限流触发时同步 `429` + `Retry-After`，任务未入队可直接重试 |
| `GET /tasks?limit=20` | 历史任务列表（含实时 running 状态） |
| `GET /tasks/{id}` | 单个任务状态与结果 |
| `GET /tasks/{id}/events` | SSE 订阅 `step / snapshot / result / error`，支持 `Last-Event-ID` 续传；缓冲过期返回 `410` |
| `GET /tasks/{id}/trace` | 逐步 trace 回放 |
| `GET /tasks/{id}/usage` | 预算与成本明细（已用 / 剩余额度 / 逐步 token 与费用） |
| `POST /tasks/{id}/cancel` | 显式停止任务；断开 SSE 不会取消任务，支持多端同时观察 |

鉴权：`Authorization: Bearer <token>`；EventSource 无法设置自定义头，仅在本机回环监听下允许 `?token=`。
token 不写死在前端：PC 端用 `chrome.storage.local`，移动端用 `localStorage` 或 Android WebView 桥接注入。

数据结构以 `internal/contract` 的 `TaskRequest / PageSnapshot / Action / StepTrace` 为准。

## MVP 与 V2 的执行位置

| 阶段 | 控制面 | 执行面 |
|---|---|---|
| MVP（当前） | `clients/pc-extension`、`clients/mobile-webview` | 服务端 `internal/executor` 的受控 Chromium |
| V2 | 同上 + 跨端租约 | 可按租约在端侧 WebView / 扩展内执行 |

因此 MVP 阶段客户端不需要实现 DOM 操作；先把「下单 → 看进度 → 停止 → 回放」这条链路统一，再谈多端接管。
