package com.todoapp.data.tailnet

import android.content.Context
import androidx.test.core.app.ApplicationProvider
import org.json.JSONArray
import org.json.JSONObject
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
import java.net.Proxy
import java.net.URI

/**
 * TailnetManager 状态机测试：注入 FakeTailnetBridge，不触碰原生库。
 */
@RunWith(RobolectricTestRunner::class)
class TailnetManagerTest {

    class FakeTailnetBridge : TailnetBridge {
        val callOrder = java.util.Collections.synchronizedList(mutableListOf<String>())
        var statusValue = "idle"
        var proxyPortOnStart: Long = 43210
        var startShouldThrow: Exception? = null
        var startDelayMs = 0L
        var loginUrlValue = ""
        var lastWatcherMs: Long? = null
        var lastToken: String? = null
        var lastRoutes = "[]"
        var lastConnInfo = "{}"
        var queryDnsResult = """{"ips":[],"resolvers":[]}"""
        var queryDnsShouldThrow: Exception? = null
        var onStatus: ((String) -> Unit)? = null

        override fun setCallbacks(onStatus: (String) -> Unit, onLog: (String) -> Unit) {
            this.onStatus = onStatus
            callOrder += "setCallbacks"
        }

        override fun configure(dataDir: String, hostname: String, authKey: String, controlUrl: String) {
            callOrder += "configure:$hostname:$authKey:$controlUrl"
        }

        override fun start() {
            if (startDelayMs > 0) Thread.sleep(startDelayMs)
            startShouldThrow?.let { throw it }
            statusValue = "running"
            onStatus?.invoke("running")
            callOrder += "start"
        }

        override fun stop() {
            statusValue = "closed"
            callOrder += "stop"
        }

        override fun status(): String = statusValue

        override fun setAcceptRoutes(enabled: Boolean) {
            callOrder += "setAcceptRoutes:$enabled"
        }

        override fun setWatcherInterval(ms: Long) {
            lastWatcherMs = ms
            callOrder += "setWatcherInterval:$ms"
        }

        override fun setProxyOriginToken(token: String) {
            lastToken = token
            callOrder += "setProxyOriginToken"
        }

        override fun startHttpProxyOn(host: String, port: Long): Long {
            callOrder += "startHttpProxyOn:$host"
            return proxyPortOnStart
        }

        override fun stopHttpProxy() {
            callOrder += "stopHttpProxy"
        }

        override fun isHttpProxyRunning(): Boolean =
            callOrder.any { it.startsWith("startHttpProxyOn") }

        override fun listRoutes(): String {
            callOrder += "listRoutes"
            return lastRoutes
        }

        override fun queryDns(name: String, queryType: String): String {
            queryDnsShouldThrow?.let { throw it }
            callOrder += "queryDns:$name:$queryType"
            return queryDnsResult
        }

        override fun connectionInfo(): String {
            callOrder += "connectionInfo"
            return lastConnInfo
        }

        override fun getLoginUrl(): String = loginUrlValue

        override fun dataPlaneLastError(): String = ""

        override fun setAndroidNetworkInterfaces(payload: String, defaultIfName: String) {
            callOrder += "networkInterfaces"
        }
    }

    private lateinit var context: Context
    private lateinit var fake: FakeTailnetBridge

    @Before
    fun setUp() {
        context = ApplicationProvider.getApplicationContext()
        fake = FakeTailnetBridge()
        TailnetManager.bridge = fake
        TailnetNetworkMonitor.INSTANCE.bridge = fake
        resetSettings()
        TailnetManager.init(context)
        drainManager()
        TailnetManager.setEnabled(context, false)
        drainManager()
        fake.callOrder.clear()
    }

    @After
    fun tearDown() {
        drainManager()
    }

    private fun resetSettings() {
        val s = TailnetSettings(context)
        s.isEnabled = false
        s.hostname = "test-node"
        s.authKey = "tskey-auth-test"
        s.controlUrl = ""
        s.acceptRoutes = true
    }

