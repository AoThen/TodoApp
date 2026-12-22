package com.todoapp.data.tailnet

import android.content.Context
import java.io.IOException
import java.net.InetSocketAddress
import java.net.SocketAddress
import java.net.Proxy
import java.net.ProxySelector
import java.net.URI
import okhttp3.Interceptor
import okhttp3.OkHttpClient
import okhttp3.Response

/**
 * Tailnet 网络层接线：启用 Tailnet 时，所有 OkHttpClient 统一挂
 * “本地代理 + origin 令牌 + 就绪等待 + fail-closed”；未启用时 builder 原样返回，
 * 行为与默认系统栈完全一致。
 *
 * 连接路径：OkHttp → 本地 HTTP 代理（随机 loopback + 门禁令牌）→ tsnet 节点 →
 * 目标（tailnet 内网/共享子网）。代理未就绪时绝不回退直连（防绕过）。
 */
object TailnetHttp {

    /** Go 侧 origin 门禁令牌头（与 tsnetbridge httpproxy.go 的 proxyOriginTokenHeader 一致） */
    const val ORIGIN_TOKEN_HEADER = "X-Median-Tailnet-Internal"

    /** 就绪等待上限：WorkManager 冷启动后 tsnet 建立控制连接的典型耗时 */
    private const val AWAIT_READY_TIMEOUT_MS = 30_000L

    fun isTailnetActive(): Boolean = TailnetManager.isEnabled()

    /** 统一配置入口：证书 pin（如有）+ Tailnet 代理（如启用） */
    fun configure(builder: OkHttpClient.Builder, context: Context): OkHttpClient.Builder {
        applyCertPins(builder, context)
        if (isTailnetActive()) {
            builder.proxySelector(TailnetProxySelector)
                .addInterceptor(TailnetProxyInterceptor())
        }
        return builder
    }

    /** 自签证书 pin：命中且 host 匹配时放行（含 IP/SAN 不匹配），其余 host 回退系统信任链 */
    private fun applyCertPins(builder: OkHttpClient.Builder, context: Context) {
        val pins = try {
            TailnetSettings(context).getCertPins()
        } catch (e: Exception) {
            emptyMap()
        } catch (e: LinkageError) {
            emptyMap()
        }
        if (pins.isEmpty()) return
        try {
            val (factory, trustManager) = TailnetCertPin.sslSocketFactory(pins.values.toSet())
            builder.sslSocketFactory(factory, trustManager)
                .hostnameVerifier(TailnetCertPin.hostnameVerifier(pins))
        } catch (e: Exception) {
            // pin 应用失败不阻断网络栈：https 请求将走系统校验（自签地址失败可见）
            android.util.Log.e("TailnetHttp", "应用证书 pin 失败", e)
        } catch (e: LinkageError) {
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
            val request = if (token.isNotEmpty()) {
                chain.request().newBuilder().header(ORIGIN_TOKEN_HEADER, token).build()
            } else {
                chain.request()
            }
            return chain.proceed(request)
        }
    }
}
