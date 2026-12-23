package com.todoapp.data.tailnet

import okhttp3.Credentials
import java.io.IOException
import java.security.MessageDigest
import java.security.SecureRandom
import java.security.cert.X509Certificate
import javax.net.ssl.HostnameVerifier
import javax.net.ssl.SSLContext
import javax.net.ssl.SSLSocketFactory
import javax.net.ssl.TrustManagerFactory
import javax.net.ssl.X509TrustManager

/**
 * 自签名服务器证书信任（TOFU pin）：
 * - [probeFingerprint] 一次性探测目标证书 SHA-256 指纹（信任所有 + 不校验 hostname，
 *   仅取证书用于用户确认，不发送业务数据）
 * - 确认后 [sslSocketFactory] 产出“命中 pin 放行（含 IP/SAN 不匹配）、其余回退系统信任”的
 *   组合 TrustManager 与 HostnameVerifier，应用到 4 个 OkHttpClient
 */
object TailnetCertPin {

    /** 探测 host:port 的服务证书 SHA-256 指纹（hex 大写）；失败返回 null */
    fun probeFingerprint(host: String, port: Int, timeoutMs: Int = 10_000): String? {
        return try {
            val trusting = object : X509TrustManager {
                override fun checkClientTrusted(chain: Array<X509Certificate>, authType: String) {}
                override fun checkServerTrusted(chain: Array<X509Certificate>, authType: String) {}
                override fun getAcceptedIssuers(): Array<X509Certificate> = emptyArray()
            }
            val ctx = SSLContext.getInstance("TLS")
            ctx.init(null, arrayOf(trusting), SecureRandom())
            val raw = openProbeSocket(host, port, timeoutMs)
            val ssl = ctx.socketFactory.createSocket(raw, host, port, true)
                    as javax.net.ssl.SSLSocket
            try {
                ssl.soTimeout = timeoutMs
                ssl.startHandshake()
                val leaf = ssl.session.peerCertificates.firstOrNull() as? X509Certificate
                    ?: return null
                sha256Hex(leaf.encoded)
            } finally {
                try {
                    ssl.close()
                } finally {
                    raw.close()
                }
            }
        } catch (e: Exception) {
            null
        }
    }

    /**
     * Tailnet 启用时经本地代理 CONNECT 探测（共享子网目标无法从系统网络直连）；
     * 令牌通过 Basic 代理凭据传递，绝不写入会抵达上游的普通请求头。未启用时直连。
     */
    private fun openProbeSocket(host: String, port: Int, timeoutMs: Int): java.net.Socket {
        if (!TailnetManager.isEnabled()) {
            val direct = java.net.Socket()
            direct.connect(java.net.InetSocketAddress(host, port), timeoutMs)
            direct.soTimeout = timeoutMs
            return direct
        }
        val proxy = TailnetManager.proxyAddress()
                ?: throw IOException("Tailnet 代理未就绪，证书探测已中止")
        val socket = java.net.Socket()
        try {
            socket.connect(proxy, timeoutMs)
            socket.soTimeout = timeoutMs
            val authority = if (host.contains(":")) "[$host]:$port" else "$host:$port"
            val token = TailnetManager.proxyToken
            val authHeader = if (token.isEmpty()) "" else
                "Proxy-Authorization: ${Credentials.basic(TailnetHttp.PROXY_AUTH_USER, token)}\r\n"
            val request = "CONNECT $authority HTTP/1.1\r\nHost: $authority\r\n$authHeader\r\n"
            socket.getOutputStream().write(request.toByteArray(Charsets.US_ASCII))
            socket.getOutputStream().flush()
            val input = socket.getInputStream()
            val statusLine = readAsciiLine(input)
            val code = statusLine.split(" ").getOrNull(1)?.toIntOrNull()
                    ?: throw IOException("代理返回无效响应: $statusLine")
            while (readAsciiLine(input).isNotEmpty()) {
                // 跳过 CONNECT 响应的头部；逐字节读取，避免提前吞掉隧道数据
            }
            if (code != 200) {
                throw IOException("代理 CONNECT 失败: $statusLine")
            }
            return socket
        } catch (e: Exception) {
            socket.close()
            throw e
        }
    }