    /** 等待 worker 线程排空，避免异步残留影响下一个用例 */
    private fun drainManager() {
        TailnetManager.stopNode()
        Thread.sleep(200)
    }

    private fun waitForReady(timeoutMs: Long): Boolean {
        val deadline = System.currentTimeMillis() + timeoutMs
        while (System.currentTimeMillis() < deadline) {
            if (TailnetManager.awaitReady(0)) return true
            Thread.sleep(50)
        }
        return false
    }

    @Test
    fun testEnableStartsNodeAndProxy() {
        TailnetManager.setEnabled(context, true)
        assertTrue("未能在超时内就绪", waitForReady(10_000))

        val calls = fake.callOrder
        assertTrue(calls.contains("configure:test-node:tskey-auth-test:"))
        assertTrue(calls.contains("setAcceptRoutes:true"))
        assertTrue("token 必须先于 start 设置", calls.indexOf("setProxyOriginToken") < calls.indexOf("start"))
        val proxyCall = calls.first { it.startsWith("startHttpProxyOn:") }
        assertTrue("代理应绑定随机 loopback host", proxyCall.startsWith("startHttpProxyOn:127."))
        assertNotNull(fake.lastToken)

        // 代理地址对外可见，供 OkHttp ProxySelector 使用
        val addr = TailnetManager.proxyAddress()
        assertEquals(fake.proxyPortOnStart.toInt(), addr!!.port)
    }

    @Test
    fun testDisabledAwaitReadyFalseAndDirect() {
        assertFalse(TailnetManager.isEnabled())
        assertFalse(TailnetManager.awaitReady(200))
        val proxies = TailnetHttp.TailnetProxySelector.select(URI("https://192.168.1.50:8443/"))
        assertTrue("未启用应直连（空列表）", proxies.isEmpty())
    }

    @Test
    fun testFailClosedWhenStartFails() {
        fake.startShouldThrow = RuntimeException("tsnetbridge[E_TIMEOUT]: wait ready timeout")
        TailnetManager.setEnabled(context, true)
        // 等待启动流程走完（error 状态）
        val deadline = System.currentTimeMillis() + 5_000
        while (TailnetManager.status.value.status != "error" && System.currentTimeMillis() < deadline) {
            Thread.sleep(50)
        }
        assertEquals("error", TailnetManager.status.value.status)
        assertFalse(TailnetManager.awaitReady(200))

        // 代理未就绪时选择器必须 fail-closed（单候选 HTTP 代理，而非空列表=直连）
        val proxies = TailnetHttp.TailnetProxySelector.select(URI("https://192.168.1.50:8443/"))
        assertEquals(1, proxies.size)
        assertEquals(Proxy.Type.HTTP, proxies[0].type())
        // 未就绪时代理地址尚未发布（selector 返回必死端口候选，绝不直连）
        assertNull(TailnetManager.proxyAddress())
    }

    @Test
    fun testForegroundBackgroundWatcherInterval() {
        TailnetManager.setEnabled(context, true)
        waitForReady(10_000)
        TailnetManager.onBackground()
        assertEquals(60_000L, fake.lastWatcherMs ?: -1L)
        TailnetManager.onForeground()
        assertEquals(5_000L, fake.lastWatcherMs ?: -1L)
    }

    @Test
    fun testSaveConfigRestartsNode() {
        TailnetManager.setEnabled(context, true)
        waitForReady(10_000)
        val startsBefore = fake.callOrder.count { it == "start" }
        TailnetManager.saveConfig(context, "new-node", "tskey-2", "https://headscale.local:8443", true)
        val deadline = System.currentTimeMillis() + 10_000
        while (fake.callOrder.count { it == "start" } <= startsBefore &&
            System.currentTimeMillis() < deadline
        ) {
            Thread.sleep(50)
        }
        assertTrue(fake.callOrder.contains("configure:new-node:tskey-2:https://headscale.local:8443"))
    }

