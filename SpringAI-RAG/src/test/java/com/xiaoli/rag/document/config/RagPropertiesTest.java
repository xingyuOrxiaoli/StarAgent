package com.xiaoli.rag.document.config;

import com.xiaoli.rag.config.RagProperties;
import org.junit.jupiter.api.Test;
import org.springframework.beans.factory.annotation.Autowired;
import org.springframework.boot.test.context.SpringBootTest;

import static org.junit.jupiter.api.Assertions.assertEquals;


@SpringBootTest(properties = {
        "spring.ai.model.embedding=none",
        "spring.ai.model.chat=none"
})
public class RagPropertiesTest {

    @Autowired
    private RagProperties ragProperties;

    @Test
    public void testRagProperties() {
        assertEquals(5, ragProperties.getTopK(), "rag.top-k 未绑定");
        assertEquals(0.30, ragProperties.getScoreThreshold(), 1e-9, "rag.score-threshold 未绑定");
        assertEquals(400, ragProperties.getChunkSize(), "rag.chunk-size 未绑定");
        assertEquals(2, ragProperties.getChunkOverlap(), "rag.chunk-overlap 未绑定");
        assertEquals(500, ragProperties.getMaxChunkChars(), "rag.max-chunk-chars 未绑定");
        assertEquals("./data/simple-vectors.json", ragProperties.getVectorFile(), "rag.vector-file 未绑定");
    }
}
