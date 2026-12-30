package com.todoapp.data.tailnet

import android.content.Context
import androidx.test.core.app.ApplicationProvider
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.mockwebserver.MockWebServer
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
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
        TailnetHttp.certPinFailure = null
        TailnetHttp.sslFactoryProvider = { keys -> TailnetCertPin.sslSocketFactory(keys) }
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
     * 后端动态启用 Tailnet 时无需 rebuild 即可路由到代理（结构性保证）。
     * 注：不通过“请求死代理端口”验证——OkHttp RouteSelector 会在代理失败后
     * 自动追加 NO_PROXY 兜底直连，行为断言不可靠，故直接断言路由决策。
     */
    @Test
    fun testConfiguredClientPicksUpTailnetWhenEnabledLater() {
        assertFalse(TailnetManager.isEnabled())
        val client = TailnetHttp.configure(OkHttpClient.Builder(), context).build()
        val uri = server.url("/ok").toUri()
        // 禁用态：selector 返回空列表（OkHttp 语义 = 直连），请求成功
        assertTrue("禁用时 selector 应返回空列表（直连）", TailnetHttp.TailnetProxySelector.select(uri).isEmpty())
        assertEquals("禁用时直连", "{\"success\":true}", get(server.url("/ok").toString(), client))

        // 动态启用 → 同一 client 即时生效：selector 返回 HTTP 代理路由
        TailnetManager.setEnabled(context, true)
        val deadline = System.currentTimeMillis() + 10_000
        while (!TailnetManager.awaitReady(0) && System.currentTimeMillis() < deadline) {
            Thread.sleep(50)
        }
        assertTrue("代理应在超时内就绪", TailnetManager.awaitReady(0))
        val routes = TailnetHttp.TailnetProxySelector.select(uri)
        assertEquals("启用后 selector 应返回代理路由", 1, routes.size)
        assertEquals("路由应为 HTTP 代理", java.net.Proxy.Type.HTTP, routes[0].type())
        assertFalse("代理令牌不应为空", fake.lastToken.isNullOrEmpty())
    }

    /** 证书 pin 装配失败必须写入 certPinFailure（设置页用户可见警告），不得静默降级 */
    @Test
    fun testCertPinApplyFailureSurfaced() {
        val settings = TailnetSettings(context)
        assertTrue(settings.setCertPin("127.0.0.1:443", "AA".repeat(32)))
        TailnetHttp.sslFactoryProvider = { throw RuntimeException("模拟装配失败") }
        TailnetHttp.buildClient(context) {}
        assertNotNull("装配失败必须可观察", TailnetHttp.certPinFailure)
        assertTrue(TailnetHttp.certPinFailure!!.contains("模拟装配失败"))
    }

    /** pin 装配成功（默认 provider）清除历史失败标记 */
    @Test
    fun testCertPinSuccessClearsFailure() {
        val settings = TailnetSettings(context)
        assertTrue(settings.setCertPin("127.0.0.1:443", "BB".repeat(32)))
        TailnetHttp.certPinFailure = "历史失败"
        TailnetHttp.buildClient(context) {}
        assertNull(TailnetHttp.certPinFailure)
    }

    /** 无 pin 配置属正常路径：清除历史失败标记 */
    @Test
    fun testNoCertPinsClearsFailure() {
        val settings = TailnetSettings(context)
        for (key in settings.getCertPins().keys) {
            settings.removeCertPin(key)
        }
        TailnetHttp.certPinFailure = "历史失败"
        TailnetHttp.buildClient(context) {}
        assertNull(TailnetHttp.certPinFailure)
    }
}
