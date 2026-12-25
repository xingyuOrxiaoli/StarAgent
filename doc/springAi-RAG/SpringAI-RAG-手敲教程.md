# Spring AI RAG 手敲教程

> 目标：从零手敲一个最小可用的 RAG（检索增强生成）知识库。
> 参考项目：`github/agent/spring-ai-knowledge-base`（只读对照，不改）
> 练习工程：`my/agent/L-Agent/SpringAI-RAG`
>
> 这份文档是**边做边写的操作手册**，不是设计文档。每一节都能独立做、做完能验证。

---

## 0. 怎么用这份文档

文档按「步骤」组织，**一次只做一步**，每步都有：

- **目标**：这一步要达成什么
- **为什么**：不做会怎样（理解了再抄，比盲抄有用）
- **动手**：具体写什么文件、什么内容
- **验证**：怎么确认这一步成功了
- **坑**：我在这台机器上真实踩到的

做对一步再进下一步。跑不通别往下堆，最后会一次性崩给你看。

---

## 1. 你要造的东西（全景图）

### 1.1 最终效果

```
上传一份文档 → 切成小块 → 每块算成一个向量 → 存进向量库
                                        ↓
提问 → 问题也算成向量 → 在向量库里找最相似的几块 → 拼成参考资料
                                        ↓
                              带着参考资料去问大模型 → 带引用的回答
```

### 1.2 为什么要拆成这几块

RAG 听起来像一个功能，其实是**四个独立关注点**。混在一起写，最后谁也调不明白：

| 阶段 | 干什么 | 核心难点 |
|---|---|---|
| 解析 | 文件 → 纯文本 | PDF 页码、编码、扫描件 |
| 分块 | 长文本 → 小段落 | 切多大？重叠多少？语义会不会被切断 |
| 向量化 | 段落 → 向量 | 选什么模型？维度多少？ |
| 检索+生成 | 找相关内容 → 拼 Prompt → 生成 | 相似度阈值怎么定？找不到怎么办 |

**学习顺序就按这个拆**，别想着一次写完。

### 1.3 分层结构

```
Web 层       DocumentController / ChatController / GlobalExceptionHandler
应用层       DocumentIndexService(入库) / RetrievalService(检索) / ChatService(问答编排)
领域层       SentenceChunker(分块) / CitationBuilder(引用)
基础设施     EmbeddingModel(ONNX) / SimpleVectorStore(内存向量库) / ChatClient
```

参考项目里还有 `common/` `config/` `kb/` `prompt/` `stats/` `admin/` 等模块，
**本次全部不敲**。等主链路跑通了再回头补。

---

## 2. 环境准备（做之前先做完）

### 2.1 JDK 必须切到 17

**这是本机最大的坑。**

你机器上 `mvn -v` 默认走的是 **JDK 11**（`JAVA_HOME` 是空的，Maven 自己找了个 11）。
Spring Boot 3.4.x 要求 **JDK 17+**，用 JDK 11 会直接编译失败。

```powershell
$env:JAVA_HOME="D:\Program Files (x86)\DevelopmentEnvironment\Java\jdk-17.0.3.1"
$env:Path="$env:JAVA_HOME\bin;$env:Path"
mvn -v
```

必须看到 `Java version: 17.x`。**每个新开的终端都要重设一遍**，PowerShell 不会自动继承。

你机器上可用的 JDK：`jdk-17.0.3.1` / `jdk-21.0.8` / `jdk-19` / `jdk-26`。用 17 或 21 都行。

### 2.2 工具链现状（已确认）

| 项 | 状态 |
|---|---|
| Maven | 3.9.9 ✅ |
| JDK 17 | 已安装，需手动切 `JAVA_HOME` |
| Spring AI 依赖 | 本机 `.m2` 里**没有**，首次构建会下载（走 aliyun 镜像，很快） |
| Docker | CLI 有，**守护进程没启动** —— 本次方案不需要 Docker，先别管 |
| 参考项目 `target/` | 不存在，它在你机器上**从没构建过**，别指望它能直接跑 |

### 2.3 本次方案的取舍

参考项目用 PostgreSQL + Flyway + 8 张表 + 真实 DeepSeek。

本次**全部砍掉**：

- ❌ PostgreSQL / Flyway → 数据全在内存
- ❌ 真实 DeepSeek → 用本地 Mock 模型
- ❌ PDF / DOCX 解析 → 只收纯文本
- ❌ SSE 流式 / 会话历史 / 引用落库 / 统计 → 先不做

**保留**（这些才是 RAG 的核心）：

- ✅ 真实本地 Embedding（bge-small-zh ONNX，512 维）
- ✅ 向量库抽象（`SimpleVectorStore`，接口和 Milvus 一样，后面好换）
- ✅ 中文分块 + 重叠
- ✅ 稠密检索 + 相似度阈值 + 拒答
- ✅ 组装带编号的参考资料 + 引用

**换句话说**：把"跟 RAG 无关的工程量"全砍掉，让你专心看 RAG 本身。

---

## 步骤 1：把 archetype 骨架改造成普通 Spring Boot 工程

### 目标

`SpringAI-RAG` 现在是一个 **Maven archetype 模板工程**，不是应用工程。

### 为什么

archetype 的作用是"生成项目骨架的骨架"。它的 `pom.xml` 只有 10 行，没有 parent、没有依赖、没有 build 插件，产物是一个 `archetype-packaging` 的 jar。

它的真实结构是：

```
SpringAI-RAG/
├── pom.xml                                    ← 骨架的骨架，不是你的应用
└── src/main/resources/
    ├── archetype-resources/                   ← ←← 真正的模板内容在这
    │   ├── pom.xml                            ←   这才是"生成出来的新项目"的 pom
    │   └── src/main/java/App.java            ←   Hello World
    └── META-INF/maven/archetype.xml           ←   声明"模板包含哪些文件"
```

注意 `archetype-resources/pom.xml` 里的 `groupId` 是 `$com.xiaoli`（带美元符），
那是 archetype 的**变量占位符**，不是能直接用的坐标。

**如果你直接往 `SpringAI-RAG/pom.xml` 里加 Spring AI 依赖，会遇到一堆问题**：
archetype-packaging 不执行 `spring-boot-maven-plugin`，源码目录结构也不标准（没有 `src/main/java`）。

**结论**：这个 archetype 对学习没有任何价值，直接改造掉。

### 动手

**1) 删掉 archetype 骨架**

```powershell
cd "c:\Users\lxy\Desktop\work\my\agent\L-Agent\SpringAI-RAG"
Remove-Item -Recurse -Force "src\main\resources\archetype-resources"
Remove-Item -Recurse -Force "src\main\resources\META-INF"
```

**2) 删掉旧的 `pom.xml`，重写**

```powershell
Remove-Item -Force "pom.xml"
```

**3) 新建标准目录**

```powershell
New-Item -ItemType Directory -Force -Path `
  "src\main\java\com\xiaoli\rag\config", `
  "src\main\java\com\xiaoli\rag\document", `
  "src\main\java\com\xiaoli\rag\retrieval", `
  "src\main\java\com\xiaoli\rag\chat", `
  "src\main\java\com\xiaoli\rag\web", `
  "src\main\resources", `
  "src\test\java\com\xiaoli\rag\document"
