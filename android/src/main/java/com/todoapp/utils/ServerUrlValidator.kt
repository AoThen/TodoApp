package com.todoapp.utils

import android.net.Uri

/**
 * 服务器地址统一校验：配对二维码/手动输入与设置页修改共用同一套规则。
 * http/https 均放行（Tailnet 场景下局域网自托管服务器可用 http 或自签 https）；
 * 明文传输风险由应用层 E2E 加密与 tailnet 通道加密兜底，不限制 host 类型。
 *
 * 公网明文警示：手动输入场景对"公网 http"弹强警告（不阻断）；
 * 二维码配对路径沿用 isValidServerUrl 放行（二维码由管理员生成，阻断会破坏配对流程）。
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

    /**
     * http 且 host 不在受信网段（私网/CGNAT/Tailscale ULA/回环/链路本地，或网段无法判定的主机名）
     * → 公网明文风险，UI 层应先向用户确认再继续。https 与受信网段 http 均不触发。
     */
    fun requiresPlainHttpWarning(url: String): Boolean {
        val trimmed = url.trim()
        if (trimmed.isEmpty()) return false
        val uri = Uri.parse(trimmed)
        if (uri.scheme?.lowercase() != "http") return false
        val host = uri.host
        if (host.isNullOrBlank()) return true
        return !isTrustedHost(host)
    }

    /**
     * 本地/私网地址启发式（仅用于「公网明文 http 警告」）：
     * RFC1918 私网、CGNAT 100.64.0.0/10、Tailscale ULA fd7a:115c:a1e0::/48、
     * 回环、链路本地。主机名无法同步解析网段，一律按需确认处理。
     * 注意：这与 tailnet 代理目标门禁不是同一规则——后者仅放行 Tailscale
     * 地址与管理批准的共享子网网段，不无条件放行全部 RFC1918 地址。
     */
    private fun isTrustedHost(host: String): Boolean {
        val h = host.removeSurrounding("[", "]").lowercase()
        if (h == "localhost" || h == "::1" || h.startsWith("127.")) return true
        if (h.contains(':')) {
            // IPv6 字面量：按首个 hextet 判定 ULA(fc00::/7，含 Tailscale fd7a:115c:a1e0::/48)/链路本地(fe80::/10)
            val firstHextet = h.substringBefore(':').toIntOrNull(16) ?: return false
            return firstHextet in 0xfc00..0xfdff || firstHextet in 0xfe80..0xfebf
        }
        val octets = h.split(".")
        if (octets.size == 4) {
            val o = octets.mapNotNull { it.toIntOrNull() }
            if (o.size == 4) {
                val a = o[0]
                val b = o[1]
                return when {
                    a == 10 -> true
                    a == 172 && b in 16..31 -> true
                    a == 192 && b == 168 -> true
                    a == 100 && b in 64..127 -> true
                    a == 169 && b == 254 -> true
                    else -> false
                }
            }
        }
        return false
    }

    /** 规范化为以 /api/v1/ 结尾的基址，与 AppConfig/RetrofitClient 的持久化规则一致，用于切换前后比较 */
    fun normalizeBaseUrl(url: String): String {
        val trimmed = url.trim()
        val withSlash = if (trimmed.endsWith("/")) trimmed else "$trimmed/"
        return if (withSlash.endsWith("/api/v1/")) withSlash else "${withSlash}api/v1/"
    }
}
