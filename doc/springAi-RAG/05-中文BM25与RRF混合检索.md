# 05-中文 BM25 与 RRF 混合检索

> 上一篇：`04-Mock模型与接口联调.md`
> 下一篇：`06-接真实大模型DeepSeek.md`

**这是二期第一篇，也是整套教程里性价比最高的一篇。**

---

## 一、这个任务从 0 到 1 要做什么

### 1.1 一句话目标

**加一路关键词检索，让"精确词"也能被找到，再把两路结果融合成一份更好的排序。**

### 1.2 先看清纯向量检索的短板

你已经跑通了稠密检索。现在想一个场景：

> 资料里写的是"退换货处理流程"，用户问的是"**退货入库**"。

向量检索会怎么表现？
- "退货入库" 和 "退换货处理流程" 语义相近 → 会被召回 ✅
- 但如果资料里写的是"货品退回业务"，用户问"退货入库" → **可能召回也可能不召回**，取决于模型对这两个词的语义理解

**更典型的失败场景**：

| 用户问 | 资料里写的 | 纯向量能召回吗 |
|---|---|---|
| `SB-2024-001`（订单号） | `采购订单SB-2024-001已审批` | ⚠️ 勉强，但编号本身没有语义 |
| `接口 /api/erp/po/sync` | 同上 | ⚠️ 同上 |
| `张伟`（人名） | `申请人：张伟` | ⚠️ 人名几乎没有语义 |

**关键词检索（BM25）在这些场景是碾压性的优势。**

### 1.3 为什么不能只要 BM25

反过来也有问题：

| 用户问 | 资料里写的 | 纯 BM25 能召回吗 |
|---|---|---|
| "订单金额很高要谁批" | "超过 20 万元需总经理审批" | ❌ 关键词完全对不上 |

**纯向量理解语义，纯 BM25 匹配字面。RAG 需要两者。**

### 1.4 混合检索的三步

```
问题 "退货入库需要质检吗"
 │
 ├─ 稠密路：向量检索，语义相近 → top20
 ├─ 稀疏路：BM25，关键词命中 → top20
 └─ RRF 融合 → 排序 → 相邻块去重 → top5
```

---

## 二、关键设计决策

### 2.1 决策 1：中文分词用 unigram + bigram

中文没有空格，需要自己切。参考项目的 `ChineseTokenizer` 用了一个轻量方案：

```java
// 输入：退货入库
// unigram：退 货 入 库
// bigram：  退货 货入 入库
```

**为什么 bigram 关键**：
- 只用 unigram → "退货" 拆成 "退" + "货"，噪音大
- 只用 bigram → 漏掉单字查询
- **两者都要** → 兼顾精度和召回

参考项目还做了一个关键设计：**短 CJK 串整体也作为一个 token**。

```java
if (token.length() <= 8) {
    tokens.add(token);   // "退货入库" 整体也进索引
}
```

**为什么**：这样精确查询"退货入库"能直接命中一个完整 token，
idf 高、分数高。bigram 只能命中"退货"和"入库"两个 token，分数分散。

### 2.2 决策 2：BM25 的三个参数

```
score(D, Q) = Σ IDF(q) × (tf × (k1 + 1)) / (tf + k1 × (1 - b + b × |D|/avgdl))
```

| 参数 | 默认 | 含义 |
|---|---|---|
| `k1` | 1.2 | 词频饱和速度。越大，重复出现的词加分越多 |
| `b` | 0.75 | 文档长度惩罚。0 = 不惩罚，1 = 完全按长度归一 |
| `avgdl` | 计算得出 | 语料平均文档长度 |

**IDF 公式**（参考项目用的版本）：

```java
double idf = Math.log(1 + (n - df + 0.5) / (df + 0.5));
```

`n` = 文档总数，`df` = 包含该词的文档数。
`df` 越小 → idf 越大 → 该词越稀有 → 越能区分文档。

### 2.3 决策 3：RRF 融合（不看分数，只看排名）

**为什么不用加权求和？**

稠密路的分数是 cosine（0~1），BM25 的分数是无界正数（可能是 5、可能是 50）。
**量纲完全不同**，没法直接相加。

除非你花大力气做归一化，而归一化又很脆弱（换个语料就失效）。