```

**4) 写新的 `pom.xml`**

```xml
<?xml version="1.0" encoding="UTF-8"?>
<project xmlns="http://maven.apache.org/POM/4.0.0"
         xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance"
         xsi:schemaLocation="http://maven.apache.org/POM/4.0.0 https://maven.apache.org/xsd/maven-4.0.0.xsd">
    <modelVersion>4.0.0</modelVersion>

    <!-- Spring Boot 3.4.x 要求 JDK 17+，本机默认 JDK 11 会编译失败 -->
    <parent>
        <groupId>org.springframework.boot</groupId>
        <artifactId>spring-boot-starter-parent</artifactId>
        <version>3.4.13</version>
        <relativePath/>
    </parent>

    <groupId>com.xiaoli</groupId>
    <artifactId>SpringAI-RAG</artifactId>
    <version>1.0-SNAPSHOT</version>
    <name>SpringAI-RAG</name>
    <description>手敲学习练习：Spring AI 最小 RAG 闭环</description>

    <properties>
        <java.version>17</java.version>
        <spring-ai.version>1.0.0</spring-ai.version>
        <project.build.sourceEncoding>UTF-8</project.build.sourceEncoding>
    </properties>

    <!-- Spring AI 的模块化版本清单：所有 spring-ai-* 依赖的版本都由它统一管理 -->
    <dependencyManagement>
        <dependencies>
            <dependency>
                <groupId>org.springframework.ai</groupId>
                <artifactId>spring-ai-bom</artifactId>
                <version>${spring-ai.version}</version>
                <type>pom</type>
                <scope>import</scope>
            </dependency>
        </dependencies>
    </dependencyManagement>

    <dependencies>
        <dependency>
            <groupId>org.springframework.boot</groupId>
            <artifactId>spring-boot-starter-web</artifactId>
        </dependency>

        <!-- 本地 ONNX Embedding（bge-small-zh-v1.5，512 维）：免 API Key、免 Ollama -->
        <dependency>
            <groupId>org.springframework.ai</groupId>
            <artifactId>spring-ai-starter-model-transformers</artifactId>
        </dependency>

        <!-- VectorStore 抽象 + SimpleVectorStore（内存 + JSON 快照） -->
        <dependency>
            <groupId>org.springframework.ai</groupId>
            <artifactId>spring-ai-vector-store</artifactId>
        </dependency>

        <!-- ChatClient：后面接真实大模型（DeepSeek 等）时只换 starter，不改业务代码 -->
        <dependency>
            <groupId>org.springframework.ai</groupId>
            <artifactId>spring-ai-client-chat</artifactId>
        </dependency>

        <dependency>
            <groupId>org.springframework.boot</groupId>
            <artifactId>spring-boot-starter-test</artifactId>
            <scope>test</scope>
        </dependency>
    </dependencies>

    <build>
        <plugins>
            <plugin>
                <groupId>org.springframework.boot</groupId>
                <artifactId>spring-boot-maven-plugin</artifactId>
            </plugin>
        </plugins>
    </build>
</project>
```

### 验证

```powershell
$env:JAVA_HOME="D:\Program Files (x86)\DevelopmentEnvironment\Java\jdk-17.0.3.1"
$env:Path="$env:JAVA_HOME\bin;$env:Path"
mvn -B -q clean compile
```

不报错就过了。第一次会下载依赖（Spring AI / ONNX Runtime 共约 250MB），走 aliyun 镜像大概 1 分钟。

### 坑

**坑 1：`spring-ai-bom` 必须用 `import` 方式引入**

```xml
<type>pom</type>
<scope>import</scope>
```
这两个属性缺一个，Spring AI 的所有依赖就都找不到版本。这是 Spring AI 官方文档的写法，别自己改。

**坑 2：不要加 `spring-ai-starter-model-deepseek`（本次）**

加了它 Spring Boot 就会去要求 `api-key`，启动直接失败。等步骤 10 再加。

**坑 3：`-o`（离线模式）会炸**

加了 `-o` 之后 surefire 插件的依赖没被下载过，会报
`Cannot access aliyunmaven in offline mode`。**平时别加 `-o`**。

---

## 步骤 2：下载本地 Embedding 模型

### 目标

把 `bge-small-zh-v1.5` 的 ONNX 模型下载到本地 `models/bge-small-zh/`。

### 为什么

Spring AI 的 `transformers` starter 启动时会**同步读**你配置的 `model.onnx` 文件。
文件不在 → `TransformersEmbeddingModel` 初始化失败 → **整个应用起不来**。

好处是：不用 API Key、不用 Ollama、离线能跑、Embedding 质量比玩具模型好得多。

### 模型信息

| 项 | 值 |
|---|---|
| 模型 | `bge-small-zh-v1.5`（BAAI 出品，中文检索 SOTA 小模型） |
| 来源仓库 | `Xenova/bge-small-zh-v1.5`（HF 上有 ONNX 导出） |
| 大小 | ~91MB（`model.onnx` 约 94.8MB） |
| **向量维度** | **512** ← 记死这个数，换模型必须重建索引 |
| 长度上限 | `max_position_embeddings=512`，中文约 400 字安全 |
| 国内源 | `hf-mirror.com`（HF 官方太慢） |

### 动手

```powershell
$dir = "c:\Users\lxy\Desktop\work\my\agent\L-Agent\SpringAI-RAG\models\bge-small-zh"
$base = "https://hf-mirror.com/Xenova/bge-small-zh-v1.5/resolve/main"
New-Item -ItemType Directory -Force -Path $dir | Out-Null

Invoke-WebRequest -Uri "$base/onnx/model.onnx"     -OutFile "$dir\model.onnx"     -UseBasicParsing
Invoke-WebRequest -Uri "$base/tokenizer.json"      -OutFile "$dir\tokenizer.json"  -UseBasicParsing
Invoke-WebRequest -Uri "$base/config.json"         -OutFile "$dir\config.json"     -UseBasicParsing

Get-ChildItem $dir | Select-Object Name, Length
```

### 验证

三个文件都在，`model.onnx` 大约 94,851,877 字节。

### 坑

**坑 1：`model.onnx` 不完整会导致 ONNX Runtime 加载时崩溃**

下载中断会留下一个能打开但损坏的文件。用 `Invoke-WebRequest` 一次下完，别用浏览器的断点续传。

**坑 2：`models/` 必须进 `.gitignore`**

94MB 提交进仓库会把仓库撑爆。在 `L-Agent/.gitignore` 里加：

```gitignore
# 本地 ONNX Embedding 模型（~91MB），不入库
**/models/

# 运行时产生的数据（上传文件、向量快照）
**/data/
```

---

## 步骤 3：配置文件

### 目标

让 Spring Boot 知道：模型在哪、分块多大、检索取几条、阈值多少。

### 动手

新建 `src/main/resources/application.yml`：

```yaml
server:
  port: 8080
  tomcat:
    max-http-form-post-size: 20MB
    max-swallow-size: 20MB

spring:
  application:
    name: spring-ai-rag

  servlet:
    multipart:
      max-file-size: 20MB
      max-request-size: 20MB

  ai:
    model:
      # 只启用本地 Embedding；chat 先走 Mock，不接真实大模型
      embedding: transformers
      chat: none
    embedding:
      transformer:
        onnx:
          model-uri: "file:./models/bge-small-zh/model.onnx"
          model-output-name: last_hidden_state
        tokenizer:
          uri: "file:./models/bge-small-zh/tokenizer.json"
          options:
            padding: "true"
            truncation: "true"
            maxLength: "512"
        cache:
          enabled: false

rag:
  # 检索参数
  top-k: 5
  score-threshold: 0.30
  # 分块参数：bge-small-zh 是 BERT，max_position_embeddings=512，
  # 中文约 400 字安全，单块硬上限 500 字
  chunk-size: 400
  chunk-overlap: 2
  max-chunk-chars: 500
  # 内存向量快照
  vector-file: ./data/simple-vectors.json

logging:
  level:
    com.xiaoli.rag: INFO
    org.springframework.ai: INFO
