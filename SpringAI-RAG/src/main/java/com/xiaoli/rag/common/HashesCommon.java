package com.xiaoli.rag.common;

import java.nio.charset.StandardCharsets;
import java.security.MessageDigest;
import java.security.NoSuchAlgorithmException;
import java.util.HexFormat;

/**
 * 确定性哈希工具。
 * 用途：为向量生成稳定的 id（同样的输入永远得到同样的 id），
 * 以及为入库内容生成 contentHash（用于判断内容是否变化）。
 */
public final class HashesCommon {

    private HashesCommon() {
    }

    /** 对文本做 SHA-256，返回小写十六进制字符串（64 位） */
    public static String sha256Hex(String text) {
        return sha256Hex(text.getBytes(StandardCharsets.UTF_8));
    }

    /** 对字节数组做 SHA-256 */
    public static String sha256Hex(byte[] bytes) {
        return hex("SHA-256", bytes);
    }

    /** 对文本做 MD5，返回小写十六进制字符串（32 位） */
    public static String md5Hex(String text) {
        return hex("MD5", text.getBytes(StandardCharsets.UTF_8));
    }

    private static String hex(String algorithm, byte[] bytes) {
        try {
            return HexFormat.of().formatHex(MessageDigest.getInstance(algorithm).digest(bytes));
        } catch (NoSuchAlgorithmException e) {
            throw new IllegalStateException("Digest algorithm not available: " + algorithm, e);
        }
    }
}