**RRF（Reciprocal Rank Fusion）只用排名，不用分数**：

```
score(d) = Σ 1 / (k + rank(d) + 1)
```

`k` 通常取 60。参考项目用的就是 `rrf-k: 60`。

**这个公式的妙处**：

- 一个文档在两路都排第 1 → `1/62 + 1/62 ≈ 0.0323`
- 一个文档只在稠密路排第 1 → `1/62 ≈ 0.0161`

**两路都认可的文档，天然排在前面。** 不需要任何归一化。

### 2.4 决策 4：相邻块去重

融合后可能出现：

```
#1 [chunk 12] 订单金额不超过 5 万元：仅需部门经理审批
#2 [chunk 13] 订单金额超过 5 万元…追加财务总监审批
#3 [chunk 14] 订单金额超过 20 万元…总经理审批
```

**三条都是同一段内容的连续切片**。全塞进 Prompt 是浪费。

参考项目的 `RrfFusion` 里做了去重：

```java
boolean adjacent = result.stream().anyMatch(kept ->
        kept.docId() == candidate.docId()
                && Math.abs(kept.chunkIndex() - candidate.chunkIndex()) <= 1);
if (!adjacent) {
    result.add(candidate);
}
```

---

## 三、代码

### 3.1 `src/main/java/com/xiaoli/rag/retrieval/ChineseTokenizer.java`

```java
package com.xiaoli.rag.retrieval;

import java.util.ArrayList;
import java.util.HashMap;
import java.util.List;
import java.util.Map;
import java.util.Set;
import java.util.regex.Matcher;
import java.util.regex.Pattern;

/**
 * 轻量 CJK 分词器，给 BM25 路径用：
 * - 拉丁字母/数字的词原样保留
 * - CJK 连续串产出 unigram + bigram（+ 整串本身）
 * - 常见单字停用词丢弃
 *
 * <p>这样不用引入 Lucene 依赖。以后换 Lucene / Milvus BM25，
 * 只需要改 Bm25Searcher，这个类可以删掉。
 */
public final class ChineseTokenizer {

    private static final Pattern TOKEN_PATTERN = Pattern.compile("[a-zA-Z0-9_]+|[\\u4e00-\\u9fa5]+");

    /** 常见单字虚词 */
    private static final Set<Character> STOP_CHARS = Set.of(
            '的', '了', '是', '在', '和', '与', '及', '或', '有', '无', '不', '需', '要',
            '这', '那', '个', '我', '你', '他', '她', '它', '们', '就', '都', '而', '被',
            '把', '对', '从', '到', '为', '以', '于', '中', '上', '下', '还', '也', '很'
    );

    /** 英文停用词 */
    private static final Set<String> STOP_WORDS = Set.of(
            "the", "and", "or", "of", "to", "is", "are", "a", "an", "in", "on", "for", "with"
    );

    private ChineseTokenizer() {
    }

    public static List<String> tokenize(String text) {
        List<String> tokens = new ArrayList<>();
        if (text == null || text.isBlank()) {
            return tokens;
        }
        Matcher matcher = TOKEN_PATTERN.matcher(text.toLowerCase());
        while (matcher.find()) {
            String token = matcher.group();
            char first = token.charAt(0);
            if (first < 128) {
                // 英文/数字：长度 > 1 或不是停用词/数字才保留
                if (token.length() > 1 || !STOP_WORDS.contains(token)) {
                    if (token.length() > 1 || !Character.isDigit(first)) {
                        tokens.add(token);
                    }
                }
                continue;
            }
            // CJK：unigram
            for (int i = 0; i < token.length(); i++) {
                char c = token.charAt(i);
                if (!STOP_CHARS.contains(c)) {
                    tokens.add(String.valueOf(c));
                }
            }
            // CJK：bigram
            for (int i = 0; i + 1 < token.length(); i++) {
                tokens.add(token.substring(i, i + 2));
            }
            // CJK：整串（短串才加，避免超长串污染索引）
            if (token.length() <= 8) {
                tokens.add(token);
            }
        }
        return tokens;
    }

    public static Map<String, Integer> termFrequency(List<String> tokens) {
        Map<String, Integer> tf = new HashMap<>();
        for (String token : tokens) {
            tf.merge(token, 1, Integer::sum);
        }
        return tf;
    }
}
```