```

### 关键项解释

| 配置 | 为什么是这个值 |
|---|---|
| `model-output-name: last_hidden_state` | ONNX 模型的输出张量名，**bge 系列必须显式指定**，不写会报错找不到输出 |
| `maxLength: "512"` | 必须 ≤ 模型的 `max_position_embeddings`，超了会静默截断 |
| `padding: "true"` | 批量推理时短句要补齐，否则维度对不上 |
| `cache.enabled: false` | 磁盘缓存 ONNX 结果，练习阶段不需要 |
| `chat: none` | 不接真实大模型。`none` 是 Spring AI 1.0 的合法值，表示"不自动装配 ChatModel" |
| `chunk-size: 400` | 中文 1 字 ≈ 1 token，400 字 < 512，留了余量 |
| `score-threshold: 0.30` | **经验值**，bge-small-zh 的 cosine 分布和别的模型不一样，必须用自己的文档实测调 |

### 坑

**坑 1：`model-uri` 用 `file:./...` 相对路径，是相对于启动目录的**

不是相对于 `application.yml` 所在目录。所以**必须 `cd` 到 `SpringAI-RAG` 目录再启动**，
否则会报找不到模型文件。

**坑 2：相对路径的坑在生产环境更狠**

`file:` + 相对路径 = 换个工作目录就挂。生产环境应该用绝对路径或配置中心。

---

## 步骤 4：分块器（核心算法 1）

### 目标

把一长段中文切成若干块，每块不超过 N 字，相邻块有重叠。

### 为什么这是 RAG 的第一个难点

**切太大**：一块 2000 字塞进 Prompt，浪费 token，而且检索精度下降（向量语义被稀释）。
**切太小**：一块 20 字，向量没有足够语义，"退货入库" 这种短语可能切到 "退货" 和 "入库" 两块里，检索不到。

**重叠**是为了解决"语义被切断"：如果第 42 字正好是"退货入库"的"入"字被切开了，
两边各拿一半都检索不准。有了重叠，两个块都包含完整的那句话。

### 算法

1. 按中文标点（`。！？；` 和换行）断句 → 句子列表
2. 句子累积到 `chunkSize` 字 → 切出一块
3. 下一块起点 = 本块终点 - `overlap` 句 → **这就是重叠**
4. 每块用 `maxChars` 兜底硬切，防止超长句子撑爆模型

### 动手

**`document/ChunkDraft.java`**

```java
package com.xiaoli.rag.document;

/**
 * 分块草稿：切分阶段的中间产物，还没算向量。
 *
 * @param chunkIndex 该文档内的分块序号，从 0 开始
 * @param content    分块正文
 */
public record ChunkDraft(int chunkIndex, String content) {
}
```

**`document/SentenceChunker.java`**

```java
package com.xiaoli.rag.document;

import org.springframework.stereotype.Component;

import java.util.ArrayList;
import java.util.List;

/**
 * 中文友好的分块器。
 *
 * <p>思路：
 * 1. 先按中文标点（。！？；和换行）把文本切成句子；
 * 2. 句子累积到 chunkSize 字就切出一块；
 * 3. 下一块起点往回退 overlapSentences 句，让相邻块有重叠，
 *    避免一个完整语义正好被切断在两块之间；
 * 4. 每块用 maxChars 兜底硬切，防止超长句子撑爆模型长度限制。
 *
 * <p>注意：这里没有做 PDF 页级切分（练习阶段先跑通主链路）。
 */
@Component
public class SentenceChunker {

    public List<ChunkDraft> split(String text, int chunkSize, int overlapSentences, int maxChars) {
        int target = Math.max(100, Math.min(chunkSize, maxChars));
        int overlap = Math.max(0, Math.min(overlapSentences, 10));
        List<ChunkDraft> result = new ArrayList<>();

        List<String> sentences = splitSentences(text, maxChars);
        if (sentences.isEmpty()) {
            return result;
        }

        int start = 0;
        while (start < sentences.size()) {
            StringBuilder sb = new StringBuilder();
            int end = start;
            while (end < sentences.size() && sb.length() < target) {
                sb.append(sentences.get(end));
                end++;
            }

            String content = sb.toString().trim();
            if (!content.isEmpty()) {
                for (String piece : guardLength(content, maxChars)) {
                    result.add(new ChunkDraft(result.size(), piece));
                }
            }

            if (end >= sentences.size()) {
                break;
            }
            // 下一块从 end-overlap 句开始，但必须比 start 前进，否则死循环
            int next = Math.max(end - overlap, start + 1);
            if (next <= start) {
                break;
            }
            start = next;
        }
        return result;
    }

    /**
     * 按中文标点断句。用的是「后向断言」——在标点之后切，
     * 这样标点会留在前一句的末尾。
     */
    private List<String> splitSentences(String text, int maxChars) {
        List<String> result = new ArrayList<>();
        if (text == null || text.isBlank()) {
            return result;
        }
        String[] raw = text.split("(?<=[。！？；!?;\\n])");
        for (String sentence : raw) {
            String trimmed = sentence.trim();
            if (trimmed.isEmpty()) {
                continue;
            }
            result.addAll(guardLength(trimmed, maxChars));
        }
        return result;
    }

    /** 单句超长时按 maxChars 硬切。 */
    private List<String> guardLength(String text, int maxChars) {
        List<String> pieces = new ArrayList<>();
        if (text.length() <= maxChars) {
            pieces.add(text);
            return pieces;
        }
        for (int i = 0; i < text.length(); i += maxChars) {
            pieces.add(text.substring(i, Math.min(text.length(), i + maxChars)).trim());
        }
        return pieces;
    }
}
```

### 三个防死循环的设计（一定要看懂）

这段 while 有三个地方会死循环，全靠这三行兜住：

| 行 | 防什么 |
|---|---|
| `int next = Math.max(end - overlap, start + 1);` | `end - overlap` 可能 ≤ `start`（overlap 大于本次吃进的句子数），会原地打转 |
| `if (next <= start) break;` | 兜底，上面那行已保证，这里是双保险 |
| `int target = Math.max(100, ...)` | `chunkSize` 传 0 或负数会导致切出一堆空块 |

另外 `split` 的正则用了**后向断言** `(?<=[。！？；!?;\\n])`——在标点**之后**切，
所以标点会留在前一句末尾。如果用前向断言 `(?=[。！？])`，标点会跑到下一句开头。

### 验证（不需要启动应用）

这就是为什么分块器要写成**纯函数**——可以脱离 Spring 直接测。

新建 `src/test/java/com/xiaoli/rag/document/SentenceChunkerTest.java`：

```java
package com.xiaoli.rag.document;

import org.junit.jupiter.api.Test;

import java.util.List;

import static org.junit.jupiter.api.Assertions.*;

class SentenceChunkerTest {

    private final SentenceChunker chunker = new SentenceChunker();

    @Test
    void 空文本不产生分块() {
        assertTrue(chunker.split("", 400, 2, 500).isEmpty());
        assertTrue(chunker.split("   ", 400, 2, 500).isEmpty());
        assertTrue(chunker.split(null, 400, 2, 500).isEmpty());
    }

    @Test
    void 短文本只切一块() {
        List<ChunkDraft> drafts = chunker.split("这是一段很短的话。", 400, 2, 500);
        assertEquals(1, drafts.size());
        assertEquals(0, drafts.get(0).chunkIndex());
        assertEquals("这是一段很短的话。", drafts.get(0).content());
    }

    @Test
    void 长文本切多块且序号连续() {
        StringBuilder sb = new StringBuilder();
        for (int i = 0; i < 200; i++) {
            sb.append("这是第").append(i).append("个句子，用于测试分块逻辑是否正常工作。");
        }
        List<ChunkDraft> drafts = chunker.split(sb.toString(), 200, 2, 500);
        assertTrue(drafts.size() > 1);
        for (int i = 0; i < drafts.size(); i++) {
            assertEquals(i, drafts.get(i).chunkIndex(), "chunkIndex 必须从 0 开始连续递增");
            assertFalse(drafts.get(i).content().isBlank());
        }
    }