    @Test
    fun testSaveConfigRoutesOnlyHotUpdate() {
        TailnetManager.setEnabled(context, true)
        assertTrue(waitForReady(10_000))
        val startsBefore = fake.callOrder.count { it == "start" }
        TailnetManager.saveConfig(context, "test-node", "tskey-auth-test", "", false)
        assertTrue("应热更新路由开关", fake.callOrder.contains("setAcceptRoutes:false"))
        // 稳定窗口：若回归把热更新路径改回 start()（worker 异步入队），此处可捕获
        val deadline = System.currentTimeMillis() + 500
        while (System.currentTimeMillis() < deadline) {
            Thread.sleep(50)
        }
        assertEquals("仅路由变更不应重启节点", startsBefore, fake.callOrder.count { it == "start" })
    }

    @Test
    fun testSaveConfigNoChangeSkipsRestart() {
        TailnetManager.setEnabled(context, true)
        assertTrue(waitForReady(10_000))
        val startsBefore = fake.callOrder.count { it == "start" }
        TailnetManager.saveConfig(context, "test-node", "tskey-auth-test", "", true)
        // 稳定窗口：同上，捕获回归 start()
        val deadline = System.currentTimeMillis() + 500
        while (System.currentTimeMillis() < deadline) {
            Thread.sleep(50)
        }
        assertEquals("无变更不应重启节点", startsBefore, fake.callOrder.count { it == "start" })
    }

    @Test
    fun testDescribeBridgeErrorMapping() {
        assertEquals(
            "操作超时（等待节点就绪）",
            describeBridgeError("tsnetbridge[E_TIMEOUT]: timeout waiting for node online")
        )
        assertEquals("Tailnet 节点未运行", describeBridgeError("tsnetbridge[E_NOT_RUNNING]: stopped"))
        assertEquals("原生库加载失败", describeBridgeError("原生库加载失败"))
    }

    @Test
    fun testLoginUrlPolledWhileStartStillBlocked() {
        fake.loginUrlValue = "https://headscale.example.com/a/approve"
        fake.startDelayMs = 1_200
        TailnetManager.setEnabled(context, true)
        val deadline = System.currentTimeMillis() + 3_000
        while (TailnetManager.status.value.loginUrl.isEmpty() &&
            System.currentTimeMillis() < deadline
        ) {
            Thread.sleep(50)
        }
        assertEquals("启动阻塞期间也应看到审批链接", fake.loginUrlValue, TailnetManager.status.value.loginUrl)
        assertTrue(
            "审批链接出现时应仍在连接流程中",
            TailnetManager.status.value.status == "starting" ||
                TailnetManager.status.value.status == "running"
        )
        // 等 fake.start() 自然返回，避免阻塞中的 worker 污染后续用例
        val done = System.currentTimeMillis() + 3_000
        while (!fake.callOrder.contains("start") && System.currentTimeMillis() < done) {
            Thread.sleep(50)
        }
    }

    @Test
    fun testStopThenStartKeepsNewNodeProxy() {
        TailnetManager.setEnabled(context, true)
        assertTrue(waitForReady(10_000))
        // 立刻停→启：旧停止线程不得清空新节点的代理地址或把状态写回 idle
        TailnetManager.setEnabled(context, false)
        // 等停止线程完整收尾（避免测试自身在停止线程仍持有 stopLock 时重启）
        val idleDeadline = System.currentTimeMillis() + 10_000
        while ((TailnetManager.status.value.status != "idle" ||
                TailnetManager.proxyAddress() != null) &&
            System.currentTimeMillis() < idleDeadline
        ) {
            Thread.sleep(50)
        }
        TailnetManager.setEnabled(context, true)
        val deadline = System.currentTimeMillis() + 10_000
        while (!TailnetManager.awaitReady(0) && System.currentTimeMillis() < deadline) {
            Thread.sleep(50)
        }
        assertTrue("应恢复就绪", TailnetManager.awaitReady(0))
        assertNotNull("新节点代理地址不应被旧停止线程清空", TailnetManager.proxyAddress())
    }

