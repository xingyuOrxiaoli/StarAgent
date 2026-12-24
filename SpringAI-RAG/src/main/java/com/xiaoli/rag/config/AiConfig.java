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

@Configuration
public class AiConfig {

    private static final Logger log = LoggerFactory.getLogger(AiConfig.class);

    /**
     * ChatClient：调用大模型的主要入口。
     * 用法：chatClient.prompt().system(...).user(...).call().content()
     * 手动创建最稳，不依赖版本相关的自动装配行为。
     */
    @Bean
    public ChatClient chatClient(ChatModel chatModel) {
        return ChatClient.builder(chatModel).build();
    }

    /**
     * 向量库：内存版 + JSON 快照。
     * SimpleVectorStore 是纯内存实现，重启就丢，
     * 所以启动时若快照文件存在就 load 回来。
     */
    @Bean
    public SimpleVectorStore simpleVectorStore(EmbeddingModel embeddingModel, RagProperties props) {
        SimpleVectorStore store = SimpleVectorStore.builder(embeddingModel).build();
        File file = new File(props.getVectorFile());
        // 两个判断都要写：防首次启动 NPE / 防空文件解析异常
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
     * Mock 对话模型。
     * application.yml 里 spring.ai.model.chat=none 关闭了自动装配，
     * 这里手动补一个，保证 ChatClient 有依赖可注入。
     * 到了第 06 篇接真实模型时，会改成 @Profile("mock") + 自动装配，
     * 避免两个 ChatModel bean 冲突。
     */
    @Bean
    public ChatModel mockChatModel() {
        return new MockChatModel("mock-chat");
    }
}