    @Test
    void 单块不超过硬上限() {
        StringBuilder sb = new StringBuilder();
        for (int i = 0; i < 100; i++) {
            sb.append("超长句").append("啊".repeat(30)).append("。");
        }
        List<ChunkDraft> drafts = chunker.split(sb.toString(), 400, 2, 100);
        for (ChunkDraft draft : drafts) {
            assertTrue(draft.content().length() <= 100,
                    "分块长度 " + draft.content().length() + " 超过硬上限 100");
        }
    }

    @Test
    void 重叠让相邻块共享内容() {
        StringBuilder sb = new StringBuilder();
        for (int i = 0; i < 30; i++) {
            sb.append("句子").append(i).append("内容。");
        }
        List<ChunkDraft> drafts = chunker.split(sb.toString(), 60, 2, 500);
        assertTrue(drafts.size() >= 2);
        // overlap 的语义是：下一块从上一块的末尾往前退 N 句，
        // 所以「上一块的最后一句」必然出现在「下一块」里。
        String lastSentence = lastSentenceOf(drafts.get(0).content());
        assertTrue(drafts.get(1).content().contains(lastSentence),
                "开启 overlap 后，相邻块应共享上一块的尾部句子");
    }

    private String lastSentenceOf(String content) {
        int index = content.lastIndexOf('。');
        return index < 0 ? content : content.substring(0, index + 1);
    }
}
```

```powershell
mvn -B test
```

### 坑

**坑 1：重叠的语义是"上一块的尾部"，不是"头部"**

我第一次写测试就搞反了，断言"第一块的开头出现在第二块里"→ 失败。

`overlap` 的实现是 `next = end - overlap`，也就是**从上一块结束的位置往回退**。
所以共享的是上一块的**最后几句**。理解算法比背代码重要。

**坑 2：`chunkIndex` 必须在 `guardLength` 拆分时继续递增**

一段超长文本被硬切成 3 块，它们是 3 个独立分块，`chunkIndex` 要连续。
用 `result.size()` 当序号就自动对了。

---

## 步骤 5：向量库封装

### 目标

包一层 `SimpleVectorStore`，提供"写入 / 检索 / 落盘 / 按文档删除 / 统计条数"。

### 为什么不能直接用 SimpleVectorStore

因为 Spring AI 1.0.0 的 `SimpleVectorStore` **没有暴露 `getDocumentCount()` / `size()`**。

我实际查过 API：

```
public class SimpleVectorStore extends AbstractObservationVectorStore {
  public void doAdd(List<Document>);
  public void doDelete(List<String>);
  public List<Document> doSimilaritySearch(SearchRequest);
  public void save(File);
  public void load(File);
}
```

接口 `VectorStore` 上也没有任何 count 方法。所以想知道"库里有多少条"、
想"按文档名删掉它的所有块"，**必须自己维护一份索引**。

参考项目也是这么干的（`VectorStoreManager` 里有个 `indexedIds` Set）。

### 三个必须自己处理的事

| 事 | 不做会怎样 |
|---|---|
| `save()` 加锁 | 并发入库时两个线程同时写 JSON，文件写坏，重启直接读不出来 |
| 启动时 `load()` | SimpleVectorStore 只在内存里，**不 load 就重启即空** |
| 自己记 `vectorId → docName` | 无法按文档名删除、无法统计条数 |

### 动手

**`document/VectorStoreManager.java`**

```java
package com.xiaoli.rag.document;

import com.fasterxml.jackson.core.type.TypeReference;
import com.fasterxml.jackson.databind.ObjectMapper;
import com.xiaoli.rag.config.RagProperties;
import org.slf4j.Logger;
import org.slf4j.LoggerFactory;
import org.springframework.ai.document.Document;
import org.springframework.ai.vectorstore.SearchRequest;
import org.springframework.ai.vectorstore.SimpleVectorStore;
import org.springframework.stereotype.Component;

import java.io.File;
import java.nio.file.Files;
import java.util.List;
import java.util.Map;
import java.util.Set;
import java.util.concurrent.ConcurrentHashMap;
import java.util.concurrent.locks.ReentrantLock;

/**
 * SimpleVectorStore 的薄封装。
 *
 * <p>三件参考项目里也做了的事，这里保留因为都是真实踩坑点：
 * 1. save() 加锁——并发入库时两个线程同时写 JSON 会把文件写坏；
 * 2. 启动时 load() 快照，否则重启后向量全丢（内存库不持久化）；
 * 3. 自己维护 vectorId → docName 的索引——SimpleVectorStore 1.0.0
 *    没有暴露 getDocumentCount()/size()，想知道库里有多少条、
 *    想按文档名删除，都得自己记一份。
 */
@Component
public class VectorStoreManager {

    private static final Logger log = LoggerFactory.getLogger(VectorStoreManager.class);

    private final SimpleVectorStore store;
    private final RagProperties props;
    private final ObjectMapper objectMapper;

    /** vectorId → docName，用来按文档名删除和统计条数 */
    private final Map<String, String> indexedIds = new ConcurrentHashMap<>();
    private final ReentrantLock saveLock = new ReentrantLock();

    public VectorStoreManager(SimpleVectorStore store, RagProperties props, ObjectMapper objectMapper) {
        this.store = store;
        this.props = props;
        this.objectMapper = objectMapper;
        loadIds();
    }

    public void add(List<Document> documents) {
        if (documents == null || documents.isEmpty()) {
            return;
        }
        store.add(documents);
        for (Document document : documents) {
            Object docName = document.getMetadata().get("docName");
            indexedIds.put(document.getId(), docName == null ? "" : String.valueOf(docName));
        }
    }

    /** 删除属于某个文档名的全部向量，返回删掉的条数。 */
    public int deleteByDocName(String docName) {
        List<String> ids = indexedIds.entrySet().stream()
                .filter(entry -> docName.equals(entry.getValue()))
                .map(Map.Entry::getKey)
                .toList();
        if (!ids.isEmpty()) {
            store.delete(ids);
            ids.forEach(indexedIds::remove);
        }
        return ids.size();
    }

    public List<Document> search(SearchRequest request) {
        return store.similaritySearch(request);
    }

    /** 落盘向量快照。SimpleVectorStore 只在内存里，写完必须 save。 */
    public void save() {
        saveLock.lock();
        try {
            File file = new File(props.getVectorFile());
            if (file.getParentFile() != null) {
                Files.createDirectories(file.getParentFile().toPath());
            }
            store.save(file);
            log.info("Saved vector store ({} vectors) to {}", indexedIds.size(), file.getAbsolutePath());
        } catch (Exception e) {
            throw new IllegalStateException("保存向量库失败: " + e.getMessage(), e);
        } finally {
            saveLock.unlock();
        }
    }

    /** 当前向量库里的条数。 */
    public int count() {
        return indexedIds.size();
    }

    public Set<String> ids() {
        return Set.copyOf(indexedIds.keySet());
    }