    @Test
    fun testConnectionModeSubnetRouteMatch() {
        val info = JSONObject()
        info.put("selfIPs", JSONArray().put("100.1.2.3"))
        val nas = JSONObject()
        nas.put("active", true)
        nas.put("direct", "192.168.1.2:41642")
        nas.put("relay", "")
        nas.put("routes", JSONArray().put("192.168.1.0/24"))
        nas.put("dnsName", "nas.tailnet.local.")
        val office = JSONObject()
        office.put("active", true)
        office.put("direct", "")
        office.put("relay", "tok")
        office.put("routes", JSONArray())
        office.put("dnsName", "office.tailnet.local.")
        val peers = JSONArray().put(nas).put(office)
        info.put("peers", peers)

        val (mode, selfIp) = TailnetManager.resolveTargetMode(info.toString(), "192.168.1.50")
        assertEquals("direct", mode)
        assertEquals("100.1.2.3", selfIp)
    }

    @Test
    fun testConnectionModeRelayPeer() {
        val info = JSONObject()
        info.put("selfIPs", JSONArray().put("100.1.2.3"))
        val office = JSONObject()
        office.put("active", true)
        office.put("direct", "")
        office.put("relay", "tok")
        office.put("routes", JSONArray().put("10.9.0.0/16"))
        office.put("dnsName", "office.tailnet.local.")
        val peers = JSONArray().put(office)
        info.put("peers", peers)

        val (mode, _) = TailnetManager.resolveTargetMode(info.toString(), "10.9.1.1")
        assertEquals("relay:tok", mode)
    }

    @Test
    fun testConnectionModeInvalidInput() {
        assertEquals(Pair("", ""), TailnetManager.resolveTargetMode("not-json", "1.2.3.4"))
        val empty = JSONObject()
        empty.put("selfIPs", JSONArray())
        empty.put("peers", JSONArray())
        assertEquals(Pair("", ""), TailnetManager.resolveTargetMode(empty.toString(), "1.2.3.4"))
    }

    @Test
    fun testDiagnoseServerDnsMergesAAndAAAA() {
        com.todoapp.config.AppConfig.setBaseUrl(context, "https://nas.local:8443")
        TailnetManager.setEnabled(context, true)
        assertTrue(waitForReady(10_000))
        fake.queryDnsResult = """{"ips":["192.168.1.50"],"resolvers":["10.1.1.1"],"bytes":""}"""

        TailnetManager.diagnoseServerDns()
        val deadline = System.currentTimeMillis() + 5_000
        while (TailnetManager.status.value.dnsDiagnostic == null &&
            System.currentTimeMillis() < deadline
        ) {
            Thread.sleep(50)
        }
        val d = TailnetManager.status.value.dnsDiagnostic
        assertNotNull("诊断结果应已发布", d)
        assertEquals("nas.local", d!!.host)
        assertEquals(listOf("192.168.1.50"), d.ips)
        assertEquals(listOf("10.1.1.1"), d.resolvers)
        assertEquals("", d.error)
        assertTrue(fake.callOrder.contains("queryDns:nas.local:A"))
        assertTrue(fake.callOrder.contains("queryDns:nas.local:AAAA"))
    }

    @Test
    fun testDiagnoseServerDnsErrorMappedToChinese() {
        com.todoapp.config.AppConfig.setBaseUrl(context, "https://nas.local:8443")
        TailnetManager.setEnabled(context, true)
        assertTrue(waitForReady(10_000))
        fake.queryDnsShouldThrow = RuntimeException("tsnetbridge[E_NOT_RUNNING]: node stopped")

        TailnetManager.diagnoseServerDns()
        val deadline = System.currentTimeMillis() + 5_000
        while (TailnetManager.status.value.dnsDiagnostic == null &&
            System.currentTimeMillis() < deadline
        ) {
            Thread.sleep(50)
        }
        val d = TailnetManager.status.value.dnsDiagnostic
        assertNotNull(d)
        assertEquals("Tailnet 节点未运行", d!!.error)
        assertTrue(d.ips.isEmpty())
    }
}
