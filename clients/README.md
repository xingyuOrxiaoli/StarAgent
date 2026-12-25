# clients/ · 多端客户端目录

AgentHarness 采用**单仓多端（monorepo）**布局：

```text
cmd/server/             Go 服务入口（保持在 module 根，不迁移）
internal/...            Go 运行时、限流、状态机、执行器（保持在 module 根）
clients/                ← 所有客户端/前端都放这里
  pc-extension/         PC Chrome MV3 侧边栏（对话下单 / SSE 进度 / 停止取消）
  mobile-webview/       移动端 H5 对话面板（Android WebView 容器加载）
  desktop/              [预留] 桌面壳
```

## 为什么服务端不要整体移动

- `cmd/` + `internal/` 是 Go 官方推荐布局，`go.mod` 必须留在仓库根；
- 再套一层 `server/` 只会把 import 路径变成 `.../server/internal/...`，不增加任何隔离或复用；
- 客户端统一收敛在 `clients/`，按端一目录，边界已经足够清晰。

## 统一控制面契约（所有客户端共用）

所有客户端只说同一套 HTTP + SSE 协议，不直接依赖 Go 内部包：

| 接口 | 用途 |
|---|---|
| `POST /tasks` | 提交任务，返回 `task_id`（幂等键）；重复提交返回已完成结果而非重跑 |
| `GET /tasks?limit=20` | 历史任务列表（含实时 running 状态） |
| `GET /tasks/{id}` | 单个任务状态与结果 |
| `GET /tasks/{id}/events` | SSE 订阅 `step / snapshot / result / error`，支持 `Last-Event-ID` 续传；缓冲过期返回 `410` |
| `GET /tasks/{id}/trace` | 逐步 trace 回放 |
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