    /**
     * 从快照恢复 id 索引。
     * SimpleVectorStore.save() 写出的 JSON 顶层 key 就是 document id，
     * 但里面没有 docName，所以 docName 只能重新索引时补——
     * 这也是为什么删文档要靠内存索引而不是靠快照反查。
     */
    private void loadIds() {
        File file = new File(props.getVectorFile());
        if (!file.exists() || file.length() == 0) {
            return;
        }
        try {
            Map<String, Object> content = objectMapper.readValue(file, new TypeReference<>() {
            });
            content.keySet().forEach(id -> indexedIds.put(id, ""));
            log.info("VectorStoreManager loaded {} vector ids from {}",
                    indexedIds.size(), file.getAbsolutePath());
        } catch (Exception e) {
            log.warn("Failed to read vector id index from {}: {}", file.getAbsolutePath(), e.getMessage());
        }
    }
}
```

### 坑

**坑 1：`SimpleVectorStore` 构造完不会自动 load**

必须在 `@Bean` 里判断文件存在就 `store.load(file)`。忘了这一步，测试时明明入库了、
重启一查又没了。

**坑 2：`store.save(file)` 不会自动建父目录**

`./data/simple-vectors.json` 的 `data/` 目录不存在时会 `FileNotFoundException`。
所以要 `Files.createDirectories(file.getParentFile().toPath())`。

**坑 3：快照恢复后 docName 丢了**

`SimpleVectorStore.save()` 写出的 JSON 顶层 key 是 document id，但**不含 metadata 里的 docName**。
所以 `loadIds()` 只能恢复 id、恢复不了 docName（会填空串）。

这意味着：**重启后按文档名删除会失效**，除非重新索引。
参考项目用 PostgreSQL 存 chunk 表来根治这个问题——那正是"数据库是唯一事实源"的意义。
本次是内存方案，接受这个限制，但要知道它存在。

---

## 步骤 6：配置属性类 + Bean 装配

### 目标

把 `rag.*` 配置绑成 Java 对象，把 `SimpleVectorStore` 和 `ChatClient` 装配成 Bean。

### 动手

**`config/RagProperties.java`**

```java
package com.xiaoli.rag.config;

import org.springframework.boot.context.properties.ConfigurationProperties;
import org.springframework.stereotype.Component;

/**
 * 练习用的可调参数。参考项目里这些值散落在 application.yml，
 * 这里集中成一个 Properties 类，方便运行时调参看效果。
 */
@Component
@ConfigurationProperties(prefix = "rag")
public class RagProperties {

    /** 检索返回几条 */
    private int topK = 5;
    /** 相似度阈值，低于此值判定为"资料不足"，触发拒答 */
    private double scoreThreshold = 0.30;
    /** 每块目标字数 */
    private int chunkSize = 400;
    /** 块间重叠的句子数 */
    private int chunkOverlap = 2;
    /** 单块字数硬上限 */
    private int maxChunkChars = 500;
    /** 向量快照文件路径 */
    private String vectorFile = "./data/simple-vectors.json";

    // getter / setter 省略（IDE 生成即可）
}
```

**`config/AiConfig.java`**

```java
package com.xiaoli.rag.config;

import org.slf4j.Logger;
import org.slf4j.LoggerFactory;
import org.springframework.ai.chat.client.ChatClient;
import org.springframework.ai.chat.model.ChatModel;
import org.springframework.ai.embedding.EmbeddingModel;
import org.springframework.ai.vectorstore.SimpleVectorStore;
import org.springframework.context.annotation.Bean;
import org.springframework.context.annotation.Configuration;

import java.io.File;

/**
 * Spring AI 相关的 Bean 装配。
 *
 * <p>SimpleVectorStore 实现的是 Spring AI 的 VectorStore 接口，
 * 以后想换 Milvus / PGVector，只需要换这里的 Bean，检索层代码不动。
 */
@Configuration
public class AiConfig {

    private static final Logger log = LoggerFactory.getLogger(AiConfig.class);

    /**
     * 内存向量索引。SimpleVectorStore 底层是 ConcurrentHashMap，
     * 写入后需显式 save() 落成 JSON 快照，否则重启就没了。
     */
    @Bean
    public SimpleVectorStore simpleVectorStore(EmbeddingModel embeddingModel, RagProperties props) {
        SimpleVectorStore store = SimpleVectorStore.builder(embeddingModel).build();
        File file = new File(props.getVectorFile());
        if (file.exists() && file.length() > 0) {
            try {
                store.load(file);
                log.info("Loaded vector store from {}", file.getAbsolutePath());
            } catch (Exception e) {
                log.warn("Failed to load vector store from {}, starting empty: {}",
                        file.getAbsolutePath(), e.getMessage());
            }
        }
        return store;
    }

    /**
     * ChatClient。练习阶段注入的是 MockChatModel，
     * 之后接 DeepSeek 只要换掉 ChatModel 的实现即可。
     */
    @Bean
    public ChatClient chatClient(ChatModel chatModel) {
        return ChatClient.builder(chatModel).build();
    }
}
```

### 验证

```powershell
mvn -B compile
```

编译通过即可。此时还起不了应用（缺主类和 Mock 模型），下一步补。

### 坑

**坑 1：`@ConfigurationProperties` + `@Component` 要么这么写，要么用 `@EnableConfigurationProperties`**

两种都行，别混用。本文档用 `@Component`（参考项目也是）。

**坑 2：Spring Boot 的宽松绑定**

`yaml` 里写 `chunk-size`，Java 里是 `chunkSize`，`top-k` → `topK`。
这是 relaxed binding，IDE 里改 yaml 不会提示拼写错误，写错了运行时才发现。

---

## 步骤 7：Mock 大模型

### 目标

搞一个假的 `ChatModel`，不调任何 API，只把检索到的资料回显出来。

### 为什么需要它

**RAG 的失败往往不在检索，而在"模型没根据资料回答"**。
如果一开始就用真实大模型，出了问题你分不清是"没检索到"还是"模型没听话"。

Mock 模型让你先把链路验证清楚：检索到了 → 上下文拼对了 → 调用发出去了。

### 动手

**`config/MockChatModel.java`**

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

**`config/ChatConfig.java`**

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
 */
@Configuration
public class ChatConfig {

    @Bean
    public ChatModel mockChatModel() {
        return new MockChatModel("mock-chat");
    }
}
```

### 坑

**坑 1：`ChatModel` 接口要实现 `call` 和 `stream`**

Spring AI 1.0 的 `ChatModel` 有两个方法，`stream` 有默认实现但会抛异常。
只实现 `call` 的话，流式调用会挂。本次不用流式，但知道有这回事。

**坑 2：以后接 DeepSeek 时，`ChatConfig` 要删掉或加 `@Profile`**

如果 `spring.ai.model.chat=deepseek` 生效（自动创建 `DeepSeekChatModel` bean），
而你的 `ChatConfig` 里又有一个 `ChatModel` bean → **两个同类型 bean，注入歧义，启动失败**。

参考项目的做法是给 Mock bean 加 `@Profile("mock")`：

```java
@Bean
@Profile("mock")
public ChatModel mockChatModel() { ... }
```

**本次为了简单没加 profile**，但你要知道这是个定时炸弹。步骤 10 接真实模型时记得处理。

---

## 步骤 8：入库服务（文本 → 向量）

### 目标

把一段文本变成向量，写进向量库。

### 核心：vectorId 要确定性生成

```java
vectorId = md5(docName + ":" + chunkIndex + ":" + sha256(content))
```

**为什么不能用随机 UUID？**

同一份文档传两次，如果 id 是随机的，向量库里就有**两份完全相同的向量**，
检索时它们会挤占 topK 位置，等于浪费一半召回率。

用确定性哈希 → 第二次入库**覆盖**第一条 → 天然幂等。

参考项目用的是完全一样的公式。

### 动手

**`document/DocumentIndexService.java`**