### 3.2 `src/main/java/com/xiaoli/rag/retrieval/Bm25Searcher.java`

**需要一个"按知识库取所有 chunk"的入口。** 本教程是内存方案，所以从 `VectorStoreManager` 里拿。

先给 `VectorStoreManager` 加一个方法：

```java
    /** 取出全部向量条目（BM25 建索引用）。 */
    public List<Document> all() {
        return store.similaritySearch(SearchRequest.builder()
                .query("*")
                .topK(100_000)
                .similarityThreshold(0.0)
                .build());
    }
```

然后：

```java
package com.xiaoli.rag.retrieval;

import com.xiaoli.rag.document.VectorStoreManager;
import org.slf4j.Logger;
import org.slf4j.LoggerFactory;
import org.springframework.ai.document.Document;
import org.springframework.stereotype.Component;

import java.util.ArrayList;
import java.util.HashMap;
import java.util.List;
import java.util.Map;
import java.util.concurrent.ConcurrentHashMap;

/**
 * 基于 BM25 的关键词检索路径。
 *
 * <p>索引缓存在内存，按库隔离；入库/删除后主动失效。
 * 数据来源是向量库里存的原文（内存方案没有独立的 chunk 表）。
 */
@Component
public class Bm25Searcher {

    private static final Logger log = LoggerFactory.getLogger(Bm25Searcher.class);

    /** 索引缓存有效期（毫秒） */
    private static final long INDEX_TTL_MS = 60_000L;
    /** BM25 词频饱和参数 */
    private static final double K1 = 1.2;
    /** BM25 文档长度归一参数 */
    private static final double B = 0.75;

    private final VectorStoreManager vectors;
    private final Map<Long, Index> cache = new ConcurrentHashMap<>();

    public Bm25Searcher(VectorStoreManager vectors) {
        this.vectors = vectors;
    }

    /** 入库/删除后调用，强制下次重建索引。 */
    public void invalidate(long kbId) {
        cache.remove(kbId);
    }

    public List<Hit> search(long kbId, String query, int topK) {
        Index index = cache.compute(kbId, (key, existing) -> {
            if (existing == null || System.currentTimeMillis() - existing.builtAt() > INDEX_TTL_MS) {
                return build(key);
            }
            return existing;
        });
        if (index.docs().isEmpty()) {
            return List.of();
        }

        Map<String, Integer> queryTf = ChineseTokenizer.termFrequency(ChineseTokenizer.tokenize(query));
        if (queryTf.isEmpty()) {
            return List.of();
        }

        int n = index.docs().size();
        List<Scored> scored = new ArrayList<>();
        for (DocTerms doc : index.docs()) {
            double score = 0;
            for (Map.Entry<String, Integer> entry : queryTf.entrySet()) {
                String term = entry.getKey();
                Integer df = index.df().get(term);
                if (df == null) {
                    continue;
                }
                int tf = doc.tf().getOrDefault(term, 0);
                if (tf == 0) {
                    continue;
                }
                double idf = Math.log(1 + (n - df + 0.5) / (df + 0.5));
                double denom = tf + K1 * (1 - B + B * doc.length() / Math.max(1.0, index.avgdl()));
                score += idf * (tf * (K1 + 1) / denom) * entry.getValue();
            }
            if (score > 0) {
                scored.add(new Scored(doc, score));
            }
        }

        scored.sort((a, b) -> Double.compare(b.score(), a.score()));
        List<Hit> hits = new ArrayList<>();
        for (int i = 0; i < scored.size() && i < topK; i++) {
            Scored s = scored.get(i);
            hits.add(new Hit(s.doc().id(), s.doc().docName(), s.doc().chunkIndex(),
                    s.doc().content(), 0, s.score(), "sparse"));
        }
        return hits;
    }

    private Index build(long kbId) {
        long start = System.currentTimeMillis();
        List<DocTerms> docs = new ArrayList<>();
        Map<String, Integer> df = new HashMap<>();
        long totalLength = 0;

        for (Document document : vectors.all()) {
            String text = document.getText();
            List<String> tokens = ChineseTokenizer.tokenize(text);
            Map<String, Integer> tf = ChineseTokenizer.termFrequency(tokens);
            DocTerms docTerms = new DocTerms(
                    document.getId(),
                    String.valueOf(document.getMetadata().getOrDefault("docName", "")),
                    intValue(document.getMetadata().get("chunkIndex")),
                    text,
                    tf,
                    tokens.size());
            docs.add(docTerms);
            totalLength += tokens.size();
            for (String term : tf.keySet()) {
                df.merge(term, 1, Integer::sum);
            }
        }

        double avgdl = docs.isEmpty() ? 0 : (double) totalLength / docs.size();
        log.info("Built BM25 index chunks={} terms={} took={}ms",
                docs.size(), df.size(), System.currentTimeMillis() - start);
        return new Index(List.copyOf(docs), Map.copyOf(df), avgdl, System.currentTimeMillis());
    }

    private int intValue(Object value) {
        if (value instanceof Number number) {
            return number.intValue();
        }
        return 0;
    }

    private record Index(List<DocTerms> docs, Map<String, Integer> df, double avgdl, long builtAt) {
    }

    private record DocTerms(String id, String docName, int chunkIndex, String content,
                            Map<String, Integer> tf, int length) {
    }

    private record Scored(DocTerms doc, double score) {
    }
}
```

