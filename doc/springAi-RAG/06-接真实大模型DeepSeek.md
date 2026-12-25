# 06-接真实大模型 DeepSeek

> 上一篇：`05-中文BM25与RRF混合检索.md`
> 下一篇：`07-持久化与知识库管理.md`

**这是二期第二篇。做完这篇，你的系统就是一个真正能用的知识库问答系统了。**

---

## 一、这个任务从 0 到 1 要做什么

### 1.1 一句话目标

**把 Mock 模型换成真的 DeepSeek，让回答由大模型生成，并加上流式输出。**

### 1.2 换掉之后，链路会变什么样

```
现在（Mock）：
  检索 → 组装 Prompt → Mock 回显前 200 字 → 结束

换掉之后：
  检索 → 组装 Prompt → DeepSeek 生成 → 逐字流式返回 → 附带引用
```

**最大的变化**：Mock 是"确定性的"，真实模型是"不确定的"。
同一份资料，同一个问题，模型可能给出不同的表述。

**这会带来新问题**：
- 模型会不会不遵守"只用资料回答"的指令？
- 模型会不会忘记标引用？
- 回答质量怎么评估？

### 1.3 拆开看是四件事

| 阶段 | 做什么 | 关键点 |
|---|---|---|
| ① 换依赖 | 加 `spring-ai-starter-model-deepseek` | api-key 用环境变量，别进仓库 |
| ② 换 bean | 删 `ChatConfig` 或用 Profile | **两个 ChatModel bean 会冲突** |
| ③ 改配置 | `spring.ai.model.chat: deepseek` | 模型名、base-url、超时 |
| ④ 流式输出 | `.call()` → `.stream().content()` | SSE 端点 + 事件序列 |

---

## 二、关键设计决策

### 2.1 决策 1：api-key 绝不进仓库

```yaml
# ❌ 绝对不要这样
spring:
  ai:
    deepseek:
      api-key: sk-xxxxxxxx
```

**正确做法**：

```yaml
spring:
  ai:
    deepseek:
      api-key: ${DEEPSEEK_API_KEY}
```

然后在系统环境变量里配：

```powershell
[Environment]::SetEnvironmentVariable("DEEPSEEK_API_KEY", "sk-你的key", "User")
```

**同时确保 `.gitignore` 里有**：

```gitignore
.env
application-local.yml
```

### 2.2 决策 2：Profile 隔离 Mock 和真实模型

**这是本篇最容易踩的坑**，参考项目的做法是：

```java
@Bean
@Profile("mock")
public ChatModel mockChatModel() {
    return new MockChatModel("mock-chat");
}
```

**加 `@Profile("mock")` 后**：

| 启动方式 | 生效的 ChatModel |
|---|---|
| `mvn spring-boot:run`（默认 profile） | DeepSeekChatModel（自动装配） |
| `mvn spring-boot:run -Dspring-boot.run.profiles=mock` | MockChatModel |

**好处**：不用改代码就能切换，也不会有 bean 冲突。

### 2.3 决策 3：流式用 `.stream()` 而不是 `.call()`

```java
// 同步：等全部生成完
String answer = chatClient.prompt().system(system).user(q).call().content();

// 流式：逐块返回
Flux<String> stream = chatClient.prompt().system(system).user(q).stream().content();
```

**为什么用流式**：生成一段话可能要 5~20 秒。同步的话用户盯着转圈 20 秒，
体验很差。流式能立刻看到第一个字。

**注意**：`MockChatModel` 只实现了 `call()`，调 `stream()` 会抛
`UnsupportedOperationException`。所以用 Mock 时要么同步调，要么给 Mock 也实现 `stream()`。

### 2.4 决策 4：SSE 事件要能表达"元信息 → 增量 → 引用 → 结束"

参考项目的事件序列（设计得不错，值得抄）：

| 事件 | 载荷 | 时机 |
|---|---|---|
| `meta` | requestId, sessionId, denseHits, sparseHits, fusedHits | 开始时立刻发，让前端显示"找到 N 条" |
| `delta` | text | 每收到一块增量 |
| `citation` | index, docId, chunkId, docName, snippet, score | 检索到引用时 |
| `done` | messageId, sessionId, confidence, refused, usage | 正常结束 |
| `error` | code, message | 出错 |