```java
package com.xiaoli.rag.document;

import com.xiaoli.rag.config.RagProperties;
import org.slf4j.Logger;
import org.slf4j.LoggerFactory;
import org.springframework.ai.document.Document;
import org.springframework.stereotype.Service;

import java.nio.charset.StandardCharsets;
import java.security.MessageDigest;
import java.util.ArrayList;
import java.util.HexFormat;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;

/**
 * 入库链路：文本 → 分块 → 向量化 → 写入向量库。
 *
 * <p>参考项目里这一段叫 IngestPipeline，还带了状态机、异步重试、
 * 文件存储、数据库落表。练习阶段先砍到最小主干。
 *
 * <p>vectorId 用确定性哈希生成：md5(docName + ":" + chunkIndex + ":" + sha256(content))。
 * 同样的文档重复入库会覆盖同一条向量而不是产生重复项——这叫幂等。
 */
@Service
public class DocumentIndexService {

    private static final Logger log = LoggerFactory.getLogger(DocumentIndexService.class);

    private final SentenceChunker chunker;
    private final VectorStoreManager vectors;
    private final RagProperties props;

    public DocumentIndexService(SentenceChunker chunker, VectorStoreManager vectors, RagProperties props) {
        this.chunker = chunker;
        this.vectors = vectors;
        this.props = props;
    }

    /**
     * 索引一份文档，返回切出的分块数。
     */
    public int index(String docName, String content) {
        List<ChunkDraft> drafts = chunker.split(content,
                props.getChunkSize(), props.getChunkOverlap(), props.getMaxChunkChars());
        if (drafts.isEmpty()) {
            throw new IllegalArgumentException("文档内容为空，未产生有效分块");
        }

        List<Document> vectorDocuments = new ArrayList<>(drafts.size());
        for (ChunkDraft draft : drafts) {
            Map<String, Object> metadata = new LinkedHashMap<>();
            metadata.put("docName", docName);
            metadata.put("chunkIndex", draft.chunkIndex());
            metadata.put("contentHash", sha256Hex(draft.content()));

            vectorDocuments.add(new Document(
                    vectorId(docName, draft),
                    draft.content(),
                    metadata));
        }

        vectors.add(vectorDocuments);
        vectors.save();

        log.info("indexed doc={} chunks={}", docName, drafts.size());
        return drafts.size();
    }

    /** 删除某个文档的全部向量，返回删掉的条数。 */
    public int deleteByDoc(String docName) {
        int deleted = vectors.deleteByDocName(docName);
        vectors.save();
        log.info("deleted doc={} vectors={}", docName, deleted);
        return deleted;
    }

    private String vectorId(String docName, ChunkDraft draft) {
        return md5Hex(docName + ":" + draft.chunkIndex() + ":" + sha256Hex(draft.content()));
    }

    private String sha256Hex(String text) {
        try {
            MessageDigest digest = MessageDigest.getInstance("SHA-256");
            return HexFormat.of().formatHex(digest.digest(text.getBytes(StandardCharsets.UTF_8)));
        } catch (Exception e) {
            throw new IllegalStateException("计算哈希失败", e);
        }
    }

    private String md5Hex(String text) {
        try {
            MessageDigest digest = MessageDigest.getInstance("MD5");
            return HexFormat.of().formatHex(digest.digest(text.getBytes(StandardCharsets.UTF_8)));
        } catch (Exception e) {
            throw new IllegalStateException("计算哈希失败", e);
        }
    }
}
```

### 关键点：metadata 里放什么

```java
metadata.put("docName", docName);      // 来源文档名 → 引用要显示
metadata.put("chunkIndex", draft.chunkIndex());  // 块序号 → 调试/去重要用
metadata.put("contentHash", sha256Hex(draft.content()));  // 内容哈希 → 对账用
```

metadata 是**跟着向量一起存**的，检索时能取出来。引用里的"文档名"就是这么来的。

### 坑

**坑 1：`Document` 的构造顺序是 `(id, content, metadata)`**

顺序写错编译不过，但更坑的是 `Document(id, content)` 这个两参构造——它不给你 metadata。
要带 metadata 必须用三参版本。

**坑 2：`HexFormat` 是 JDK 17+ 的**

JDK 11 没有 `HexFormat`。又一个"必须用 JDK 17"的提醒。

---

## 步骤 9：检索服务

### 目标

问题 → 向量 → 在向量库里找最相似的 topK 块。

### 动手

**`retrieval/Hit.java`**

```java
package com.xiaoli.rag.retrieval;

/**
 * 一条检索命中。
 */
public record Hit(String id,
                  String docName,
                  int chunkIndex,
                  String content,
                  double score) {
}
```

**`retrieval/RetrievalService.java`**

```java
package com.xiaoli.rag.retrieval;

import com.xiaoli.rag.config.RagProperties;
import com.xiaoli.rag.document.VectorStoreManager;
import org.slf4j.Logger;
import org.slf4j.LoggerFactory;
import org.springframework.ai.document.Document;
import org.springframework.ai.vectorstore.SearchRequest;
import org.springframework.stereotype.Service;

import java.util.ArrayList;
import java.util.List;
import java.util.Map;

/**
 * 稠密检索：用问题算向量，去向量库里找最相似的 k 个块。
 *
 * <p>这是 RAG 里最核心的一步——把「语义相近」变成「向量空间里距离近」。
 */
@Service
public class RetrievalService {

    private static final Logger log = LoggerFactory.getLogger(RetrievalService.class);

    private final VectorStoreManager vectors;
    private final RagProperties props;

    public RetrievalService(VectorStoreManager vectors, RagProperties props) {
        this.vectors = vectors;
        this.props = props;
    }

    public List<Hit> search(String question, int topK) {
        int limit = topK > 0 ? topK : props.getTopK();
        SearchRequest request = SearchRequest.builder()
                .query(question)
                .topK(limit)
                .similarityThreshold(0.0)
                .build();

        List<Document> documents = vectors.search(request);
        List<Hit> hits = new ArrayList<>(documents.size());
        for (Document document : documents) {
            Map<String, Object> metadata = document.getMetadata();
            hits.add(new Hit(
                    document.getId(),
                    String.valueOf(metadata.getOrDefault("docName", "")),
                    intValue(metadata.get("chunkIndex")),
                    document.getText(),
                    Math.max(0, document.getScore())));
        }
        log.info("retrieve question={} hits={}", question, hits.size());
        return hits;
    }

    private int intValue(Object value) {
        if (value instanceof Number number) {
            return number.intValue();
        }
        return 0;
    }
}
```

### 关键点

**`similarityThreshold(0.0)`** —— 检索时**不要**让向量库过滤。
阈值判定放在 `ChatService` 里做，因为要结合"检索到了几条"一起判断。
如果在这里设阈值，就看不到"低分的命中"了，没法调参。

**`topK` 要比最终用的条数多** —— 参考项目取 `dense-top-k=20` 但最终只用 5 条。
留出余量，后续要做 rerank 才有候选池。

### 坑

**坑 1：`document.getScore()` 可能是负数**

cosine 相似度范围是 [-1, 1]。用 `Math.max(0, score)` 兜一下，
否则阈值判定会算错。

**坑 2：`metadata.get("chunkIndex")` 拿到的可能是 Integer 也可能是 String**

向量库反序列化后类型不一定稳定。所以写了个 `intValue` 兼容。
参考项目的 `DenseSearcher` 里写了三个这样的转换方法（long/int/String），
说明这不是杞人忧天。

---

## 步骤 10：引用构建 + 问答编排

### 目标

把检索结果变成"带编号的参考资料"，交给模型，产出"带引用的回答"。

### 引用编号必须对齐

Prompt 里写的是：

```
[1] 来源：erp-requirements.md
<第一段原文>

[2] 来源：erp-requirements.md
<第二段原文>
```

模型在回答里写"[1]" → 前端要能对应回第一段原文。
所以 `context()` 里的编号和 `build()` 里的编号**必须是同一套序号**。
参考项目里这两个方法都各自维护了一个 `index` 变量，从 1 开始。

### 动手

**`chat/Citation.java`**

```java
package com.xiaoli.rag.chat;

/**
 * 一条引用：回答里的来源标注。
 */
public record Citation(int index, String docName, String snippet, double score) {
}
```

**`chat/CitationBuilder.java`**

