# 04-Mock 模型与接口联调

> 上一篇：`03-引用组装与问答编排.md`
> 下一篇：`05-中文BM25与RRF混合检索.md`

---

## 一、这个任务从 0 到 1 要做什么

### 1.1 一句话目标

**让整个应用第一次真正跑起来：上传文档能入库，提问能拿到带引用的回答。**

前三篇都在写"零件"，这一篇把它们组装成能跑的产品。

### 1.2 为什么用 Mock 模型而不是直接接 DeepSeek

**RAG 出问题常常不在检索，而在"模型没根据资料回答"。**

如果一开始就用真实大模型，出了问题你分不清：
- 是"没检索到"？
- 还是"检索到了但模型没听指令"？

Mock 模型把变量降到最少：**它只回显你检索到的资料**。
这样你看到引用出现在回答里，就 100% 确认检索和上下文组装是对的。

### 1.3 拆开看是五件事

| 阶段 | 做什么 | 关键点 |
|---|---|---|
| ① Mock 模型 | 实现 `ChatModel` 接口 | 不调任何 API |
| ② 注册 bean | `ChatConfig` | `spring.ai.model.chat=none` 时不自动装配 |
| ③ 启动类 | `RagApplication` | `@SpringBootApplication` + `@EnableAsync` |
| ④ Controller | 上传 + 问答两个接口 | DTO 用 record |
| ⑤ 异常处理 | `GlobalExceptionHandler` | 别让前端收到 HTML 错误页 |

### 1.4 本篇做完能验证什么

```
上传 erp-requirements.md → chunks: 3, totalVectors: 3
问"采购订单审批流有几级？" → 有引用，refused=false
问"今天天气怎么样？"       → refused=true
重启应用                  → totalVectors 还是 3（快照生效）
重复上传同一文件          → totalVectors 还是 3（幂等）
```

---

## 二、关键设计决策

### 2.1 决策 1：`spring.ai.model.chat=none` + 自己注册 bean

Spring AI 的自动装配逻辑是：看到 `spring.ai.model.chat=deepseek` 就创建 `DeepSeekChatModel` bean；
看到 `none` 就**什么都不创建**。

所以练习阶段要自己提供一个 `ChatModel`：

```yaml
spring:
  ai:
    model:
      chat: none
```

```java
@Bean
public ChatModel mockChatModel() {
    return new MockChatModel("mock-chat");
}
```

### 2.2 决策 2：定时炸弹——两个 `ChatModel` bean 会冲突

**这是本篇最容易在第 06 篇踩的坑。**

如果你加了 `spring-ai-starter-model-deepseek` 并把 `chat` 改成 `deepseek`，
但 `ChatConfig` 里还留着 Mock bean：

```
Spring Boot 启动时发现两个 ChatModel 类型的 bean
→ 注入 ChatModel 时歧义
→ NoUniqueBeanDefinitionException
```

**两个解法**（第 06 篇会正式处理）：

| 解法 | 做法 |
|---|---|
| A. 加 Profile | `@Bean @Profile("mock")`，默认 profile 下不生效 |
| B. 直接删 | 接真模型时把 `ChatConfig` 整个删掉 |

参考项目用的是 A：

```java
@Bean
@Profile("mock")
public ChatModel mockChatModel(@Value("${spring.ai.deepseek.chat.options.model:mock-chat}") String modelName) {
    return new MockChatModel(modelName);
}
```

### 2.3 决策 3：接口只收纯文本

```java
@PostMapping
public Map<String, Object> upload(@RequestParam("file") MultipartFile file)
```

用 `new String(file.getBytes(), StandardCharsets.UTF_8)` 读，**只支持 .md / .txt**。

PDF/DOCX 解析是独立关注点，第 07 篇再补。先把 RAG 主链路跑通。

### 2.4 决策 4：`@RestControllerAdvice` 统一异常

Spring Boot 默认把异常返回成 HTML 错误页。前端要解析 JSON 就很烦。