**为什么要有 `meta`**：前端能立刻告诉用户"检索到 5 条相关资料"，
比用户干等好得多。

---

## 三、代码

### 3.1 `pom.xml` 加依赖

```xml
<dependency>
    <groupId>org.springframework.ai</groupId>
    <artifactId>spring-ai-starter-model-deepseek</artifactId>
</dependency>
```

> ⚠️ Spring AI 1.0.0 的 DeepSeek starter 坐标需要确认。
> 官方文档：`https://docs.spring.io/spring-ai/reference/api/chat/deepseek-chat.html`
> 如果 `deepseek` 坐标不存在，可以用 OpenAI 兼容模式：
>
> ```xml
> <dependency>
>     <groupId>org.springframework.ai</groupId>
>     <artifactId>spring-ai-starter-model-openai</artifactId>
> </dependency>
> ```
> ```yaml
> spring:
>   ai:
>     openai:
>       api-key: ${DEEPSEEK_API_KEY}
>       base-url: https://api.deepseek.com
>       chat:
>         options:
>           model: deepseek-chat
> ```

**DeepSeek 兼容 OpenAI API**，用 OpenAI starter + 改 base-url 是最稳的做法。

### 3.2 `application.yml`

```yaml
spring:
  ai:
    model:
      chat: deepseek        # 触发 DeepSeekChatModel 自动装配
    deepseek:
      api-key: ${DEEPSEEK_API_KEY}
      chat:
        options:
          model: deepseek-chat
          temperature: 0.3   # RAG 场景要低温度，减少发挥
          max-tokens: 2000

rag:
  top-k: 5
  dense-top-k: 20
  sparse-top-k: 20
  rrf-k: 60
  score-threshold: 0.30
  stream-timeout-ms: 180000
```

**`temperature: 0.3` 的理由**：RAG 的答案是"从资料里找"，不是"创作"。
温度高会引出资料里没有的内容——**这正是 RAG 最要避免的**。

参考项目也是低温度（`temperature: 0.2`）。

### 3.3 `ChatConfig` 加 Profile

```java
package com.xiaoli.rag.config;

import org.springframework.ai.chat.model.ChatModel;
import org.springframework.context.annotation.Bean;
import org.springframework.context.annotation.Configuration;
import org.springframework.context.annotation.Profile;

/**
 * 注册 MockChatModel（仅 mock profile 生效）。
 *
 * <p>加了 @Profile("mock") 后：
 * - 默认启动：Spring AI 自动装配 DeepSeekChatModel
 * - mock 启动：这里注册 MockChatModel
 * 避免出现两个 ChatModel bean 导致注入歧义。
 */
@Configuration
public class ChatConfig {

    @Bean
    @Profile("mock")
    public ChatModel mockChatModel() {
        return new MockChatModel("mock-chat");
    }
}
```

### 3.4 流式问答接口

`src/main/java/com/xiaoli/rag/web/ChatStreamController.java`