### 3.3 `Hit` 要扩展（加 sparseScore）

因为融合时需要同时看两路的分数：

```java
package com.xiaoli.rag.retrieval;

/**
 * 一条检索命中。
 *
 * @param id          向量 id
 * @param docName     来源文档名
 * @param chunkIndex  该文档内的分块序号
 * @param content     分块正文
 * @param denseScore  稠密路分数（cosine，>0 表示来自稠密路）
 * @param sparseScore 稀疏路分数（BM25，>0 表示来自稀疏路）
 * @param source      来源标记：dense / sparse / both
 */
public record Hit(String id,
                  String docName,
                  int chunkIndex,
                  String content,
                  double denseScore,
                  double sparseScore,
                  String source) {

    /** 融合后的展示分数：优先用稠密分（可解释），否则用稀疏分 */
    public double fusedScore() {
        return denseScore > 0 ? denseScore : sparseScore;
    }
}
```

> **注意**：这会改动 01~04 篇的 `Hit`。改动点：
> - `RetrievalService` 里构造 Hit 时 dense 路径传 `score, 0, "dense"`
> - `CitationBuilder` 用 `hit.fusedScore()` 取分数

### 3.4 `src/main/java/com/xiaoli/rag/retrieval/RrfFusion.java`

```java
package com.xiaoli.rag.retrieval;

import java.util.ArrayList;
import java.util.HashMap;
import java.util.HashSet;
import java.util.List;
import java.util.Map;
import java.util.Set;

/**
 * Reciprocal Rank Fusion：score(d) = Σ 1 / (k + rank + 1)。
 *
 * <p>只依赖排名，不依赖分数，所以稠密路的 cosine 和 BM25 的分数
 * 可以直接融合，不需要做任何归一化。
 *
 * <p>另外做了相邻块去重：同一文档的相邻块只留排名更高的那条，
 * 避免 topK 全是同一段的连续切片。
 */
public final class RrfFusion {

    private RrfFusion() {
    }

    public static List<Hit> fuse(List<Hit> dense, List<Hit> sparse, int k, int topN) {
        List<Hit> denseHits = dense == null ? List.of() : dense;
        List<Hit> sparseHits = sparse == null ? List.of() : sparse;

        Set<String> denseIds = new HashSet<>();
        Set<String> sparseIds = new HashSet<>();
        Map<String, Double> scores = new HashMap<>();
        Map<String, Hit> cache = new HashMap<>();

        accumulate(denseHits, k, scores, cache, denseIds);
        accumulate(sparseHits, k, scores, cache, sparseIds);

        List<Hit> merged = scores.entrySet().stream()
                .sorted(Map.Entry.<String, Double>comparingByValue().reversed())
                .map(entry -> {
                    Hit hit = cache.get(entry.getKey());
                    boolean inDense = denseIds.contains(entry.getKey());
                    boolean inSparse = sparseIds.contains(entry.getKey());
                    String source = inDense && inSparse ? "both" : (inDense ? "dense" : "sparse");
                    return hit.withFused(entry.getValue(), source);
                })
                .toList();

        int limit = Math.max(1, topN);
        List<Hit> result = new ArrayList<>();
        for (Hit candidate : merged) {
            boolean adjacent = result.stream().anyMatch(kept ->
                    kept.docName().equals(candidate.docName())
                            && Math.abs(kept.chunkIndex() - candidate.chunkIndex()) <= 1);
            if (!adjacent) {
                result.add(candidate);
            }
            if (result.size() >= limit) {
                break;
            }
        }
        return result;
    }

    private static void accumulate(List<Hit> hits, int k, Map<String, Double> scores,
                                   Map<String, Hit> cache, Set<String> ids) {
        for (int i = 0; i < hits.size(); i++) {
            Hit hit = hits.get(i);
            String id = hit.id();
            ids.add(id);
            scores.merge(id, 1.0 / (k + i + 1), Double::sum);
            cache.merge(id, hit, Hit::merge);
        }
    }
}
```