```java
@RestControllerAdvice
public class GlobalExceptionHandler {
    @ExceptionHandler(IllegalArgumentException.class)
    public ResponseEntity<Map<String, Object>> handleBadRequest(...) { ... }
}
```

---

## 三、代码

### 3.1 `src/main/java/com/xiaoli/rag/config/MockChatModel.java`

```java
package com.xiaoli.rag.config;

import org.springframework.ai.chat.messages.AssistantMessage;
import org.springframework.ai.chat.messages.Message;
import org.springframework.ai.chat.messages.UserMessage;
import org.springframework.ai.chat.model.ChatModel;
import org.springframework.ai.chat.model.ChatResponse;
import org.springframework.ai.chat.model.Generation;
import org.springframework.ai.chat.prompt.Prompt;

import java.util.List;

/**
 * 本地假模型：不调任何外部 API，只把"检索到的资料"回显出来。
 *
 * <p>目的是让「检索 → 组装上下文 → 生成回答」这条链路先能跑通、
 * 能观察，之后接真实大模型时不用改业务代码。
 */
public class MockChatModel implements ChatModel {

    private final String modelName;

    public MockChatModel(String modelName) {
        this.modelName = modelName;
    }

    @Override
    public ChatResponse call(Prompt prompt) {
        return new ChatResponse(List.of(new Generation(new AssistantMessage(answer(prompt)))));
    }

    private String answer(Prompt prompt) {
        String question = questionOf(prompt);
        String context = systemTextOf(prompt);

        return "（Mock 模式，未调用真实大模型）\n\n"
                + "问题：「" + question + "」\n\n"
                + "检索到的参考资料（前 200 字）：\n"
                + (context.isEmpty() ? "（无）" : context.substring(0, Math.min(200, context.length())))
                + "\n\n"
                + "本回答由 " + modelName + " 生成，仅用于验证检索与上下文组装链路。\n"
                + "接入真实模型后，这里会变成真正基于资料的作答。";
    }

    private String questionOf(Prompt prompt) {
        return prompt.getInstructions().stream()
                .filter(message -> message instanceof UserMessage)
                .map(Message::getText)
                .reduce((first, second) -> second)
                .orElse("当前问题");
    }

    private String systemTextOf(Prompt prompt) {
        return prompt.getInstructions().stream()
                .filter(message -> !(message instanceof UserMessage))
                .map(Message::getText)
                .reduce("", (a, b) -> a + "\n" + b)
                .trim();
    }
}
```

**注意**：`ChatModel` 接口有 `call` 和 `stream` 两个方法。
只实现 `call` 时，流式调用会抛 `UnsupportedOperationException`。
本教程不用流式，但知道有这回事（第 06 篇接真模型时会用到 `stream()`）。

### 3.2 `src/main/java/com/xiaoli/rag/config/ChatConfig.java`

```java
package com.xiaoli.rag.config;

import org.springframework.ai.chat.model.ChatModel;
import org.springframework.context.annotation.Bean;
import org.springframework.context.annotation.Configuration;

/**
 * 注册 MockChatModel。
 *
 * <p>application.yml 里 spring.ai.model.chat=none 时，
 * Spring AI 不会自动装配任何 ChatModel，这里补一个本地实现。
 *
 * <p>⚠️ 接真实模型时要删掉本类，或给 @Bean 加 @Profile("mock")，
 * 否则会出现两个 ChatModel bean 导致注入歧义。
 */
@Configuration
public class ChatConfig {

    @Bean
    public ChatModel mockChatModel() {
        return new MockChatModel("mock-chat");
    }
}
```

### 3.3 `src/main/java/com/xiaoli/rag/RagApplication.java`

```java
package com.xiaoli.rag;

import org.springframework.boot.SpringApplication;
import org.springframework.boot.autoconfigure.SpringBootApplication;

/**
 * 手敲学习练习：Spring AI 最小 RAG 闭环。
 *
 * <p>目标链路：上传文本 → 分块 → 向量化 → 稠密检索 → 组装 Prompt → 回答。
 * 存储全部在内存（SimpleVectorStore + JSON 快照），不引入数据库。
 */
@SpringBootApplication
public class RagApplication {

    public static void main(String[] args) {
        SpringApplication.run(RagApplication.class, args);
    }
}
```

