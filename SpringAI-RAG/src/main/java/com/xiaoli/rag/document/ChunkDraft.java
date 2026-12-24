package com.xiaoli.rag.document;

/**
 *
 * @param chunkIndex 该块在文档中的序号（从 0 开始）
 * @param content    块正文
 */
public record ChunkDraft(int chunkIndex, String content) {
}