```java
package com.xiaoli.rag.chat;

import com.xiaoli.rag.retrieval.Hit;
import org.springframework.stereotype.Component;

import java.util.ArrayList;
import java.util.List;

/**
 * 把检索命中的 Hit 转成两份东西：
 * 1. context —— 塞进 Prompt 的参考资料文本（带 [1] [2] 编号）
 * 2. citations —— 展示给用户看的引用卡片
 *
 * <p>编号必须一致——模型在回答里写 [1]，前端才能对应回具体哪段原文。
 */
@Component
public class CitationBuilder {

    public List<Citation> build(List<Hit> hits) {
        List<Citation> citations = new ArrayList<>();
        int index = 1;
        for (Hit hit : hits) {
            String snippet = hit.content() == null ? "" : hit.content().trim();
            if (snippet.length() > 200) {
                snippet = snippet.substring(0, 200) + "...";
            }
            citations.add(new Citation(index++, hit.docName(), snippet, hit.score()));
        }
        return citations;
    }

    public String context(List<Hit> hits) {
        StringBuilder sb = new StringBuilder();
        int index = 1;
        for (Hit hit : hits) {
            sb.append("[").append(index++).append("] 来源：").append(hit.docName()).append("\n");
            String content = hit.content() == null ? "" : hit.content();
            if (content.length() > 1000) {
                content = content.substring(0, 1000);
            }
            sb.append(content).append("\n\n");
        }
        return sb.toString().trim();
    }
}
```

**`chat/ChatResponse.java`**

```java
package com.xiaoli.rag.chat;

import java.util.List;

/**
 * 问答结果。
 */
public record ChatResponse(String answer, List<Citation> citations, boolean refused) {
}
```

**`chat/ChatService.java`**

```java
package com.xiaoli.rag.chat;

import com.xiaoli.rag.config.RagProperties;
import com.xiaoli.rag.retrieval.Hit;
import com.xiaoli.rag.retrieval.RetrievalService;
import org.slf4j.Logger;
import org.slf4j.LoggerFactory;
import org.springframework.ai.chat.client.ChatClient;
import org.springframework.stereotype.Service;

import java.util.List;

/**
 * 问答编排：检索 → 阈值判定 → 组装上下文 → 调模型 → 产出引用。
 *
 * <p>这是 RAG 和「直接问大模型」的分水岭：
 * 大模型只允许基于检索到的资料回答，没有资料就拒答。
 */
@Service
public class ChatService {

    private static final Logger log = LoggerFactory.getLogger(ChatService.class);

    /** 参考项目的系统提示词，这里照抄了它的骨架。 */
    private static final String SYSTEM_PROMPT = """
            你是企业内部知识库助手。请严格基于【参考资料】回答问题。

            规则：
            1. 只能使用参考资料中的信息，不得使用常识补充、不得推测。
            2. 每个结论后必须标注来源编号，格式 [1]、[2]。
            3. 若参考资料不足以回答，直接回复"根据现有资料无法确定"，禁止编造。
            4. 回答使用简体中文，先给结论，再给依据。

            【参考资料】
            {{context}}
            """;

    private final RetrievalService retrievalService;
    private final CitationBuilder citationBuilder;
    private final ChatClient chatClient;
    private final RagProperties props;

    public ChatService(RetrievalService retrievalService, CitationBuilder citationBuilder,
                       ChatClient chatClient, RagProperties props) {
        this.retrievalService = retrievalService;
        this.citationBuilder = citationBuilder;
        this.chatClient = chatClient;
        this.props = props;
    }

    public ChatResponse chat(String question, Integer topK) {
        if (question == null || question.isBlank()) {
            throw new IllegalArgumentException("问题不能为空");
        }
        String q = question.trim();

        List<Hit> hits = retrievalService.search(q, topK != null ? topK : props.getTopK());
        double threshold = props.getScoreThreshold();

        // 阈值判定：最高分都低于阈值，说明资料跟问题无关，直接拒答
        if (hits.isEmpty() || hits.get(0).score() < threshold) {
            log.info("refused question={} topScore={} threshold={}",
                    q, hits.isEmpty() ? "none" : hits.get(0).score(), threshold);
            return new ChatResponse(
                    "在知识库中未找到与该问题相关的资料，无法确定。",
                    List.of(),
                    true);
        }

        List<Citation> citations = citationBuilder.build(hits);
        String context = citationBuilder.context(hits);
        String system = SYSTEM_PROMPT.replace("{{context}}", context);

        String answer = chatClient.prompt()
                .system(system)
                .user(q)
                .call()
                .content();

        return new ChatResponse(answer, citations, false);
    }
}
```

### 坑

**坑 1：不要用 `String.formatted()` 拼 Prompt**

`formatted()` 会把 `%` 当格式符。如果检索到的原文里有 "95% 完成率"，
`formatted(context)` 会抛 `UnknownFormatConversionException` 或把内容吃掉。

**用 `replace("{{context}}", context)` 更安全。** 参考项目用的是 `{{context}}` 占位符风格，
就是因为它不会被内容里的 `%` 影响。

**坑 2：阈值判定要看第 0 名，不是平均分**

`hits.get(0).score()` 才是"最相关的那条有多相关"。
如果第 1 条 0.8、第 2 条 0.05，取平均会误判成"有关"。

**坑 3：`hits.get(0)` 前必须先判空**

```java
if (hits.isEmpty() || hits.get(0).score() < threshold) {
```
`||` 短路，先判 `isEmpty()` 才不会 `IndexOutOfBoundsException`。

---

## 步骤 11：Web 接口

### 目标

提供两个入口：上传并索引、提问。

### 动手

**`web/DocumentController.java`**

```java
package com.xiaoli.rag.web;

import com.xiaoli.rag.document.DocumentIndexService;
import com.xiaoli.rag.document.VectorStoreManager;
import org.springframework.web.bind.annotation.*;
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

**`web/ChatController.java`**

```java
package com.xiaoli.rag.web;

import com.xiaoli.rag.chat.ChatResponse;
import com.xiaoli.rag.chat.ChatService;
import org.springframework.web.bind.annotation.*;

import java.util.Map;