### 3.4 `src/main/java/com/xiaoli/rag/web/DocumentController.java`

```java
package com.xiaoli.rag.web;

import com.xiaoli.rag.document.DocumentIndexService;
import com.xiaoli.rag.document.VectorStoreManager;
import org.springframework.web.bind.annotation.DeleteMapping;
import org.springframework.web.bind.annotation.GetMapping;
import org.springframework.web.bind.annotation.PathVariable;
import org.springframework.web.bind.annotation.PostMapping;
import org.springframework.web.bind.annotation.RequestMapping;
import org.springframework.web.bind.annotation.RequestParam;
import org.springframework.web.bind.annotation.RestController;
import org.springframework.web.multipart.MultipartFile;

import java.nio.charset.StandardCharsets;
import java.util.Map;

/**
 * 文档入库接口。
 *
 * <p>练习阶段只收纯文本（.md / .txt），先不接 PDF/Tika——
 * 解析器是独立关注点，不该和 RAG 主链路混在一起学。
 */
@RestController
@RequestMapping("/api/documents")
public class DocumentController {

    private final DocumentIndexService indexService;
    private final VectorStoreManager vectors;

    public DocumentController(DocumentIndexService indexService, VectorStoreManager vectors) {
        this.indexService = indexService;
        this.vectors = vectors;
    }

    /**
     * 上传文本文件并索引。
     *
     * <p>curl -X POST http://localhost:8080/api/documents -F "file=@erp-requirements.md"
     */
    @PostMapping
    public Map<String, Object> upload(@RequestParam("file") MultipartFile file) throws Exception {
        if (file.isEmpty()) {
            throw new IllegalArgumentException("上传文件为空");
        }
        String original = file.getOriginalFilename();
        String docName = original == null ? "unnamed" : original;

        String content = new String(file.getBytes(), StandardCharsets.UTF_8);
        int chunks = indexService.index(docName, content);

        return Map.of(
                "docName", docName,
                "chunks", chunks,
                "totalVectors", vectors.count(),
                "status", "READY");
    }

    /** 直接提交文本，不走文件上传。 */
    @PostMapping("/text")
    public Map<String, Object> indexText(@RequestParam("name") String name,
                                         @RequestParam("content") String content) {
        int chunks = indexService.index(name, content);
        return Map.of(
                "docName", name,
                "chunks", chunks,
                "totalVectors", vectors.count(),
                "status", "READY");
    }

    @DeleteMapping("/{docName}")
    public Map<String, Object> delete(@PathVariable String docName) {
        int deleted = indexService.deleteByDoc(docName);
        return Map.of("docName", docName, "deleted", deleted, "totalVectors", vectors.count());
    }

    /** 查看当前向量库规模。 */
    @GetMapping("/stats")
    public Map<String, Object> stats() {
        return Map.of("totalVectors", vectors.count());
    }
}
```

### 3.5 `src/main/java/com/xiaoli/rag/web/ChatController.java`

```java
package com.xiaoli.rag.web;

import com.xiaoli.rag.chat.ChatResponse;
import com.xiaoli.rag.chat.ChatService;
import org.springframework.web.bind.annotation.PostMapping;
import org.springframework.web.bind.annotation.RequestBody;
import org.springframework.web.bind.annotation.RequestMapping;
import org.springframework.web.bind.annotation.RestController;

import java.util.Map;

/**
 * 问答接口。
 *
 * <p>curl -X POST http://localhost:8080/api/chat \
 *   -H "Content-Type: application/json" \
 *   -d '{"question":"采购订单审批流有几级？"}'
 */
@RestController
@RequestMapping("/api/chat")
public class ChatController {

    private final ChatService chatService;

    public ChatController(ChatService chatService) {
        this.chatService = chatService;
    }

    @PostMapping
    public Map<String, Object> chat(@RequestBody ChatRequest request) {
        if (request == null || request.question() == null) {
            throw new IllegalArgumentException("question 不能为空");
        }
        ChatResponse response = chatService.chat(request.question(), request.topK());
        return Map.of(
                "answer", response.answer(),
                "citations", response.citations(),
                "refused", response.refused());
    }

    public record ChatRequest(String question, Integer topK) {
    }
}
```

