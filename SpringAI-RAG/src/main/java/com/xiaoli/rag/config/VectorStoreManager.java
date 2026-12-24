package com.xiaoli.rag.config;

import com.fasterxml.jackson.core.type.TypeReference;
import com.fasterxml.jackson.databind.ObjectMapper;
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
 * SimpleVectorStore 的包装层，补上它缺的能力：
 * - 维护已入库的向量 id 集合（用于计数 / 查重）
 * - 串行化 save()，避免并发入库把快照文件写坏
 * - 重启后从快照恢复 id 集合
 */
@Component
public class VectorStoreManager {

    private static final Logger log = LoggerFactory.getLogger(VectorStoreManager.class);

    private final SimpleVectorStore store;
    private final RagProperties props;
    private final ObjectMapper objectMapper;

    /** 已入库的向量 id 集合 */
    private final Set<String> indexedIds = ConcurrentHashMap.newKeySet();

    /** 保护 save() 的锁 */
    private final ReentrantLock saveLock = new ReentrantLock();

    public VectorStoreManager(SimpleVectorStore store, RagProperties props, ObjectMapper objectMapper) {
        this.store = store;
        this.props = props;
        this.objectMapper = objectMapper;
        loadIds();
    }

    /** 批量入库 */
    public void add(List<Document> documents) {
        if (documents == null || documents.isEmpty()) {
            return;
        }
        store.add(documents);
        for (Document document : documents) {
            indexedIds.add(document.getId());
        }
    }

    /** 批量删除 */
    public void delete(List<String> vectorIds) {
        if (vectorIds == null || vectorIds.isEmpty()) {
            return;
        }
        store.delete(vectorIds);
        indexedIds.removeAll(vectorIds);
    }

    /** 相似度检索 */
    public List<Document> search(SearchRequest request) {
        return store.similaritySearch(request);
    }

    /** 保存快照到磁盘 */
    public void save() {
        saveLock.lock();
        try {
            File file = new File(props.getVectorFile());
            if (file.getParentFile() != null) {
                Files.createDirectories(file.getParentFile().toPath());
            }
            store.save(file);
            log.info("Saved {} vectors to {}", indexedIds.size(), file.getAbsolutePath());
        } catch (Exception e) {
            throw new IllegalStateException("Failed to save vector store: " + e.getMessage(), e);
        } finally {
            saveLock.unlock();
        }
    }

    /** 当前已入库向量数 */
    public int count() {
        return indexedIds.size();
    }

    /** 当前已入库的向量 id */
    public Set<String> ids() {
        return Set.copyOf(indexedIds);
    }

    /** 从快照文件恢复 id 集合（快照 JSON 的 key 就是向量 id） */
    private void loadIds() {
        File file = new File(props.getVectorFile());
        if (!file.exists() || file.length() == 0) {
            return;
        }
        try {
            Map<String, Object> content = objectMapper.readValue(file, new TypeReference<>() {
            });
            indexedIds.addAll(content.keySet());
            log.info("VectorStoreManager loaded {} vector ids from {}", indexedIds.size(), file.getAbsolutePath());
        } catch (Exception e) {
            log.warn("Failed to read vector id index from {}: {}", file.getAbsolutePath(), e.getMessage());
        }
    }
}