### 3.5 `Hit` 要加两个方法

```java
    /** 融合后的新 Hit。 */
    public Hit withFused(double fusedScore, String source) {
        return new Hit(id, docName, chunkIndex, content, denseScore, sparseScore, source);
    }

    /** 两路命中同一块时合并分数（取大的）。 */
    public Hit merge(Hit other) {
        return new Hit(id, docName, chunkIndex, content,
                Math.max(denseScore, other.denseScore),
                Math.max(sparseScore, other.sparseScore),
                source);
    }
```

### 3.6 `RetrievalService` 改成两路

```java
@Service
public class RetrievalService {

    private static final Logger log = LoggerFactory.getLogger(RetrievalService.class);

    private final VectorStoreManager vectors;
    private final Bm25Searcher bm25;
    private final RagProperties props;

    public RetrievalService(VectorStoreManager vectors, Bm25Searcher bm25, RagProperties props) {
        this.vectors = vectors;
        this.bm25 = bm25;
        this.props = props;
    }

    public List<Hit> search(String question, int topK) {
        int limit = topK > 0 ? topK : props.getTopK();
        List<Hit> dense = denseSearch(question, props.getDenseTopK());
        List<Hit> sparse = bm25.search(props.getKbId(), question, props.getSparseTopK());

        List<Hit> fused = RrfFusion.fuse(dense, sparse, props.getRrfK(), limit);

        log.info("retrieve question={} dense={} sparse={} fused={}",
                question, dense.size(), sparse.size(), fused.size());
        return fused;
    }

    private List<Hit> denseSearch(String question, int topK) {
        SearchRequest request = SearchRequest.builder()
                .query(question)
                .topK(topK)
                .similarityThreshold(0.0)
                .build();
        List<Hit> hits = new ArrayList<>();
        for (Document document : vectors.search(request)) {
            Map<String, Object> metadata = document.getMetadata();
            hits.add(new Hit(
                    document.getId(),
                    stringValue(metadata.get("docName")),
                    intValue(metadata.get("chunkIndex")),
                    document.getText(),
                    Math.max(0, document.getScore()),
                    0,
                    "dense"));
        }
        return hits;
    }
}
```

### 3.7 配置项补上

```yaml
rag:
  top-k: 5
  dense-top-k: 20      # 稠密路取几条
  sparse-top-k: 20     # 稀疏路取几条
  rrf-k: 60            # RRF 平滑常数
  score-threshold: 0.30
```

`RagProperties` 里对应加上 `denseTopK` / `sparseTopK` / `rrfK`。

---

## 四、验证

### 4.1 加个单测验证中文分词

`src/test/java/com/xiaoli/rag/retrieval/ChineseTokenizerTest.java`

