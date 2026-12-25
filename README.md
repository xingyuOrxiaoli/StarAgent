# StarAgent

分支 `rom/dev/agent-harness` 承载 **AgentHarness**：基于 Go 的 Agent 运行时与评测平台（个人求职练手项目，网页是第一个 tool adapter）。

- 全本地运行：`127.0.0.1:8080`，零服务器费用；API Key 只走本机 `.env`
- 全 Go 1.22+，无 Python 运行依赖；本地 Ollama 3B 与远程 OpenAI 兼容 API 按 `ModelRouter` 分层路由
- 核心能力：手写 Planner-Executor-Verifier 状态机、MCP 工具契约、上下文工程、三维限流、预算预扣与幂等结算、三重预算熔断、逐步 trace 回放、40 条评测集回归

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
clients/pc-extension/ Chrome MV3 侧边栏
configs/             本地配置示例
docs/                方案文档
```

## 快速开始

```bash
cp .env.example .env          # 填写远程模型 API Key
cp configs/local.yaml.example configs/local.yaml
go test ./...
go run ./cmd/server
```

## 代码提交commit模板如下

```text
[描述]{修改.gitignore文件} 
[模块变动范围]{SpringAI-RAG}
[问题编号]{无} 
[解决方案]{无} 
[测试建议]{无} 
[相关链接]{无}
```
