package com.todoapp.data.tailnet

import com.todoapp.config.AppConfig
import org.json.JSONArray
import org.json.JSONObject

/**
 * 连接模式/子网解析纯函数组：与 TailnetManager 状态机解耦，
 * JVM 单测可直接验证匹配策略（子网 CIDR 覆盖 / Active peer / 兜底）。
 */

/**
 * 从 ConnectionInfo JSON 解析目标 peer 的连接模式。
 * 返回 Pair(mode, selfIp)：mode 为 ""(未知) / "direct" / "relay:<region>"。
 *
 * 匹配策略：
 * 1. 目标为 IP 字面量：优先取 PrimaryRoutes CIDR 覆盖该 IP 的 peer（子网路由器）
 * 2. 否则取 Active 的 peer（当前承担路由/流量职责的节点）
 * 3. 兜底取任一在线 peer
 */
internal fun resolveTargetModeJson(connectionInfoJson: String, targetHost: String): Pair<String, String> {
    val root = try {
        JSONObject(connectionInfoJson)
    } catch (e: Exception) {
        return Pair("", "")
    }
    val selfIps = root.optJSONArray("selfIPs")
    val selfIp = if (selfIps != null && selfIps.length() > 0) selfIps.getString(0) else ""

    val peers = root.optJSONArray("peers") ?: return Pair("", selfIp)
    val all = ArrayList<JSONObject>(peers.length())
    for (i in 0 until peers.length()) {
        all.add(peers.getJSONObject(i))
    }
    if (all.isEmpty()) return Pair("", selfIp)

    val targetIp = targetHost.ifEmpty { null }?.let {
        try {
            java.net.InetAddress.getByName(it).hostAddress ?: null
        } catch (e: Exception) {
            null
        }
    }
    val matched: JSONObject? = when {
        targetIp != null -> all.firstOrNull { containsCidr(it, targetIp) }
        else -> all.firstOrNull { it.optBoolean("active", false) }
            ?: all.first()
    }
    val peer = matched ?: return Pair("", selfIp)
    val direct = peer.optString("direct", "")
    return if (direct.isNotEmpty()) {
        Pair("direct", selfIp)
    } else {
        val relay = peer.optString("relay", "")
        Pair(if (relay.isNotEmpty()) "relay:$relay" else "relay", selfIp)
    }
}

internal fun containsCidr(peer: JSONObject, targetIp: String): Boolean {
    val routes = peer.optJSONArray("routes") ?: return false
    for (i in 0 until routes.length()) {
        val cidr = routes.optString(i, "")
        if (cidr.isEmpty()) continue
        if (ipInCidr(targetIp, cidr)) return true
    }
    return false
}

internal fun ipInCidr(ip: String, cidr: String): Boolean {
    val parts = cidr.split("/")
    if (parts.size != 2) return false
    val prefixLen = parts[1].toIntOrNull() ?: return false
    if (prefixLen !in 0..32) return false
    val ipNum = ipToLong(ip) ?: return false
    val cidrNum = ipToLong(parts[0]) ?: return false
    return if (prefixLen == 0) true else (ipNum shr (32 - prefixLen)) == (cidrNum shr (32 - prefixLen))
}

internal fun ipToLong(ip: String): Long? {
    return try {
        val parts = ip.split(".")
        if (parts.size != 4) return null
        var result = 0L
        for (p in parts) {
            val v = p.toLongOrNull() ?: return null
            if (v !in 0..255) return null
            result = (result shl 8) or v
        }
        result
    } catch (e: Exception) {
        null
    }
}

/** 解析 JSON 字符串数组；解析失败返回空列表 */
internal fun parseStringArray(json: String): List<String> {
    return try {
        val arr = JSONArray(json)
        (0 until arr.length()).map { arr.getString(it) }
    } catch (e: Exception) {
        emptyList()
    }
}

/** 当前服务器地址的 host（AppConfig baseUrl）；解析失败返回空串 */
internal fun serverUrlHost(): String {
    return try {
        val baseUrl = AppConfig.getBaseUrl()
        val host = java.net.URI(baseUrl).host
        host ?: ""
    } catch (e: Exception) {
        ""
    }
}
