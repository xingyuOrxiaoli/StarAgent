# 00-RAG 开发总地图

> 练习工程：`my/agent/L-Agent/SpringAI-RAG`
> 参考项目（只读对照，不改）：`github/agent/spring-ai-knowledge-base`
> 本系列目录：`doc/springAi-RAG/`
> 下一篇：`01-文本分块与向量入库开发.md`
> 手把手步骤索引：`SpringAI-RAG-手敲教程.md`

---

## 一、这套教程要做出什么

**一个能上传文档、能提问、能给出带引用的回答的知识库系统。**

技术栈（已在本机装好）：

| 组件 | 选型 | 版本 |
|---|---|---|
| JDK | jdk-17.0.3.1 | 17 |
| 框架 | Spring Boot | 3.4.13 |
| AI 编排 | Spring AI | 1.0.0 |
| Embedding | bge-small-zh-v1.5（本地 ONNX） | 512 维 |
| 向量库 | SimpleVectorStore（内存 + JSON 快照） | — |
| 对话模型 | MockChatModel → 后换 DeepSeek | — |

**不引入** PostgreSQL / Docker / Milvus / 前端框架。先把 RAG 的骨架跑通。

---

## 二、文档清单（按顺序做，不要跳）

| 顺序 | 文档 | 做什么 | 做完能说出 |
|---|---|---|---|
| 00 | `00-RAG开发总地图.md` | 本文。看清全局 | RAG 由哪几层组成，为什么从下往上做 |
| 01 | `01-文本分块与向量入库开发.md` | 分块 → 向量 → 入库 | 为什么要重叠切分，id 为什么必须确定性生成 |
| **01B** | **`01B-下一步建哪些类.md`** | **动手前的施工图：建哪 7 个类、每个方法干什么** | **类之间怎么依赖，为什么从下往上建** |
| 02 | `02-向量检索与相似度阈值.md` | 问题 → 命中 → 拒答 | 阈值该设在哪一层，为什么不能在检索层 |
| 03 | `03-引用组装与问答编排.md` | 命中 → 参考资料 → 回答 | 引用编号怎么对齐，Prompt 为什么不能用 formatted() |
| 04 | `04-Mock模型与接口联调.md` | 启动类 + Controller | 整条链路怎么串起来 |
| **04A** | **`04A-后端接口实现与前端调用.md`** | **接口层专项：网络请求进来后怎么编排，前端怎么消费 SSE** | **SSE 到底怎么实现，`pickUsed()` 怎么防假阳性** |
| 05 | `05-中文BM25与RRF混合检索.md` | 加一路关键词检索 | 纯向量检索在哪会失灵，RRF 怎么融合 |
| 06 | `06-接真实大模型DeepSeek.md` | 换掉 Mock | 两个 ChatModel bean 为什么会冲突 |
| 07 | `07-持久化与知识库管理.md` | PostgreSQL + Flyway | 为什么数据库是唯一事实源 |

**读法**：每篇都是「任务 → 设计 → 代码 → 验证 → 坑 → 备选方案」。
代码全在文档里，**复制到你自己的工程**，别直接改文档。

**两期划分**：
- **一期（01~04A）**：最小闭环，能跑通、能验证、不依赖外部服务
- **二期（05~07）**：混合检索、真实模型、持久化——真实产品需要的东西

### 三条主线的读法

| 主线 | 文档 | 关注点 |
|---|---|---|
| **业务链** | 01 → 02 → 03 → 04 | 分块 → 检索 → 编排 → 接口 |
| **接口链** | **04A** | 网络请求进来到响应的完整路径 |
| **工程链** | 05 → 06 → 07 | 混合检索 → 真实模型 → 持久化 |

**04A 是接口层的专项**，什么时候读都行：
- 想搞懂"SSE 到底怎么实现" → 读 04A
- 想搞懂"拿到内容后怎么编排" → 读 04A
- 单纯按顺序做 → 04A 放在 04 后面刚好衔接

---

