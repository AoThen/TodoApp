package com.todoapp.data.tailnet

import android.content.Context
import androidx.test.core.app.ApplicationProvider
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.mockwebserver.MockWebServer
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import java.io.IOException

/**
 * TailnetHttp 拦截器行为测试（代理选择器逻辑在 TailnetManagerTest 覆盖）：
 * - 未启用 Tailnet：请求原样直通（无令牌头）
 * - 已就绪：注入 origin 令牌头
 * - 启动失败（error）：fail-closed 抛错，绝不直连
 */
@RunWith(RobolectricTestRunner::class)
class TailnetHttpTest {

    private lateinit var context: Context
    private lateinit var fake: TailnetManagerTest.FakeTailnetBridge
    private lateinit var server: MockWebServer

    @Before
    fun setUp() {
        context = ApplicationProvider.getApplicationContext()
        fake = TailnetManagerTest.FakeTailnetBridge()
        TailnetManager.bridge = fake
        TailnetNetworkMonitor.INSTANCE.bridge = fake
        val s = TailnetSettings(context)
        s.isEnabled = false
        s.hostname = "http-test-node"
        s.authKey = "tskey-auth-http"
        s.controlUrl = ""
        s.acceptRoutes = true
        TailnetManager.init(context)
        drain()
        TailnetManager.setEnabled(context, false)
        drain()
        fake.callOrder.clear()
        server = MockWebServer()
        server.enqueue(
            okhttp3.mockwebserver.MockResponse().setBody("{\"success\":true}")
        )
        server.start()
    }

    @After
    fun tearDown() {
        drain()
        server.shutdown()
    }

    private fun drain() {
        TailnetManager.stopNode()
        Thread.sleep(150)
    }

    private fun clientWithInterceptor(): OkHttpClient =
        OkHttpClient.Builder()
            .addInterceptor(TailnetHttp.TailnetProxyInterceptor())
            .build()

    private fun get(url: String, client: OkHttpClient): String =
        client.newCall(Request.Builder().url(url).build()).execute().use {
            it.body?.string() ?: ""
        }

    @Test
    fun testPassThroughWhenTailnetDisabled() {
        assertFalse(TailnetManager.isEnabled())
        val body = get(server.url("/ok").toString(), clientWithInterceptor())
        assertEquals("{\"success\":true}", body)
        val recorded = server.takeRequest().getHeader(TailnetHttp.ORIGIN_TOKEN_HEADER)
        assertEquals("未启用时不应注入令牌头", null, recorded)
    }

    @Test
    fun testInjectsTokenWhenReady() {
        TailnetManager.setEnabled(context, true)
        val deadline = System.currentTimeMillis() + 10_000
        while (!TailnetManager.awaitReady(0) && System.currentTimeMillis() < deadline) {
            Thread.sleep(50)
        }
        assertTrue("代理应在超时内就绪", TailnetManager.awaitReady(0))

        // 直连场景（client 未挂 ProxySelector）验证拦截器注头
        get(server.url("/ok").toString(), clientWithInterceptor())
        val token = fake.lastToken
        assertFalse("代理令牌不应为空", token.isNullOrEmpty())
        assertEquals(token, server.takeRequest().getHeader(TailnetHttp.ORIGIN_TOKEN_HEADER))
    }

    @Test
    fun testFailsClosedWhenNodeError() {
        fake.startShouldThrow = RuntimeException("tsnetbridge[E_TIMEOUT]: wait ready timeout")
        TailnetManager.setEnabled(context, true)
        val deadline = System.currentTimeMillis() + 5_000
        while (TailnetManager.status.value.status != "error" &&
            System.currentTimeMillis() < deadline
        ) {
            Thread.sleep(50)
        }
        assertEquals("error", TailnetManager.status.value.status)

        val e = try {
            get(server.url("/ok").toString(), clientWithInterceptor())
            null
        } catch (ioe: IOException) {
            ioe
        }
        assertTrue("应 fail-closed 中止", e != null)
        assertTrue(e!!.message!!.contains("Tailnet 未就绪"))
    }

    /**
     * configure 始终注入 selector/interceptor：client 在禁用态构建后，
     * 后端动态启用 Tailnet 时无需 rebuild 即可经代理注入令牌（结构性保证）。
     */
    @Test
    fun testConfiguredClientPicksUpTailnetWhenEnabledLater() {
        assertFalse(TailnetManager.isEnabled())
        // 禁用态构建 client（selector/interceptor 已挂上，未启用时动态放行直连）
        val client = TailnetHttp.configure(OkHttpClient.Builder(), context).build()
        assertEquals("禁用时直连", "{\"success\":true}", get(server.url("/ok").toString(), client))

        // 动态启用 → 同一 client 流量应被导去本地代理，而不是直连 mock server
        TailnetManager.setEnabled(context, true)
        val deadline = System.currentTimeMillis() + 10_000
        while (!TailnetManager.awaitReady(0) && System.currentTimeMillis() < deadline) {
            Thread.sleep(50)
        }
        assertTrue("代理应在超时内就绪", TailnetManager.awaitReady(0))
        val token = fake.lastToken
        assertFalse("代理令牌不应为空", token.isNullOrEmpty())

        // fake 代理端口（43210）无真实服务：请求应失败且绝不落到 mock server（未直连）
        try {
            get(server.url("/ok").toString(), client)
        } catch (_: IOException) {
            // 预期：连接 fake 代理端口失败
        }
        assertEquals("启用后流量不得直连目标（应走代理）", 1, server.requestCount)
    }
}