/**
 * 问答接口。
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

**`web/GlobalExceptionHandler.java`**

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

### 坑

**坑 1：`Map.of()` 不接受 null 值**

如果 `response.answer()` 恰好是 null（比如 Mock 模型返回了 null content），
`Map.of()` 会抛 `NullPointerException`。

真要健壮，得用 `HashMap` 手动 put。

**坑 2：`@PathVariable` 里的文档名带中文或点号会 404**

`DELETE /api/documents/erp-requirements.md` —— `.md` 是扩展名的一部分，
Spring MVC 默认会把 `.md` 当成"后缀"去掉，匹配不上 `{docName}`。

要么改用 `/{docName:.+}`，要么改用 query 参数。

---

## 步骤 12：主类 + 启动验证

### 动手

**`RagApplication.java`**（放在 `src/main/java/com/xiaoli/rag/` 根下）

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

### 验证：完整跑一遍

**1) 启动**

```powershell
cd "c:\Users\lxy\Desktop\work\my\agent\L-Agent\SpringAI-RAG"
$env:JAVA_HOME="D:\Program Files (x86)\DevelopmentEnvironment\Java\jdk-17.0.3.1"
$env:Path="$env:JAVA_HOME\bin;$env:Path"
mvn -B spring-boot:run
```

**必须 `cd` 到这个目录**——模型路径是相对路径。

看到这些日志就算起来了：
- `Loaded vector store from ...`（有快照时）
- `Started RagApplication`

**2) 准备测试文档**

复制参考项目的示例文档（它写得很好，结构清晰，适合测检索）：

```powershell
Copy-Item "..\..\github\agent\spring-ai-knowledge-base\samples\erp-requirements.md" ".\samples\"
```

**3) 索引**

```powershell
curl -X POST "http://localhost:8080/api/documents" -F "file=@samples/erp-requirements.md"
```

期望返回：
```json
{"docName":"erp-requirements.md","chunks":3,"totalVectors":3,"status":"READY"}
```

**4) 提问**

```powershell
curl -X POST "http://localhost:8080/api/chat" `
  -H "Content-Type: application/json" `
  -d '{"question":"采购订单审批流有几级？"}'
```

期望：返回一段回答 + 3 条引用，`refused: false`。

**5) 测拒答**（关键验证）

```powershell
curl -X POST "http://localhost:8080/api/chat" `
  -H "Content-Type: application/json" `
  -d '{"question":"今天天气怎么样？"}'
```

期望：`refused: true`，citations 为空。

**6) 测阈值**（调参关键）

把 `application.yml` 里的 `score-threshold` 改成 `0.99`，
再问第 4 步那个**相关问题** → 也会拒答。这证明阈值真的生效了。

**7) 看向量库规模**

```powershell
curl "http://localhost:8080/api/documents/stats"
```

### 验证清单

| # | 检查项 | 期望 |
|---|---|---|
| 1 | `mvn -B test` | 5 个测试全绿 |
| 2 | 应用能启动 | 出现 `Started RagApplication` |
| 3 | 上传 MD | 返回 `chunks: 3` 左右 |
| 4 | 问相关问题 | 有引用，`refused: false` |
| 5 | 问无关问题 | `refused: true` |
| 6 | 阈值调到 0.99 | 相关问题也拒答 |
| 7 | 重启应用 | `totalVectors` 还是 3（说明快照生效） |
| 8 | 重复上传同一文件 | `totalVectors` 还是 3（说明幂等） |

**第 7、8 条是最能说明问题的**——它们验证的是"快照加载"和"确定性 vectorId"两个设计。

---

## 13. 参考项目里你还没敲的部分（二期清单）

主链路跑通之后，按这个顺序补：

### 阶段 A：检索质量（性价比最高）

参考项目在这块投入很多，也是最能体现"工程经验"的部分：

| 模块 | 文件 | 做什么 | 为什么重要 |
|---|---|---|---|
| 稀疏检索 | `retrieval/Bm25Searcher.java` | 自研中文 BM25 | 纯向量检索对"精确词"不敏感。用户问"退货入库"就该精确命中这个词，而不是"退换货处理流程" |
| 中文分词 | `retrieval/ChineseTokenizer.java` | unigram + bigram | 中文没有空格，需要自己切。bigram（"退货"/"货入"）比 unigram 准得多 |
| 融合 | `retrieval/RrfFusion.java` | RRF 融合两路结果 | RRF = `score(d) = Σ 1/(k + rank + 1)`，只看排名不看分数，天然处理"两路分数量纲不同"的问题 |
| 相邻块去重 | 同上 | 同一文档的相邻块只留一条 | 否则 top5 全是同一段的切片 |

参考项目的 README 里写了为什么首版没用 Milvus：为了当天能跑通。
**这四个模块加起来才 200 行左右，是二期最值得抄的。**

### 阶段 B：文档解析

| 模块 | 做什么 |
|---|---|
| `document/parser/DocumentParser.java` | PDFBox 抽页级文本 + 页码；Tika 处理 DOCX |
| `document/parser/ParsedPage.java` | 页码信息（引用能显示"第 N 页"） |
| `document/storage/FileStorage.java` | 上传文件落盘 |

PDF 页码进 metadata，引用就能显示"erp-requirements.pdf · 第 3 页"——体验差别很大。

### 阶段 C：接真实大模型

1. `pom.xml` 加 `spring-ai-starter-model-deepseek`
2. `application.yml` 改 `spring.ai.model.chat: deepseek`，加 `api-key`（放环境变量或 `.env.local`，**不要提交**）
3. **删掉 `ChatConfig`**（否则两个 `ChatModel` bean 冲突）——或者给它加 `@Profile("mock")`
4. 把 `ChatService` 里的 `.call()` 改成 `.stream().content()`（流式）

参考项目用的是 `deepseek-chat`（OpenAI 兼容），API Key 走 `LLM_API_KEY` 环境变量。

### 阶段 D：持久化

内存方案的最大软肋是**重启丢数据**（而且快照恢复后 docName 丢失）。
参考项目用 PostgreSQL + Flyway，`chunk` 表是唯一事实源，向量库可随时删了重建。

它的 `V1__init.sql` 里 8 张表，最核心的是 `chunk`：
- 存原文 `content` → 能重新算向量
- 存 `content_hash` → 生成确定性 vector_id
- 存 `vector_id` → 和向量库的连接键
- **没有向量列** → 向量归向量库管

这个"数据库是事实源、向量库是可重建的派生索引"的设计，是生产级 RAG 的标准做法。

### 阶段 E：其他

- 会话历史（`chat_session` / `chat_message`，多轮问答）
- SSE 流式输出（`SseEmitter`，事件序列 `meta → delta → citation → done`）
- 置信度计算（`chat/ConfidenceCalculator.java`：`0.5×topScore + 0.3×citationCoverage + 0.2×agreement`，**服务端算，不依赖模型自评**）
- 检索日志 + 统计（`retrieval_log` 表，P95 延迟、拒答率、零命中 Top10）
- Prompt 模板存库 + 版本化（`prompt_template` 表）
- 向量索引重建（`config/VectorRebuildRunner.java`）
- Milvus 混合检索（二阶段，参考项目已预留接口）

---

## 14. 踩坑总表

按"遇到次数 × 隐蔽程度"排序：

| # | 坑 | 症状 | 解决 |
|---|---|---|---|
| 1 | **JDK 11** | Spring Boot 3.4 编译失败 | `JAVA_HOME` 指向 jdk-17，**每个新终端都要重设** |
| 2 | **模型文件没下** | 启动时 `TransformersEmbeddingModel` 初始化失败 | 先下 `model.onnx`，启动前 `Test-Path` 确认 |
| 3 | **模型路径是相对的** | 找不到模型文件 | 必须 `cd` 到 `SpringAI-RAG` 再启动 |
| 4 | **`SimpleVectorStore` 没有 `getDocumentCount()`** | 编译错误 | 自己维护 `vectorId → docName` 索引 |
| 5 | **两个 `ChatModel` bean** | 注入歧义，启动失败 | 接真实模型时删掉 `ChatConfig` 或加 `@Profile("mock")` |
| 6 | **`String.formatted()` 撞 `%`** | `UnknownFormatConversionException` | 用 `replace("{{context}}", context)` |
| 7 | **忘了 `store.save()`** | 重启后向量全没 | 写完必须 save，且启动时 load |
| 8 | **`Map.of()` 不接受 null** | NPE | 需要 null 时改用 `HashMap` |
| 9 | **`mvn -o` 离线模式** | surefire 插件解析失败 | 别加 `-o` |
| 10 | **重叠语义搞反** | 测试断言失败 | 重叠是"上一块的**尾部**"，不是头部 |
| 11 | **`@PathVariable` 吞掉 `.md`** | DELETE 返回 404 | 用 `/{docName:.+}` 或改 query 参数 |
| 12 | **快照恢复后 docName 丢失** | 重启后删不了文档 | 内存方案的固有缺陷，二期上数据库 |

---

## 15. 一句话总结每一步

| 步骤 | 一句话 |
|---|---|
| 1 | archetype 是"生成骨架的骨架"，对学习没用，改造掉 |
| 2 | 模型是本地 ONNX，不下模型应用起不来 |
| 3 | 配置决定一切，模型路径是相对的 |
| 4 | 分块是第一个难点：切多大、重叠多少 |
| 5 | 向量库不给你 count，得自己记账 |
| 6 | 配置类 + Bean 装配，Spring AI 的抽象在这层 |
| 7 | 先用 Mock 把链路验证清楚，再接真模型 |
| 8 | vectorId 要确定性生成，才有幂等 |
| 9 | 阈值别设在检索层，要在编排层判 |
| 10 | 引用编号必须对齐，Prompt 别用 `formatted()` |
| 11 | Web 层 + 统一异常，让报错可读 |
| 12 | 跑通 8 条验证清单，尤其重启和重复上传 |