## 三、RAG 的四层结构

这是整个教程的骨架。**先记住这四层，后面的文档都是在填某一层。**

```
┌─────────────────────────────────────────────┐
│  Web 层          DocumentController           │  ← 04
│                  ChatController               │
├─────────────────────────────────────────────┤
│  编排层          ChatService（检索→组装→生成）│  ← 03
│                  DocumentIndexService（入库）  │  ← 01
├─────────────────────────────────────────────┤
│  领域层          SentenceChunker（分块）      │  ← 01
│                  RetrievalService（检索）      │  ← 02
│                  CitationBuilder（引用）       │  ← 03
│                  Bm25Searcher / RrfFusion     │  ← 05
├─────────────────────────────────────────────┤
│  基础设施        EmbeddingModel（ONNX）        │  ← 01
│                  SimpleVectorStore（内存）     │  ← 01
│                  ChatClient（DeepSeek/Mock）   │  ← 04/06
└─────────────────────────────────────────────┘
```

---

## 四、为什么必须从下往上做

一个"上传并检索"的接口，底下藏着 5 个独立关注点。如果直接写 Controller：

- 编译不过（依赖的 Service 还不存在）
- 就算硬凑出来也编译过了，出问题时你得同时怀疑 5 个地方
- 每一层都没被单独验证过

**从下往上做的收益**：

| 层次 | 单独怎么验证 | 不需要什么 |
|---|---|---|
| 分块器 | 跑单元测试 | 不用启动应用、不用模型、不用数据库 |
| 向量库封装 | 跑单元测试（mock 掉 EmbeddingModel） | 不用真模型 |
| 检索服务 | 打印 topK 分数看分布 | 不用 Web 层 |
| 问答编排 | 打印拼好的 Prompt | 不用真模型（用 Mock） |
| Controller | curl | —— |

**这就是为什么第 01 篇从分块器开始，而不是从接口开始。**

---

## 五、五个关键设计决策（贯穿全套教程）

### 决策 1：先不用数据库

`SimpleVectorStore` 存内存 + JSON 快照。

- ✅ 零依赖，专注 RAG 本身
- ❌ 重启丢 docName（快照里只有 id）
- ❌ 不能增量更新

**什么时候上数据库**：第 07 篇。

### 决策 2：先不接真实大模型

用 `MockChatModel` 回显检索到的资料。

**为什么**：RAG 出问题常常不在检索，而在"模型没根据资料回答"。
一开始就用真实模型，你分不清是"没检索到"还是"模型没听话"。

**什么时候接真模型**：第 06 篇。

### 决策 3：阈值判定放在编排层，不放检索层

检索层 `similarityThreshold(0.0)`，编排层才判"够不够相关"。

**为什么**：阈值设在检索层，你就看不到低分命中，没法调参。
调参时你需要看到"相关问题的得分是 0.72，无关问题是 0.18"这样的对比。

### 决策 4：vectorId 用确定性哈希

```
md5(docName + ":" + chunkIndex + ":" + sha256(content))
```

**为什么**：随机 id → 重复上传产生重复向量 → 挤占 topK → 浪费召回率。
确定性 id → 重复上传覆盖 → 天然幂等。

### 决策 5：只收纯文本

先不接 PDF/Tika。

**为什么**：解析器是独立关注点，和 RAG 主链路混在一起学，两边都学不透。
第 07 篇再补。

---

## 六、当前进度

| 步骤 | 内容 | 状态 |
|---|---|---|
| 1 | archetype 改造 + `pom.xml` + `application.yml` + 模型下载 | ✅ 完成（pom/yml 完好，archetype 残留待删） |
| 2 | **01B：7 个基础类**（RagProperties/AiConfig/VectorStoreManager/ChunkDraft/SentenceChunker/DocumentIndexService/Hit/RetrievalService） | ⬜ **当前该做的** |
| 3 | 检索服务 | ⬜ 02 篇 |
| 4 | 引用 + 问答编排 | ⬜ 03 篇 |
| 5 | Mock + Controller | ⬜ 04 篇 |
| 6 | BM25 + RRF | ⬜ 05 篇（二期） |
| 7 | DeepSeek | ⬜ 06 篇（二期） |
| 8 | 持久化 | ⬜ 07 篇（二期） |