```java
package com.xiaoli.rag.web;

import com.xiaoli.rag.chat.ChatService;
import com.xiaoli.rag.chat.ChatResponse;
import org.springframework.http.MediaType;
import org.springframework.web.bind.annotation.PostMapping;
import org.springframework.web.bind.annotation.RequestBody;
import org.springframework.web.bind.annotation.RequestMapping;
import org.springframework.web.bind.annotation.RestController;
import org.springframework.web.servlet.mvc.method.annotation.SseEmitter;

import java.util.List;
import java.util.Map;
import java.util.UUID;

/**
 * 流式问答接口（SSE）。
 *
 * <p>事件序列：meta → delta* → citation* → done
 */
@RestController
@RequestMapping("/api/chat")
public class ChatStreamController {

    private final ChatService chatService;

    public ChatStreamController(ChatService chatService) {
        this.chatService = chatService;
    }

    @PostMapping(value = "/stream", produces = MediaType.TEXT_EVENT_STREAM_VALUE)
    public SseEmitter stream(@RequestBody ChatRequest request) {
        SseEmitter emitter = new SseEmitter(180_000L);
        String requestId = UUID.randomUUID().toString();

        try {
            if (request == null || request.question() == null || request.question().isBlank()) {
                emitter.completeWithError(new IllegalArgumentException("question 不能为空"));
                return emitter;
            }

            // 先同步算完检索 + 拒答判定，meta 事件能立刻带上命中数
            ChatResponse prepared = chatService.prepare(request.question(), request.topK());

            send(emitter, "meta", Map.of(
                    "requestId", requestId,
                    "refused", prepared.refused(),
                    "citations", prepared.citations().size()));

            if (prepared.refused()) {
                send(emitter, "delta", Map.of("text", prepared.answer()));
                send(emitter, "done", Map.of("requestId", requestId, "refused", true));
                emitter.complete();
                return emitter;
            }

            prepared.citations().forEach(citation ->
                    send(emitter, "citation", Map.of(
                            "index", citation.index(),
                            "docName", citation.docName(),
                            "snippet", citation.snippet(),
                            "score", citation.score())));

            chatService.stream(prepared, emitter);
            send(emitter, "done", Map.of("requestId", requestId, "refused", false));
            emitter.complete();
        } catch (Exception e) {
            send(emitter, "error", Map.of("code", 50000, "message", String.valueOf(e.getMessage())));
            emitter.complete();
        }
        return emitter;
    }

    private void send(SseEmitter emitter, String event, Object data) {
        try {
            emitter.send(SseEmitter.event().name(event).data(data));
        } catch (Exception e) {
            throw new IllegalStateException("SSE 发送失败", e);
        }
    }

    public record ChatRequest(String question, Integer topK) {
    }
}
```

### 3.5 `ChatService` 加两个方法

```java
    /**
     * 只做检索 + 阈值判定 + 上下文组装，不调模型。
     * 用于流式：先把命中信息（meta / citation）立刻发出去。
     */
    public PreparedChat prepare(String question, Integer topK) {
        String q = question == null ? "" : question.trim();
        if (q.isEmpty()) {
            throw new IllegalArgumentException("问题不能为空");
        }

        List<Hit> hits = retrievalService.search(q, topK != null ? topK : props.getTopK());
        double threshold = props.getScoreThreshold();

        if (hits.isEmpty() || hits.get(0).fusedScore() < threshold) {
            return new PreparedChat(
                    "在知识库中未找到与该问题相关的资料。"
                            + "建议补充相关文档，或换用更具体的关键词重试。",
                    List.of(),
                    true,
                    null,
                    null);
        }

        List<Citation> citations = citationBuilder.build(hits);
        String context = citationBuilder.context(hits);
        String system = SYSTEM_PROMPT.replace("{{context}}", context);
        return new PreparedChat(null, citations, false, system, q);
    }

    /** 基于已准备好的上下文流式生成。 */
    public void stream(PreparedChat prepared, SseEmitter emitter) {
        chatClient.prompt()
                .system(prepared.system())
                .user(prepared.question())
                .stream()
                .content()
                .subscribeOn(Schedulers.boundedElastic())
                .subscribe(
                        delta -> {
                            try {
                                emitter.send(SseEmitter.event()
                                        .name("delta")
                                        .data(Map.of("text", delta)));
                            } catch (Exception ignored) {
                                // 客户端已断开
                            }
                        },
                        error -> {
                            try {
                                emitter.send(SseEmitter.event().name("error")
                                        .data(Map.of("code", 50000,
                                                "message", String.valueOf(error.getMessage()))));
                            } catch (Exception ignored) {
                            }
                            emitter.complete();
                        });
    }

    /** 准备阶段的结果。 */
    public record PreparedChat(String answer, List<Citation> citations, boolean refused,
                               String system, String question) {
    }
```

### 3.6 Mock 也要支持流式（可选）

如果你想在 mock 模式下也测流式：

```java
    @Override
    public Flux<ChatResponse> stream(Prompt prompt) {
        String text = answer(prompt);
        // 按 10 个字符一批吐出去，模拟流式
        return Flux.fromIterable(text.split("(?<=。)|(?<=，)"))
                .map(chunk -> new ChatResponse(List.of(new Generation(new AssistantMessage(chunk)))));
    }
```

---

## 四、验证

### 4.1 切换到 mock 模式先确认没坏

```powershell
mvn -B spring-boot:run "-Dspring-boot.run.profiles=mock"
```