```java
package com.xiaoli.rag.retrieval;

import org.junit.jupiter.api.Test;

import java.util.List;

import static org.junit.jupiter.api.Assertions.assertFalse;
import static org.junit.jupiter.api.Assertions.assertTrue;

class ChineseTokenizerTest {

    @Test
    void 中文产出单字双字和整串() {
        List<String> tokens = ChineseTokenizer.tokenize("退货入库");
        assertTrue(tokens.contains("退"));
        assertTrue(tokens.contains("退货"));
        assertTrue(tokens.contains("入库"));
        assertTrue(tokens.contains("退货入库"), "短串整体也应进索引");
    }

    @Test
    void 英文单词保留原样() {
        List<String> tokens = ChineseTokenizer.tokenize("接口 /api/erp/po/sync");
        assertTrue(tokens.contains("api"));
        assertTrue(tokens.contains("erp"));
        assertTrue(tokens.contains("po"));
        assertTrue(tokens.contains("sync"));
    }

    @Test
    void 停用字被丢弃() {
        List<String> tokens = ChineseTokenizer.tokenize("的 了 是");
        assertFalse(tokens.contains("的"));
        assertFalse(tokens.contains("了"));
        assertFalse(tokens.contains("是"));
    }

    @Test
    void 空输入返回空列表() {
        assertTrue(ChineseTokenizer.tokenize("").isEmpty());
        assertTrue(ChineseTokenizer.tokenize(null).isEmpty());
    }
}
```

```powershell
mvn -B test
```

### 4.2 端到端对比

```powershell
# 稠密 + 稀疏混合
curl -X POST "http://localhost:8080/api/chat" `
  -H "Content-Type: application/json" `
  -d '{"question":"退货入库是否需要质检？"}'

# 关键词精确匹配场景（纯向量容易漏）
curl -X POST "http://localhost:8080/api/chat" `
  -H "Content-Type: application/json" `
  -d '{"question":"接口 /api/erp/po/sync 的幂等设计是什么？"}'
```

### 4.3 看融合效果

把日志级别调到 DEBUG，观察 dense / sparse / fused 三个数量：

```yaml
logging:
  level:
    com.xiaoli.rag: DEBUG
```

```
retrieve question=... dense=3 sparse=2 fused=3
```

`fused` 接近 `dense + sparse` 说明两路有互补。

---

## 五、坑

### 坑 1：`Hit` 改动会波及前面几篇

本篇把 `Hit` 从 5 个字段改成 7 个（加了 `denseScore` / `sparseScore` / `source`）。

**要同步改**：

- `RetrievalService`（02 篇）的构造调用
- `CitationBuilder`（03 篇）取分数的地方改成 `hit.fusedScore()`
- `ChatService`（03 篇）判阈值的地方改成 `hit.fusedScore()`

**这是真实工程里很常见的情况**：加一个字段，牵动一片。
所以字段设计要慎重。

### 坑 2：`Cache.merge` 的冲突策略

```java
cache.merge(id, hit, Hit::merge);
```

`Hit::merge` 要取两路的**最大分数**，不能取第一个或最后一个——
否则稠密路的分数会被稀疏路的 0 覆盖。

### 坑 3：BM25 索引和向量库不同步

内存方案里，BM25 索引是从向量库里读原文建出来的。
**入库后必须 `bm25.invalidate()`**，否则搜到的是旧内容。

参考项目在 `IngestPipeline` 里调了：

```java
bm25.invalidate(doc.kbId());
```

### 坑 4：`vectors.all()` 用 `query("*")` 拿全量

这是**利用了 SimpleVectorStore 的一个副作用**——它不会真的算 embedding，
只是返回全部文档。

**这在生产环境不可用**（Milvus 之类的真实向量库会真的去算查询向量）。
生产方案应该从数据库的 chunk 表读原文（参考项目就是这么做的）。

### 坑 5：IDF 在语料太小时会失真

只有 3 个 chunk 时，某个词的 `df=1`，`idf = log(1 + (3-1+0.5)/(1+0.5)) ≈ log(3) ≈ 1.1`，
看起来正常。但语料只有 1 个文档时，所有词的 idf 一样，BM25 退化成词频排序。

**所以 BM25 需要一定规模的语料才有意义**。3 个 chunk 的示例文档只能验证"跑通了"，
不能验证"效果好"。

### 坑 6：`topK` 别设太小

`dense-top-k=20` 是**候选池**，不是最终给模型的条数。
最终还是取 `top-k=5`。

留候选池是为了后续 rerank。参考项目就是这么配的。

---

## 六、其它解决方案（混合检索）

### 6.1 RRF 的变体