### 3.6 `src/main/java/com/xiaoli/rag/web/GlobalExceptionHandler.java`

```java
package com.xiaoli.rag.web;

import org.slf4j.Logger;
import org.slf4j.LoggerFactory;
import org.springframework.http.HttpStatus;
import org.springframework.http.ResponseEntity;
import org.springframework.web.bind.annotation.ExceptionHandler;
import org.springframework.web.bind.annotation.RestControllerAdvice;

import java.util.Map;

/**
 * 统一异常处理：把异常翻译成结构化 JSON，
 * 免得前端拿到 Spring 默认的 HTML 错误页。
 */
@RestControllerAdvice
public class GlobalExceptionHandler {

    private static final Logger log = LoggerFactory.getLogger(GlobalExceptionHandler.class);

    @ExceptionHandler(IllegalArgumentException.class)
    public ResponseEntity<Map<String, Object>> handleBadRequest(IllegalArgumentException e) {
        return ResponseEntity.badRequest()
                .body(Map.of("code", 40000, "message", e.getMessage()));
    }

    @ExceptionHandler(Exception.class)
    public ResponseEntity<Map<String, Object>> handleInternal(Exception e) {
        log.error("unhandled error", e);
        return ResponseEntity.status(HttpStatus.INTERNAL_SERVER_ERROR)
                .body(Map.of("code", 50000, "message", String.valueOf(e.getMessage())));
    }
}
```

---

## 四、验证（8 条清单）

### 4.1 启动

```powershell
cd "c:\Users\lxy\Desktop\work\my\agent\L-Agent\SpringAI-RAG"
$env:JAVA_HOME="D:\Program Files (x86)\DevelopmentEnvironment\Java\jdk-17.0.3.1"
$env:Path="$env:JAVA_HOME\bin;$env:Path"

# ⚠️ 必须 cd 到这个目录，模型路径是相对的
mvn -B spring-boot:run
```

**首次启动会下载 DJL 原生库（见第 02 篇的专项说明），耐心等。**

期望日志：

```
Model output names: last_hidden_state
Loaded vector store from ...        ← 有快照时
Started RagApplication in ... seconds
```

### 4.2 准备样本

```powershell
New-Item -ItemType Directory -Force -Path "samples" | Out-Null
Copy-Item "..\..\github\agent\spring-ai-knowledge-base\samples\erp-requirements.md" ".\samples\"
```

### 4.3 上传并索引

```powershell
curl -X POST "http://localhost:8080/api/documents" -F "file=@samples/erp-requirements.md"
```

期望：

```json
{"docName":"erp-requirements.md","chunks":3,"totalVectors":3,"status":"READY"}
```

### 4.4 问相关问题

```powershell
curl -X POST "http://localhost:8080/api/chat" `
  -H "Content-Type: application/json" `
  -d '{"question":"采购订单审批流有几级？"}'
```

期望：`refused: false`，`citations` 有 3 条，每条带 `docName` 和 `score`。

### 4.5 问无关问题（测拒答）

```powershell
curl -X POST "http://localhost:8080/api/chat" `
  -H "Content-Type: application/json" `
  -d '{"question":"今天天气怎么样？"}'
```

期望：`refused: true`，`citations` 为空数组。

### 4.6 测阈值生效

把 `application.yml` 里的 `score-threshold` 改成 `0.99`，重启，再问 4.4 那个**相关问题**。

期望：也变成 `refused: true`。这证明阈值真的在起作用。

**改完记得改回 `0.30`。**

### 4.7 重启验证快照

停掉应用，重新 `mvn spring-boot:run`，然后：

```powershell
curl "http://localhost:8080/api/documents/stats"
```