```powershell
curl.exe -X POST "http://localhost:8080/api/chat" `
  -H "Content-Type: application/json" `
  -d '{"question":"采购订单审批流有几级？"}'
```

期望还是 Mock 回显。**说明 Profile 隔离生效了。**

### 4.2 切到真实模型

```powershell
# 确认 key 在环境变量里
$env:DEEPSEEK_API_KEY
```

```powershell
mvn -B spring-boot:run
```

### 4.3 验证引用编号对齐

```powershell
curl.exe -X POST "http://localhost:8080/api/chat" `
  -H "Content-Type: application/json" `
  -d '{"question":"采购订单审批流有几级？"}'
```

**重点看回答里有没有 `[1]`**：

```json
{
  "answer": "采购订单审批分为三级：\n1. 5万元以下由部门经理审批[1]\n2. 5万~20万元追加财务总监[1][3]\n3. 超过20万元需总经理[3]",
  "citations": [
    {"index":1,"docName":"erp-requirements.md","snippet":"...","score":0.7331},
    {"index":2,"docName":"erp-requirements.md","snippet":"...","score":0.6633}
  ],
  "refused": false
}
```

**关键检查**：回答里的 `[3]` 是否超出了 citations 的数量。如果出现 `[5]` 但 citations 只有 2 条，
说明模型在编造编号——需要在 Prompt 里加强约束。

### 4.4 验证流式

```powershell
curl.exe -N -X POST "http://localhost:8080/api/chat/stream" `
  -H "Content-Type: application/json" `
  -d '{"question":"采购订单审批流有几级？"}'
```

`-N` 是关掉缓冲，不然看不到逐字效果。

期望看到：

```
event:meta
data:{"requestId":"...","refused":false,"citations":2}

event:citation
data:{"index":1,"docName":"erp-requirements.md",...}

event:delta
data:{"text":"采购订单审批"}

event:delta
data:{"text":"分为三级..."}

event:done
data:{"requestId":"...","refused":false}
```

### 4.5 验证拒答

```powershell
curl.exe -X POST "http://localhost:8080/api/chat" `
  -H "Content-Type: application/json" `
  -d '{"question":"今天天气怎么样？"}'
```

期望 `refused: true`，回答是拒答文案。

**注意**：拒答时**不应该**调用大模型（省钱且避免幻觉）。检查日志里有没有 `stream` 调用。

---

## 五、坑

### 坑 1：两个 `ChatModel` bean → NoUniqueBeanDefinitionException

**症状**：

```
***************************
APPLICATION FAILED TO START
***************************
Description:
Parameter 0 of constructor in ChatService required a single bean, but 2 were found:
  - deepSeekChatModel
  - mockChatModel
```

**解法**（任选）：
1. 给 Mock bean 加 `@Profile("mock")`
2. 直接删掉 `ChatConfig`
3. 用 `@Primary` 标一个（不推荐，会掩盖问题）

### 坑 2：`spring.ai.model.chat=none` 时不会自动装配任何模型

如果你没改这个值，又想用 DeepSeek，**不会有任何 ChatModel bean**：

```
Parameter 0 of constructor in ChatService required a single bean, but 0 were found
```

**解法**：改成 `spring.ai.model.chat: deepseek`（或 `openai`）。

### 坑 3：DeepSeek 不认 `spring.ai.model.chat=deepseek`

**症状**：报 "no qualifying bean of type ChatModel"。

**原因**：Spring AI 1.0.0 的自动装配条件检查的是 `spring.ai.model.chat` 的值，
但不同 starter 的 key 名可能不一致。

**最稳的做法**：用 **OpenAI 兼容模式**（DeepSeek 兼容 OpenAI API）：

```yaml
spring:
  ai:
    model:
      chat: openai
    openai:
      api-key: ${DEEPSEEK_API_KEY}
      base-url: https://api.deepseek.com
      chat:
        options:
          model: deepseek-chat
```

### 坑 4：Mock 的 `stream()` 没实现

```java
@Override
public Flux<ChatResponse> stream(Prompt prompt) {
    throw new UnsupportedOperationException("mock 不支持流式");
}
```

用 mock 模式测流式接口会 500。**要么给 Mock 实现 `stream()`，要么别用 mock 测流式。**