| 变体 | 做法 | 适用 |
|---|---|---|
| **标准 RRF**（现在用的） | `Σ 1/(k+rank+1)` | 通用，默认选它 |
| 加权 RRF | 每路给不同权重 | 已知某路更准时 |
| RRF + 分数微调 | 先 RRF 排序，再用原分微调 | 想要精细排序 |

`k` 的取值：60 是经验值。**k 越小 → 头名差距越大；k 越大 → 越接近平均排名。**

### 6.2 不用 RRF 的替代方案

| 方案 | 做法 | 优缺点 |
|---|---|---|
| 归一化后加权求和 | 两路分数各自 min-max 归一化再加权 | 直观，但归一化脆弱 |
| 倒数排名加权 | `Σ weight_i / rank_i` | 本质是 RRF 的简化版 |
| Learning to Rank | 训练一个模型融合 | 效果最好，要标注数据 |

**生产环境常见做法**：RRF 打底 + 一个 cross-encoder reranker 精排。

### 6.3 Rerank 模型

```
召回（BM25 + 向量，top 50~100）
  → RRF 融合
  → Cross-Encoder 精排（问题+文档一起进模型算相关性）
  → 取 top 5
```

**Cross-Encoder vs Bi-Encoder**：

| | Bi-Encoder（向量模型） | Cross-Encoder |
|---|---|---|
| 输入 | 问题、文档**分别**编码 | 问题+文档**拼一起**编码 |
| 速度 | 快，可预计算文档向量 | 慢，每个 (问题,文档) 对都要算 |
| 精度 | 一般 | 高 |
| 用在哪 | 召回（第一阶段） | 精排（第二阶段） |

参考项目的 README 把 rerank 列为 P2 阶段（`rerank-enabled: false`）。

### 6.4 换用有原生混合检索的向量库

| 向量库 | 混合检索 |
|---|---|
| Milvus | 原生 BM25 函数，`hybridSearch` 一条命令搞定 |
| Qdrant | sparse + dense 向量原生支持 |
| Elasticsearch | 全文 + 向量一体 |
| PGVector | SQL 层面 JOIN |

**用了这类库，RRF 就由数据库内部做了**，你不用自己写。

参考项目第二阶段就切 Milvus，正是为了用它的原生混合检索。

### 6.5 中文分词的其他选择

| 方案 | 优点 | 缺点 |
|---|---|---|
| **unigram + bigram**（现在用的） | 零依赖、够用 | 无词典，不懂领域词 |
| jieba | 词典分词，懂领域词 | 多一个依赖 |
| Lucene IK Analyzer | 成熟、生产常用 | 要引入 Lucene |
| HanLP | 效果好 | 重 |

参考项目选 unigram+bigram，注释里写明了原因：

> 这样避免了首版引入 Lucene 依赖。以后换 Lucene/Milvus BM25 只动 Bm25Searcher。

---

## 七、踩坑总表（截至本步）

| # | 坑 | 症状 | 解决 |
|---|---|---|---|
| 26 | **`Hit` 加字段波及多处** | 编译错误散落 | 集中改，或封装 Builder |
| 27 | **`cache.merge` 取错值** | 稠密切分被稀疏的 0 覆盖 | `Hit::merge` 取 max |
| 28 | **入库后 BM25 索引没失效** | 搜到旧内容 | `bm25.invalidate(kbId)` |
| 29 | **语料太小 IDF 失真** | BM25 效果差 | 需要一定规模的 chunk |
| 30 | **`query("*")` 拿全量** | 生产换库后失效 | 生产从数据库 chunk 表读 |

---

## 八、下一步

### 第 06 步：接真实 DeepSeek

- `pom.xml` 加 `spring-ai-starter-model-deepseek`
- `application.yml` 改 `spring.ai.model.chat: deepseek`，配 `api-key`
- **删掉 `ChatConfig`**（或加 `@Profile("mock")`）——两个 ChatModel bean 会冲突
- `.call()` 改 `.stream().content()` 做流式输出

### 第 07 步：持久化与知识库管理

- PostgreSQL + Flyway（需要启 Docker Desktop）
- `chunk` 表作为唯一事实源
- 向量索引重建
- PDF/DOCX 解析 + 页码
