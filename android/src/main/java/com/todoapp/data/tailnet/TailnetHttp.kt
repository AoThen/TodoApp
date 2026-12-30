package com.todoapp.data.tailnet

import android.content.Context
import java.io.IOException
import java.net.InetSocketAddress
import java.net.SocketAddress
import java.net.Proxy
import java.net.ProxySelector
import java.net.URI
import okhttp3.Authenticator
import okhttp3.Credentials
import okhttp3.Interceptor
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.Response
import okhttp3.Route
import javax.net.ssl.SSLSocketFactory
import javax.net.ssl.X509TrustManager

/**
 * Tailnet 网络层接线：所有 OkHttpClient 统一挂“本地代理 + origin 令牌 + 就绪等待 +
 * fail-closed”。selector/interceptor 运行时按 isEnabled 动态判定：
 * 未启用时直连（行为与默认系统栈一致），启用后即时生效、无需重建网络栈。
 *
 * 连接路径：OkHttp → 本地 HTTP 代理（随机 loopback + 门禁令牌）→ tsnet 节点 →
 * 目标（tailnet 内网/共享子网）。代理未就绪时绝不回退直连（防绕过）。
 */
object TailnetHttp {

    /** Go 侧 origin 门禁令牌头（与 tsnetbridge httpproxy.go 的 proxyOriginTokenHeader 一致） */
    const val ORIGIN_TOKEN_HEADER = "X-Median-Tailnet-Internal"

    /** CONNECT 代理鉴权的用户名（Go 侧只校验冒号后的令牌） */
    internal const val PROXY_AUTH_USER = "tailnet"

    /** 就绪等待上限：WorkManager 冷启动后 tsnet 建立控制连接的典型耗时 */
    private const val AWAIT_READY_TIMEOUT_MS = 30_000L

    /**
     * 证书 pin 装配失败原因：非 null 表示读取或应用 pin 失败（https 请求将回退
     * 系统校验，自签服务器不可达）。设置页据此显示用户可见警告，避免误判为网络故障。
     */
    @Volatile
    var certPinFailure: String? = null
        internal set

    /** 装配入口注入点：单测替换以模拟装配失败（生产默认走 TailnetCertPin） */
    internal var sslFactoryProvider: (pins: Set<String>) -> Pair<SSLSocketFactory, X509TrustManager> =
        { keys -> TailnetCertPin.sslSocketFactory(keys) }

    /** 统一配置入口：证书 pin（失败经 [certPinFailure] 暴露给用户）+ Tailnet 动态代理（selector/interceptor 均始终注入，运行时按 isEnabled 动态判定） */
    fun configure(builder: OkHttpClient.Builder, context: Context): OkHttpClient.Builder {
        applyCertPins(builder, context)
        builder.proxySelector(TailnetProxySelector)
            .proxyAuthenticator(TailnetProxyAuthenticator())
            .addInterceptor(TailnetProxyInterceptor())
        return builder
    }

    /** 统一客户端工厂：自定义 builder 后挂 Tailnet 代理/证书 pin，避免各处重复装配 */
    fun buildClient(context: Context, customize: (OkHttpClient.Builder) -> Unit): OkHttpClient {
        val builder = OkHttpClient.Builder()
        customize(builder)
        return configure(builder, context).build()
    }

    /** 自签证书 pin：命中且 host 匹配时放行（含 IP/SAN 不匹配），其余 host 回退系统信任链；
     *  读取/应用失败写入 [certPinFailure]（不阻断网络栈，https 走系统校验） */
    private fun applyCertPins(builder: OkHttpClient.Builder, context: Context) {
        val pins = try {
            TailnetSettings(context).getCertPins()
        } catch (e: Exception) {
            certPinFailure = "证书 pin 读取失败: ${e.message}"
            emptyMap()
        } catch (e: LinkageError) {
            certPinFailure = "证书 pin 读取失败（原生库不可用）"
            emptyMap()
        }
        if (pins.isEmpty()) {
            certPinFailure = null
            return
        }
        try {
            val (factory, trustManager) = sslFactoryProvider(pins.values.toSet())
            builder.sslSocketFactory(factory, trustManager)
                .hostnameVerifier(TailnetCertPin.hostnameVerifier(pins))
            certPinFailure = null
        } catch (e: Exception) {
            // pin 应用失败不阻断网络栈：https 请求将走系统校验（自签地址失败可见）
            certPinFailure = "证书 pin 应用失败: ${e.message}"
            android.util.Log.e("TailnetHttp", "应用证书 pin 失败", e)
        } catch (e: LinkageError) {
            certPinFailure = "证书 pin 应用失败（原生库不可用）"
            android.util.Log.e("TailnetHttp", "应用证书 pin 失败（LinkageError）", e)
        }
    }

    /**
     * 动态代理选择：
     * - 未启用 Tailnet：空列表（OkHttp 语义 = 直连）
     * - 已就绪：本地 HTTP 代理
     * - 未就绪：指向必死端口的 fail-closed 代理（连接立即失败，绝不回退直连）
     */
    object TailnetProxySelector : ProxySelector() {
        override fun select(uri: URI): List<Proxy> {
            if (!TailnetManager.isEnabled()) return emptyList()
            val address = TailnetManager.proxyAddress()
                ?: return failClosed()
            return listOf(Proxy(Proxy.Type.HTTP, address))
        }

        override fun connectFailed(
            uri: URI,
            socketAddress: SocketAddress,
            exception: IOException
        ) {
            // 不降级直连：候选耗尽后 OkHttp 上报连接失败
        }

        private fun failClosed(): List<Proxy> =
            listOf(Proxy(Proxy.Type.HTTP, InetSocketAddress("127.0.0.1", 1)))
    }

    /**
     * 代理前置拦截器：就绪等待 + 注入门禁令牌头。
     * 拦截器在 OkHttp dispatcher 线程执行，阻塞等待可接受。
     */
    class TailnetProxyInterceptor : Interceptor {
        override fun intercept(chain: Interceptor.Chain): Response {
            if (!TailnetManager.isEnabled()) {
                return chain.proceed(chain.request())
            }
            if (!TailnetManager.awaitReady(AWAIT_READY_TIMEOUT_MS)) {
                throw IOException("Tailnet 未就绪，请求已中止（fail-closed）")
            }
            val token = TailnetManager.proxyToken
            val request = chain.request()
            // 明文 HTTP 经本地代理的 absolute-form 转发，需带 origin 令牌头；
            // HTTPS 走 CONNECT，令牌通过 Proxy-Authorization 完成鉴权，
            // 绝不能把令牌写进请求头（否则会随 TLS 泄露给上游网站）。
            if (token.isNotEmpty() && !request.isHttps) {
                return chain.proceed(
                    request.newBuilder().header(ORIGIN_TOKEN_HEADER, token).build()
                )
            }
            return chain.proceed(request)
        }
    }

    /**
     * CONNECT 代理鉴权：OkHttp 无法给 CONNECT 请求附加自定义头，收到本地代理的
     * 407 挑战后以 Basic 凭据（用户名固定，凭证部分填会话令牌）重试。
     */
    class TailnetProxyAuthenticator : Authenticator {
        override fun authenticate(route: Route?, response: Response): Request? {
            if (!TailnetManager.isEnabled()) return null
            val token = TailnetManager.proxyToken
            if (token.isEmpty()) return null
            // 已带凭据仍被拒（令牌不匹配）→ 停止重试
            if (response.request.header("Proxy-Authorization") != null) return null
            return response.request.newBuilder()
                .header("Proxy-Authorization", Credentials.basic(PROXY_AUTH_USER, token))
                .build()
        }
    }
}