### 本机已验证的环境事实

这些不是猜的，是在这台机器上跑出来的：

| 事实 | 数据 |
|---|---|
| 分块结果 | `erp-requirements.md` → **3 块**（417 / 405 / 318 字） |
| 向量维度 | **512**（bge-small-zh-v1.5） |
| 模型初始化 | **1.3 秒**（CPU） |
| 嵌入 3 条文本 | **0.98 秒**（CPU） |
| 相关问题 top1 分 | **0.62 ~ 0.73** |
| 无关问题 top1 分 | **0.21 ~ 0.25** |
| DJL CPU 库 | **256MB**（vs CUDA 版 3GB） |

**DLJ 踩坑结论**：`-Dai.djl.pytorch.variants=cpu` 在 DJL 0.32.0 里**不存在**，
唯一有效的开关是 `PYTORCH_LIBRARY_PATH` 环境变量。详见 02 篇第七章专项。

---

## 七、本机环境备忘

### JDK

```powershell
$env:JAVA_HOME="D:\Program Files (x86)\DevelopmentEnvironment\Java\jdk-17.0.3.1"
$env:Path="$env:JAVA_HOME\bin;$env:Path"
```

**每个新终端都要重设**。`JAVA_HOME` 是空的，PowerShell 不继承。

### 首次启动会下载 ~3GB ⚠️ 已解决

Spring AI 的 `transformers` starter 底层是 **DJL + PyTorch**（**不是 ONNX Runtime**），
首次运行会下载 CUDA 原生库（`torch_cuda.dll` 927MB + `cublasLt64_12.dll` 473MB + ...）。

**本机已实测出解决方案**（详见 `02-向量检索与相似度阈值.md` 第七章专项）：

```powershell
# 一次性：下载 CPU 版原生库到 C:\Users\lxy\.djl.ai\pytorch-cpu（约 256MB）
# 之后每次启动前设：
$env:PYTORCH_LIBRARY_PATH="C:\Users\lxy\.djl.ai\pytorch-cpu"
```

设了之后**完全跳过下载**，模型初始化 1.3 秒，嵌入 3 条文本 1 秒，CPU 够用。

> 踩过的坑：`-Dai.djl.pytorch.variants=cpu` 这个属性在 DJL 0.32.0 里**根本不存在**，
> 设了也没用。唯一有效的开关是 `PYTORCH_LIBRARY_PATH` 环境变量。

### 模型文件

```
SpringAI-RAG/models/bge-small-zh/
├── model.onnx      94,851,877 字节
├── tokenizer.json  439,125 字节
└── config.json     716 字节
```

已被 `.gitignore` 忽略。**不要提交进仓库**。

### 启动必须 cd 到工程目录

模型路径 `file:./models/...` 是**相对于启动时的工作目录**，不是相对于 `application.yml`。

```powershell
cd "c:\Users\lxy\Desktop\work\my\agent\L-Agent\SpringAI-RAG"
mvn -B spring-boot:run
```

---

## 八、每篇的完成标准

| 文档 | 完成标准 |
|---|---|
| 01 | 5 个单测全绿；`mvn compile` 成功 |
| 02 | 打印出相关问题/无关问题的 top1 分数差 |
| 03 | 打印出拼好的 Prompt，能看到 `[1] [2]` 编号 |
| 04 | `curl /api/chat` 返回带引用的回答 |
| 05 | 稠密 + 稀疏两路都有结果，RRF 融合后排序合理 |
| 06 | 真实模型回答里出现 `[1]` 且能对应回原文 |
| 07 | 重启应用数据还在；删掉向量文件能从数据库重建 |

**每一篇做完都能立刻验证，不需要等全部做完。**
