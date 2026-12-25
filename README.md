# StarAgent · AgentHarness

分支 `rom/dev/agent-harness-go` 承载 **AgentHarness**：基于 Go 的 Agent 运行时与评测平台（个人求职练手项目，网页是第一个 tool adapter）。

- 全本地运行：`127.0.0.1:8080`，零服务器费用；API Key 只走本机 `.env`
- 全 Go（go.mod 声明 1.23.2，由 toolchain 自动切换），无 Python 运行依赖；本地 Ollama 3B 与远程 OpenAI 兼容 API 按 `ModelRouter` 分层路由
- 核心能力：手写 Planner-Executor-Verifier 状态机、MCP 工具契约、上下文工程、三维限流、预算预扣与幂等结算、三重预算熔断、逐步 trace 回放、40 条评测集回归（当前种子 8 条）

## 目录结构

```text
cmd/server/          服务入口
internal/contract/   三端共享 PageSnapshot / Action JSON Schema
internal/config/     本机配置与 .env 加载
internal/model/      OpenAI 兼容 Client + ModelRouter
internal/budget/     预算预扣与幂等结算
internal/ratelimit/  RPM / TPM / 并发三维限流
internal/store/      SQLite trace 与评测结果
internal/executor/   go-rod/rod 受控浏览器池
internal/tools/      mcp-go 工具层
internal/agent/      状态机 + 上下文工程 + PolicyGuard
internal/server/     net/http + SSE 接入层
eval/                表驱动 EvalRunner 与评测集
fixtures/            自建测试 H5 页面
clients/             多端客户端（目录规范见 clients/README.md）
  pc-extension/       Chrome MV3 侧边栏
  mobile-webview/     移动端 H5 对话面板（Android WebView 容器）
docs/                方案文档与落地说明
```

## 快速开始

```bash
cp .env.example .env                       # 填写 REMOTE_API_KEY
cp configs/local.yaml.example configs/local.yaml
go test ./... -count=1                     # 单元 + 评测回归
go run ./cmd/server                        # 需本机有 Chromium
```

启动后接口：

| 接口 | 说明 |
|---|---|
| `POST /tasks` | 提交任务（幂等 `task_id`），返回 `202`；已存在返回 `200` 幂等结果 |
| `GET /tasks?limit=20` | 历史任务列表（叠加内存实时态） |
| `GET /tasks/{id}` | 单个任务状态与结果 |
| `GET /tasks/{id}/events` | SSE 流式进度，支持 `Last-Event-ID` 续传；缓冲过期返回 `410` 引导走 trace |
| `GET /tasks/{id}/trace` | 逐步 trace 回放 |
| `POST /tasks/{id}/cancel` | 显式沿 `context` 取消传播；客户端断开 SSE 不会取消任务 |

本地 token 通过 `Authorization: Bearer <token>` 校验；EventSource 支持 `?token=` 查询参数（仅回环监听）。
PC 侧边栏与移动端面板均支持下单、实时进度、停止、历史任务与 trace 回看。

## 三档 A/B 评测

40 条全自建本地 fixtures（`form_fill 14 / extract 10 / exception 8 / convergence 8`），规则断言、零外网依赖：

```bash
go run ./cmd/eval -stub -policy hybrid -db ""                 # 离线确定性自检
go run ./cmd/eval -policy remote_only -run-id baseline-remote  # 真实 Chromium + 远程 API
go run ./cmd/eval -policy local_only  -run-id baseline-local   # 本机 Ollama 3B
go run ./cmd/eval -policy hybrid      -run-id baseline-hybrid  # 本地摘要 + 远程规划
go run ./cmd/eval -compare baseline-local,baseline-hybrid,baseline-remote
```

成绩单写入 SQLite（成功率 / 平均步数 / 平均 token / 成本 / 熔断率 / P95），`-out` 可导出 JSON。

## 代码提交commit模板如下

```text
[描述]{修改.gitignore文件} 
[模块变动范围]{SpringAI-RAG}
[问题编号]{无} 
[解决方案]{无} 
[测试建议]{无} 
[相关链接]{无}
```
