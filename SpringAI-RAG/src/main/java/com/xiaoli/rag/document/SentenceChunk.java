package com.xiaoli.rag.document;

import org.springframework.stereotype.Component;

import java.util.ArrayList;
import java.util.List;

/**
 * 中文友好的分块器。
 *
 * <p>算法：滑动窗口 + 重叠。
 * 断句 -> 逐句累加到 target -> 切出一块 -> 回退 overlap 句作为下一块起点。
 * 每块最后再过一遍 guardLength，保证不超过硬上限。
 */
@Component
public class SentenceChunk{

    /**
     * 把文本切成块。
     *
     * @param text             原文
     * @param chunkSize        每块目标字数
     * @param overlapSentences 块之间重叠的句子数
     * @param maxChunkChars    单块硬上限（防止超长句导致爆块）
     * @return 分块列表
     */
    public List<ChunkDraft> split(String text, int chunkSize, int overlapSentences, int maxChunkChars) {
        // target 兜底：至少 100 字，且不超过硬上限
        int target = Math.max(100, Math.min(chunkSize, maxChunkChars));
        // overlap 兜底：0 ~ 10 句
        int overlap = Math.max(0, Math.min(overlapSentences, 10));

        List<ChunkDraft> result = new ArrayList<>();
        List<String> sentences = splitSentences(text, maxChunkChars);

        int chunkIndex = 0;
        int start = 0;
        while (start < sentences.size()) {
            // ① 从 start 开始累加句子，直到达到 target
            StringBuilder sb = new StringBuilder();
            int end = start;
            while (end < sentences.size() && sb.length() < target) {
                sb.append(sentences.get(end));
                end++;
            }

            // ② 切出一个块（可能因为超长被进一步拆成几块）
            String content = sb.toString().trim();
            if (!content.isEmpty()) {
                for (String piece : guardLength(content, maxChunkChars)) {
                    result.add(new ChunkDraft(chunkIndex++, piece));
                }
            }

            // ③ 走完了就结束
            if (end >= sentences.size()) {
                break;
            }

            // ④ 回退 overlap 句，作为下一块的起点
            //    Math.max(..., start + 1) 保证至少前进一句，否则死循环
            int next = Math.max(end - overlap, start + 1);
            if (next <= start) {
                break;
            }
            start = next;
        }
        return result;
    }

    /**
     * 按中文标点断句。
     *
     * <p>正则 {@code (?<=[。！？；!?;\n])} 是「零宽后向断言」：
     * 在这些标点「后面」切分，但标点本身保留在前一句。
     *
     * <p>例："第一句。第二句！第三句？" -> ["第一句。", "第二句！", "第三句？"]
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
            // 单句本身超长（长表格 / 长代码），先硬切
            for (String piece : guardLength(trimmed, maxChars)) {
                if (!piece.isBlank()) {
                    result.add(piece);
                }
            }
        }
        return result;
    }

    /**
     * 硬切超长内容，防止单块超过上限。
     *
     * <p>如果有一段是没有标点的长文本（比如 3000 字符的代码块），
     * 它会被当成一个「句子」，不切的话整个塞进一个块里 -> 爆块。
     */
    private List<String> guardLength(String text, int maxChars) {
        List<String> pieces = new ArrayList<>();
        if (text == null) {
            return pieces;
        }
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