期望：`{"totalVectors":3}`。

**如果变成 0，说明 `AiConfig` 里的 `store.load(file)` 没生效。**

### 4.8 重复上传验证幂等

```powershell
curl -X POST "http://localhost:8080/api/documents" -F "file=@samples/erp-requirements.md"
curl "http://localhost:8080/api/documents/stats"
```

期望：`totalVectors` 还是 **3**，不是 6。

**如果变成 6，说明 vectorId 不是确定性生成的。**

### 4.9 验证清单表

| # | 检查项 | 期望 | 不对时查哪里 |
|---|---|---|---|
| 1 | `mvn test` | 5 个测试全绿 | 01 篇 |
| 2 | 应用启动 | `Started RagApplication` | 模型路径 / DJL |
| 3 | 上传 MD | `chunks: 3` | 分块参数 |
| 4 | 问相关问题 | 有引用，`refused:false` | 阈值 / 检索 |
| 5 | 问无关问题 | `refused:true` | 阈值判定 |
| 6 | 阈值调 0.99 | 相关问题也拒答 | `score-threshold` 配置 |
| 7 | 重启应用 | 向量数还是 3 | `AiConfig` 的 `load()` |
| 8 | 重复上传 | 向量数还是 3 | `vectorId` 确定性 |

---

## 五、坑

### 坑 1：必须 `cd` 到工程目录才能启动

模型路径 `file:./models/bge-small-zh/model.onnx` 是**相对于启动时的工作目录**。

从别的目录启动 → `TransformersEmbeddingModel` 初始化失败 → 应用起不来。

### 坑 2：`Map.of()` 不接受 null

```java
// 如果 response.answer() 是 null，这里直接 NPE
Map.of("answer", response.answer(), "citations", ..., "refused", ...)
```

真要健壮用 `HashMap`。

### 坑 3：`@PathVariable` 吞掉 `.md` 后缀

```powershell
curl -X DELETE "http://localhost:8080/api/documents/erp-requirements.md"
```

Spring MVC 默认把 `.md` 当扩展名去掉，匹配不上 `{docName}` → **404**。

**解法**：

```java
@DeleteMapping("/{docName:.+}")     // 允许带点的路径参数
```

或者改用 query 参数：`DELETE /api/documents?name=xxx`。

### 坑 4：`@RequestParam("content")` 传长文本会超 URL 长度

`POST /api/documents/text?content=...` 是 GET 风格的长 URL，内容长了会被截断。

**只用于短文本调试**，正式用文件上传接口。

### 坑 5：PowerShell 的 `curl` 是别名

Windows PowerShell 里 `curl` 是 `Invoke-WebRequest` 的别名，参数语法不同。

**用 `curl.exe`**：

```powershell
curl.exe -X POST "http://localhost:8080/api/chat" `
  -H "Content-Type: application/json" `
  -d '{"question":"测试"}'
```

或者直接用 `Invoke-RestMethod`：

```powershell
Invoke-RestMethod -Uri "http://localhost:8080/api/chat" `
  -Method Post -ContentType "application/json" `
  -Body '{"question":"测试"}'
```

### 坑 6：中文乱码（控制台）

Spring Boot 日志里的中文在 PowerShell 可能显示为 `???`。
**不影响功能**，是控制台编码问题。

要正常显示：

```powershell
$env:JAVA_TOOL_OPTIONS="-Dfile.encoding=UTF-8"
```

或在 `application.yml` 里：

```yaml
logging:
  charset:
    console: UTF-8
    file: UTF-8
```

---

## 六、其它解决方案（接口层）

### 6.1 返回格式

| 方案 | 优点 | 缺点 |
|---|---|---|
| **直接返回 Map**（现在用的） | 简单 | 字段名靠约定，容易拼错 |
| 统一响应包装 `ApiResponse<T>` | 结构一致，有 code | 每个接口多一层 |
| 返回 DTO record | 类型安全 | 需要为每个接口写 DTO |

参考项目用统一包装：