### 坑 5：SSE 客户端断开后线程还在跑

`Flux.subscribe()` 建立的订阅不会因为客户端断开而自动取消。

**解法**：

```java
Disposable disposable = stream.subscribe(...);
emitter.onCompletion(() -> disposable.dispose());
emitter.onTimeout(() -> disposable.dispose());
emitter.onError(e -> disposable.dispose());
```

不这么做的话，客户端关了页面，后台还在烧 token。

### 坑 6：`temperature` 设太高导致幻觉

RAG 场景 `temperature` 应该 ≤ 0.3。

**表现**：模型会"补充"资料里没有的细节，甚至编造具体数字。

**如果已经出现了**：先检查 Prompt 里有没有"不得使用常识补充"这条规则，
再把 temperature 降到 0.1。

### 坑 7：API 额度/限流

DeepSeek 有并发限制和速率限制。

**症状**：`429 Too Many Requests` 或 `RateLimitError`。

**解法**：加重试（Spring AI 有 `RetryTemplate` 配置）或在 `ChatService` 里做简单退避。

---

## 六、其它解决方案（模型层）

### 6.1 模型选择

| 模型 | 特点 | 适合 |
|---|---|---|
| **deepseek-chat** | 便宜、快 | 日常问答 |
| deepseek-reasoner | 带思维链，更准但慢 | 复杂推理 |
| qwen-plus / qwen-max | 阿里，中文好 | 中文场景 |
| glm-4 | 智谱，中文好 | 中文场景 |
| 本地 Ollama | 不花钱、不外传 | 涉密数据 |

**RAG 场景选模型的标准**：
1. 中文能力（资料是中文的）
2. 指令遵循能力（必须严格按引用回答）
3. 成本
4. 上下文长度（资料可能很长）

### 6.2 换 Ollama 本地模型

```yaml
spring:
  ai:
    model:
      chat: ollama
    ollama:
      base-url: http://localhost:11434
      chat:
        options:
          model: qwen2.5:7b
```

```powershell
ollama pull qwen2.5:7b
```

**优点**：数据不出本机；**缺点**：要显卡，7B 模型至少 8GB 显存。

### 6.3 多模型路由

不同问题用不同模型：

```
简单问题（能直接命中且分数很高） → 小模型 / 缓存
复杂问题（多跳、需要推理）       → 大模型
```

参考项目暂时没做，但列在了 roadmap 里。

### 6.4 缓存

同一个问题反复问，每次都调模型浪费钱。

```yaml
spring:
  ai:
    cache:
      enabled: true
      cache-names: chat
      cache-ttl: 1h
```

**注意**：缓存 key 包含完整 Prompt，所以"资料变了"不会自动让缓存失效。
生产环境要自己管理失效逻辑。

---

## 七、踩坑总表（截至本步）

| # | 坑 | 症状 | 解决 |
|---|---|---|---|
| 31 | **两个 ChatModel bean** | NoUniqueBeanDefinitionException | `@Profile("mock")` |
| 32 | **`chat=none` 不装配** | 找不到 ChatModel bean | 改成 `deepseek`/`openai` |
| 33 | **DeepSeek starter key 不对** | 仍然找不到 bean | 用 OpenAI 兼容模式 + base-url |
| 34 | **Mock 没实现 stream()** | 500 UnsupportedOperationException | 实现它，或别用 mock 测流式 |
| 35 | **SSE 断开不取消订阅** | 后台空转烧 token | `emitter.onCompletion(() -> disposable.dispose())` |
| 36 | **temperature 太高** | 模型编造资料外的内容 | 降到 0.1~0.3 |

---

## 八、下一步

### 第 07 步：持久化与知识库管理

- PostgreSQL + Flyway（需要启 Docker Desktop）
- `chunk` 表作为**唯一事实源**，向量库变成可重建的缓存
- 支持 PDF/DOCX 解析 + 页码定位
- 多知识库隔离（`kb_id`）
- Prompt 模板存表，支持热更新和版本回滚

**到这里整套教程就完整了。**
一个能上传文档、能提问、能给出带引用回答、带流式输出、用混合检索、
数据持久化的企业知识库系统——全部手敲一遍。
