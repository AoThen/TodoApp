package com.todoapp.utils

import android.net.Uri

/**
 * 服务器地址统一校验：配对二维码/手动输入与设置页修改共用同一套规则。
 * http/https 均放行（Tailnet 场景下局域网自托管服务器可用 http 或自签 https）；
 * 明文传输风险由应用层 E2E 加密与 tailnet 通道加密兜底，不限制 host 类型。
 */
object ServerUrlValidator {

    fun isValidServerUrl(url: String): Boolean {
        val trimmed = url.trim()
        if (trimmed.isEmpty()) return false

        val uri = Uri.parse(trimmed)
        val scheme = uri.scheme?.lowercase()
        if (scheme != "https" && scheme != "http") return false

        return !uri.host.isNullOrBlank()
    }

    /** 规范化为以 /api/v1/ 结尾的基址，与 AppConfig/RetrofitClient 的持久化规则一致，用于切换前后比较 */
    fun normalizeBaseUrl(url: String): String {
        val trimmed = url.trim()
        val withSlash = if (trimmed.endsWith("/")) trimmed else "$trimmed/"
        return if (withSlash.endsWith("/api/v1/")) withSlash else "${withSlash}api/v1/"
    }
}