    private fun readAsciiLine(input: java.io.InputStream): String {
        val out = StringBuilder()
        while (true) {
            val value = input.read()
            if (value < 0) throw IOException("代理响应意外结束")
            val char = value.toChar()
            if (char == '\n') break
            if (char != '\r') out.append(char)
        }
        return out.toString()
    }

    fun sha256Hex(bytes: ByteArray): String {
        val digest = MessageDigest.getInstance("SHA-256").digest(bytes)
        return digest.joinToString("") { "%02X".format(it) }
    }

    fun certFingerprintHex(cert: X509Certificate): String = sha256Hex(cert.encoded)

    /** 系统默认 TrustManager（pin 未命中时的回退校验） */
    fun systemTrustManager(): X509TrustManager {
        val tmf = TrustManagerFactory.getInstance(TrustManagerFactory.getDefaultAlgorithm())
        tmf.init(null as java.security.KeyStore?)
        return tmf.trustManagers.firstOrNull { it is X509TrustManager }
            as? X509TrustManager
            ?: throw IllegalStateException("系统 X509TrustManager 不可用")
    }

    /** pin 命中（叶子证书指纹）放行；否则委托系统信任链 */
    class PinnedTrustManager(
        private val pins: Set<String>,
        private val fallback: X509TrustManager
    ) : X509TrustManager {
        override fun checkServerTrusted(chain: Array<X509Certificate>, authType: String) {
            val leaf = chain.firstOrNull()
            if (leaf != null && certFingerprintHex(leaf) in pins) return
            fallback.checkServerTrusted(chain, authType)
        }

        override fun checkClientTrusted(chain: Array<X509Certificate>, authType: String) {
            fallback.checkClientTrusted(chain, authType)
        }

        override fun getAcceptedIssuers(): Array<X509Certificate> = fallback.acceptedIssuers
    }

    /**
     * pin 命中且目标 host 与 pin 键（"host:port" 的 host 部分）一致才放行
     * （自签证书 SAN 常不含 IP）；否则回退系统校验。按 host 隔离可防止
     * 为 A 信任的指纹被复用到 B（B 出示 A 证书时 TLS 通过但 host 校验失败）。
     */
    fun hostnameVerifier(pins: Map<String, String>): HostnameVerifier {
        val default = javax.net.ssl.HttpsURLConnection.getDefaultHostnameVerifier()
        return HostnameVerifier { host, session ->
            val leaf = try {
                session.peerCertificates.firstOrNull() as? X509Certificate
            } catch (e: Exception) {
                null
            }
            val fp = leaf?.let { certFingerprintHex(it) }
            if (fp != null) {
                val hostPins = pins.entries
                    .filter { pinKeyHost(it.key).equals(host, ignoreCase = true) }
                    .map { it.value }
                if (fp in hostPins) return@HostnameVerifier true
            }
            default.verify(host, session)
        }
    }

    /** pin 键 "host:port"（IPv6 可能是 "::1:443" 或 "[::1]:443"）取 host 部分 */
    private fun pinKeyHost(key: String): String =
        if (key.startsWith("[")) key.substringAfter("[").substringBefore("]")
        else key.substringBeforeLast(':')

    /** 产出应用到 OkHttpClient 的 (socketFactory, trustManager) */
    fun sslSocketFactory(pins: Set<String>): Pair<SSLSocketFactory, X509TrustManager> {
        val tm = PinnedTrustManager(pins, systemTrustManager())
        val ctx = SSLContext.getInstance("TLS")
        ctx.init(null, arrayOf(tm), SecureRandom())
        return ctx.socketFactory to tm
    }
}