```java
public record ApiResponse<T>(int code, String message, T data) { }
```

**建议**：接口超过 3 个就上统一包装，否则字段名会乱。

### 6.2 上传方式

| 方式 | 适合 |
|---|---|
| **multipart 文件上传**（现在用的） | 真实文档 |
| 直接 POST JSON 文本 | 调试、小段内容 |
| 对象存储 URL 拉取 | 生产环境（文件在 OSS/S3，应用不落地） |

生产环境推荐第三种：应用不做文件存储，减小攻击面。

### 6.3 同步 vs 流式（SSE）

现在用的是**同步**——等模型答完一次性返回。

| 方式 | 优点 | 缺点 |
|---|---|---|
| 同步 | 简单 | 用户等 N 秒没反馈 |
| **SSE 流式** | 打字机效果，体验好 | 复杂（要管超时、断开、取消） |

参考项目用 SSE，事件序列：

```
event: meta      {requestId, sessionId, denseHits, sparseHits, fusedHits}
event: delta     {text}              ← 逐字输出
event: citation  {index, docId, chunkId, docName, page, snippet, score}
event: done      {messageId, sessionId, confidence, refused, usage}
event: error     {code, message}
```

实现要点（参考项目的 `ChatService` 里能看到）：

```java
SseEmitter emitter = new SseEmitter(180_000L);
Flux<String> stream = chatClient.prompt()
        .system(system).user(question)
        .stream().content();
Disposable disposable = stream
        .subscribeOn(Schedulers.boundedElastic())
        .subscribe(delta -> send(emitter, "delta", Map.of("text", delta)),
                   error  -> sendError(emitter, ...),
                   ()     -> send(emitter, "done", ...));
emitter.onCompletion(() -> disposable.dispose());
```

**流式是第 06 篇之后可以加的**。先把同步跑通。

### 6.4 前端

参考项目用**单页原生 HTML/CSS/JS**（`src/main/resources/static/index.html`），无构建步骤。

学习阶段直接用 curl 就行，不用写前端。

---

## 七、踩坑总表（截至本步）

在 01~03 篇基础上新增：

| # | 坑 | 症状 | 解决 |
|---|---|---|---|
| 21 | **两个 `ChatModel` bean** | NoUniqueBeanDefinitionException | 接真模型时删 `ChatConfig` 或加 `@Profile("mock")` |
| 22 | **没 cd 到工程目录** | 找不到模型文件 | 启动前先 cd |
| 23 | **`@PathVariable` 吞后缀** | DELETE 返回 404 | `/{docName:.+}` |
| 24 | **PowerShell `curl` 是别名** | 参数报错 | 用 `curl.exe` 或 `Invoke-RestMethod` |
| 25 | **控制台中文乱码** | 日志显示 `???` | `-Dfile.encoding=UTF-8`，不影响功能 |

---

## 八、下一步

到这里，**完整的最小 RAG 已经跑通了**。接下来是二期。

### 第 05 步：中文 BM25 与 RRF 混合检索（性价比最高）

纯向量检索的短板：**对精确关键词不敏感**。

问"退货入库"，向量检索可能召回"退换货处理流程"——语义相近但关键词对不上。

要加：

- `retrieval/ChineseTokenizer.java` —— 中文分词（unigram + bigram）
- `retrieval/Bm25Searcher.java` —— BM25 打分
- `retrieval/RrfFusion.java` —— RRF 融合两路结果

**这四个模块加起来约 200 行**，是二期最值得抄的。

### 第 06 步：接真实 DeepSeek

- `pom.xml` 加 `spring-ai-starter-model-deepseek`
- `application.yml` 改 `spring.ai.model.chat: deepseek`
- **删掉 `ChatConfig`**（或加 `@Profile("mock")`）
- `.call()` 改 `.stream().content()`

### 第 07 步：持久化与知识库管理

- PostgreSQL + Flyway（需要启 Docker）
- `chunk` 表作为唯一事实源
- 向量索引重建（删了能从数据库重建）
- PDF/DOCX 解析 + 页码
