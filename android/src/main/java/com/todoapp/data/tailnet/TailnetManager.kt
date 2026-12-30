package com.todoapp.data.tailnet

import android.content.Context
import android.os.Handler
import android.os.Looper
import com.todoapp.config.AppConfig
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.update
import org.json.JSONArray
import org.json.JSONObject
import java.util.UUID
import java.util.concurrent.Executors
import java.util.concurrent.ScheduledFuture
import java.util.concurrent.ScheduledThreadPoolExecutor
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicLong

/**
 * Tailnet（嵌入式 Tailscale）节点生命周期编排：
 * - 启动/停止、本地 HTTP 代理（origin 令牌门禁）、配置持久化
 * - 未就绪等待（供网络层 fail-closed）、共享子网路由与连接模式轮询
 * - 前后台节奏调整（watcher 降频）
 *
 * 线程模型：
 * - [startBlocking] 的阻塞调用在单线程 worker 上执行（keyless 首次批准最长 15 分钟）
 * - 停止走独立线程：start() 阻塞等待期间，同线程调 stop 会死锁
 * - Go 侧回调在非主线程触发，经 StateFlow（原子 CAS）归并，UI 收集侧自行切线程
 *
 * 未启用（isEnabled=false）时全部行为 no-op，App 网络层回到默认系统栈。
 */
object TailnetManager {

    private const val ROUTE_REFRESH_FOREGROUND_MS = 30_000L
    private const val ROUTE_REFRESH_BACKGROUND_MS = 60_000L
    private const val CONNINFO_REFRESH_FOREGROUND_MS = 10_000L
    private const val CONNINFO_REFRESH_BACKGROUND_MS = 30_000L
    private const val WATCHER_INTERVAL_FOREGROUND_MS = 5_000L
    private const val WATCHER_INTERVAL_BACKGROUND_MS = 60_000L
    private const val LOGIN_URL_POLL_MS = 500L
    private const val LOG_BUFFER_MAX = 200
    private const val LOG_LINE_MAX_CHARS = 500

    /** UI 状态快照（由 Go 状态回调与轮询任务驱动更新） */
    data class TailnetUiState(
        val enabled: Boolean = false,
        val status: String = "idle",
        val loginUrl: String = "",
        val lastError: String = "",
        val selfIp: String = "",
        val targetMode: String = "",
        val subnetRoutes: List<String> = emptyList(),
        val dnsDiagnostic: DnsDiagnostic? = null
    )

    /** 服务器域名 tailnet DNS 解析诊断结果（设置页"解析诊断"按钮驱动） */
    data class DnsDiagnostic(
        val host: String,
        val ips: List<String> = emptyList(),
        val resolvers: List<String> = emptyList(),
        val error: String = ""
    )

    var bridge: TailnetBridge = TsnetBridge()
        internal set

    private var appContext: Context? = null
    private val workerExec = Executors.newSingleThreadExecutor { r ->
        Thread(r, "tailnet-worker").apply { isDaemon = true }
    }
    private val main = Handler(Looper.getMainLooper())

    @Volatile
    private var proxyHost: String = ""
    @Volatile
    private var proxyPort: Int = -1
    @Volatile
    var proxyToken: String = ""
        private set
    @Volatile
    private var background: Boolean = true
    /** 轮询链存活标志（原子：stop 线程 cancel 与主线程 run 存在跨线程读写） */
    private val periodicScheduled = AtomicBoolean(false)
    /** 轻量启用标志：避免每次 OkHttp 连接（proxySelector 热路径）重建 TailnetSettings/EncryptedSP */
    @Volatile
    private var enabledFlag = false
    /** 停止请求标志：阻塞中的 start() 检测到后置 idle，避免把用户主动停止报成 error */
    @Volatile
    private var stopRequested = false
    private val stopLock = Any()

    /**
     * 生命周期纪元：start/stop 各自递增；旧 worker 线程在副作用前校验是否仍为当前纪元，
     * 避免快速 停→启 时旧启动流程清空新节点的代理地址或把状态写回 idle。
     */
    private val lifecycleEpoch = AtomicLong(0)

    /** keyless 网页批准链接的独立轮询：bridge.start() 阻塞期间也要把链接暴露给 UI */
    private val loginPollExec = ScheduledThreadPoolExecutor(1) { r ->
        Thread(r, "tailnet-login-poll").apply { isDaemon = true }
    }.apply { removeOnCancelPolicy = true }
    private val loginPollLock = Any()
    private var loginPollFuture: ScheduledFuture<*>? = null
    /** 每次取消递增：任务执行中收到取消后不再自排程 */
    @Volatile
    private var loginPollGeneration = 0L

    /** 原生层最近日志（Go 侧已脱敏）的有界环形缓冲，供排障与诊断导出 */
    private val logBuffer = ArrayDeque<String>()

    private val state = MutableStateFlow(TailnetUiState())
    val status: StateFlow<TailnetUiState> = state.asStateFlow()

    private val uiState: TailnetUiState
        get() = state.value

    private fun settings(): TailnetSettings? {
        val ctx = appContext ?: return null
        return try {
            TailnetSettings(ctx)
        } catch (e: Exception) {
            null
        }
    }

    /** Application.onCreate 调用：恢复上次配置并自动重连（未配置时 no-op） */
    fun init(context: Context) {
        val app = context.applicationContext
        synchronized(this) {
            if (appContext == null) {
                appContext = app
            }
        }
        // 用轻量普通 SP 读启用标志，避免应用启动主线程构造 EncryptedSharedPreferences
        val enabled = TailnetSettings.isFlagEnabled(app)
        enabledFlag = enabled
        if (enabled) {
            start()
        }
    }

    /** 是否启用 Tailnet（轻量标志；网络层热路径使用） */
    fun isEnabled(): Boolean = enabledFlag

    /** 未就绪或关闭时返回 false；网络层据此选择直连或 fail-closed */
    fun awaitReady(timeoutMs: Long): Boolean {
        if (appContext == null || !enabledFlag) return false
        val deadline = System.currentTimeMillis() + timeoutMs
        while (System.currentTimeMillis() < deadline) {
            val s = uiState
            if (s.status == "running" && proxyPort > 0) return true
            if (s.status == "error") return false
            try {
                Thread.sleep(200)
            } catch (_: InterruptedException) {
                return false
            }
        }
        val s = uiState
        return s.status == "running" && proxyPort > 0
    }

    /** 本地代理监听地址；未就绪返回 null（调用方 fail-closed） */
    fun proxyAddress(): java.net.InetSocketAddress? {
        val port = proxyPort
        if (port <= 0 || proxyHost.isEmpty()) return null
        return java.net.InetSocketAddress(proxyHost, port)
    }

    /**
     * 诊断当前服务器域名的 tailnet DNS 解析（设置页"解析诊断"按钮）：
     * A/AAAA 双探测（AAAA 失败不影响 A 结果），结果写入 [TailnetUiState.dnsDiagnostic]。
     * 内网自签名域名的 DNS 解析由 tailnet 完整 DNS 链承担，证书信任由应用层 pin 承担。
     */
    fun diagnoseServerDns() {
        val host = targetHostFromServerUrl()
        if (host.isEmpty()) {
            postDnsDiagnostic("", emptyList(), emptyList(), "未配置服务器地址")
            return
        }
        if (!enabledFlag) {
            postDnsDiagnostic(host, emptyList(), emptyList(), "Tailnet 未启用，请先开启")
            return
        }
        workerExec.execute {
            when (uiState.status) {
                "running" -> {
                    val rawA = try {
                        bridge.queryDns(host, "A")
                    } catch (e: Exception) {
                        postDnsDiagnostic(
                            host, emptyList(), emptyList(),
                            describeBridgeError(e.message ?: e.javaClass.simpleName)
                        )
                        return@execute
                    } catch (e: LinkageError) {
                        postDnsDiagnostic(host, emptyList(), emptyList(), "原生库不可用: ${e.message}")
                        return@execute
                    }
                    val ips = parseJsonStringList(rawA, "ips").toMutableList()
                    val resolvers = parseJsonStringList(rawA, "resolvers")
                    val aaaIps = try {
                        parseJsonStringList(bridge.queryDns(host, "AAAA"), "ips")
                    } catch (e: Exception) {
                        emptyList()
                    } catch (e: LinkageError) {
                        emptyList()
                    }
                    ips += aaaIps.filter { it !in ips }
                    postDnsDiagnostic(host, ips, resolvers, "")
                }
                "error" -> postDnsDiagnostic(host, emptyList(), emptyList(), "Tailnet 连接失败，暂无法诊断")
                else -> postDnsDiagnostic(host, emptyList(), emptyList(), "Tailnet 节点未就绪，暂无法诊断")
            }
        }
    }

    private fun postDnsDiagnostic(
        host: String,
        ips: List<String>,
        resolvers: List<String>,
        error: String
    ) {
        state.update { it.copy(dnsDiagnostic = DnsDiagnostic(host, ips, resolvers, error)) }
    }

    /** 从 Go 侧 JSON 响应取字符串数组字段；解析失败返回空列表（诊断容错） */
    private fun parseJsonStringList(raw: String, key: String): List<String> {
        return try {
            val arr = JSONObject(raw).optJSONArray(key) ?: return emptyList()
            (0 until arr.length()).map { arr.getString(it) }
        } catch (e: Exception) {
            emptyList()
        }
    }

    /**
     * 保存配置并（若已启用且配置有变更）使新配置生效：
     * - 仅共享子网路由开关变更且节点 running：热更新（setAcceptRoutes），不断连
     * - 主机名/Control/AuthKey 变更（或未 running）：重启节点
     * - 无变更：不重启（避免保存即断连的空转）
     * 返回 false 表示安全存储不可用导致 AuthKey 未能保存（release fail-closed），
     * 调用方应提示用户而不是当作保存成功。
     */
    fun saveConfig(
        context: Context,
        hostname: String,
        authKey: String,
        controlUrl: String,
        acceptRoutes: Boolean
    ): Boolean {
        val s = settings() ?: return false
        val trimmedHost = hostname.trim()
        val trimmedKey = authKey.trim()
        val trimmedUrl = controlUrl.trim()
        val hostChanged = s.hostname != trimmedHost
        val urlChanged = s.controlUrl != trimmedUrl
        val keyChanged = s.authKey != trimmedKey
        val routesChanged = s.acceptRoutes != acceptRoutes
        s.hostname = trimmedHost
        val keySaved = s.setAuthKey(trimmedKey)
        if (!keySaved && trimmedKey.isNotEmpty()) {
            return false
        }
        s.controlUrl = trimmedUrl
        s.acceptRoutes = acceptRoutes
        if (s.isEnabled && (hostChanged || urlChanged || keyChanged || routesChanged)) {
            if (bridgeStatus() == "running" && !hostChanged && !urlChanged && !keyChanged) {
                bridge.setAcceptRoutes(acceptRoutes)
            } else {
                start()
            }
        }
        return true
    }

    /** 启用/停用开关：停用时停止节点并清空代理；启用时启动节点 */
    fun setEnabled(context: Context, enabled: Boolean) {
        val s = settings() ?: return
        s.isEnabled = enabled
        enabledFlag = enabled
        if (enabled) {
            start()
        } else {
            stopNode()
        }
        state.update { it.copy(enabled = enabled) }
    }

    fun start() {
        val epoch = lifecycleEpoch.incrementAndGet()
        stopRequested = false
        workerExec.execute {
            startBlocking(epoch)
        }
    }

    private fun isCurrentEpoch(epoch: Long): Boolean = lifecycleEpoch.get() == epoch

    private fun startBlocking(epoch: Long) {
        if (!isCurrentEpoch(epoch)) return
        val ctx = appContext ?: return
        val s = TailnetSettings(ctx)
        if (!s.isConfigured()) {
            postStatus("error", lastError = "尚未配置 Tailnet（设备名或 AuthKey）")
            return
        }
        stopAllBlocking(epoch)
        // 停止请求晚于 stopAll 到来（用户在停止间隙点了断开）：放弃本轮启动
        if (!isCurrentEpoch(epoch)) return
        if (stopRequested) {
            postStatus("idle")
            return
        }
        try {
            bridge.setCallbacks(::onStatus, ::onLog)
            bridge.configure(
                ctx.filesDir.absolutePath,
                s.hostname.ifEmpty { TailnetSettings.defaultHostname() },
                s.authKey,
                s.controlUrl
            )
            bridge.setAcceptRoutes(s.acceptRoutes)
            proxyToken = UUID.randomUUID().toString()
            bridge.setProxyOriginToken(proxyToken)
            proxyHost = randomLoopbackHost()
            postStatus("starting")
            // 阻塞直至 running 或失败/超时；watcher 会在断线后自动重启并回调 recovering/starting
            bridge.start()
            if (!isCurrentEpoch(epoch)) return
            startProxyAndPeriodic(ctx, epoch)
        } catch (e: Exception) {
            if (!isCurrentEpoch(epoch)) return
            proxyPort = -1
            if (stopRequested || bridgeStatusIsClosed()) {
                postStatus("idle")
            } else {
                postStatus(
                    "error",
                    lastError = describeBridgeError(e.message ?: e.javaClass.simpleName)
                )
            }
        } catch (e: LinkageError) {
            if (!isCurrentEpoch(epoch)) return
            proxyPort = -1
            postStatus("error", lastError = "原生库加载失败: ${e.message}")
        }
    }

    private fun startProxyAndPeriodic(ctx: Context, epoch: Long) {
        val port: Int
        try {
            port = bridge.startHttpProxyOn(proxyHost, 0L).toInt()
        } catch (e: Exception) {
            if (!isCurrentEpoch(epoch)) return
            proxyPort = -1
            postStatus("error", lastError = "本地代理启动失败: ${describeBridgeError(e.message ?: e.javaClass.simpleName)}")
            return
        } catch (e: LinkageError) {
            if (!isCurrentEpoch(epoch)) return
            proxyPort = -1
            postStatus("error", lastError = "原生库加载失败: ${e.message}")
            return
        }
        if (!isCurrentEpoch(epoch)) {
            // 停止线程/新一轮启动会负责收尾；此处不再触碰代理状态
            return
        }
        proxyPort = port
        // 网络自愈监控为尽力而为：原生库异常时不得影响已就绪的代理
        try {
            TailnetNetworkMonitor.INSTANCE.start(ctx)
            TailnetNetworkMonitor.INSTANCE.inject()
        } catch (_: Exception) {
        } catch (_: LinkageError) {
        }
        refreshPeriodicNow()
        schedulePeriodic()
    }

    /** 停用节点（保留配置，isEnabled 不变；UI 可再点“连接”重启）。
     *  独立线程执行：worker 可能正阻塞在 keyless start()（最长 15 分钟），
     *  排入 workerExec 会让停止延迟到启动结束，导致停用后节点继续运行 */
    fun stopNode() {
        val epoch = lifecycleEpoch.incrementAndGet()
        stopRequested = true
        val t = Thread({
            cancelPeriodic()
            stopAllBlocking(epoch)
            try {
                TailnetNetworkMonitor.INSTANCE.stop()
            } catch (_: Exception) {
            } catch (_: LinkageError) {
            }
            // 停止期间若已发起新一轮启动，旧停止线程不得清空新节点的代理与状态
            if (isCurrentEpoch(epoch)) {
                proxyPort = -1
                postStatus("idle")
            }
        }, "tailnet-stopnode").apply { isDaemon = true }
        t.start()
    }

    /**
     * 停节点并清空代理；独立线程执行 stop，避免与阻塞中的 start() 死锁。
     * [epoch] 为调用方生命周期代次：若 stop 线程启动前已有新 start，则不得
     * 再调用 bridge.stop()（否则会停掉刚启动的新节点）。
     */
    private fun stopAllBlocking(epoch: Long) {
        synchronized(stopLock) {
            val st = bridgeStatus()
            if (st == "idle" || st == "closed") {
                // 仅清理可能残留的本地代理
                if (isCurrentEpoch(epoch)) safeStopHttpProxy()
                return
            }
            val stopper = Thread(object : Runnable {
                override fun run() {
                    if (!isCurrentEpoch(epoch)) return
                    safeStopHttpProxy()
                    try {
                        bridge.stop()
                    } catch (_: Exception) {
                    } catch (_: LinkageError) {
                    }
                }
            }, "tailnet-stop").apply { isDaemon = true }
            stopper.start()
            val joined = stopper.join(15_000)
            if (!joined) {
                // Go 侧 Stop 有界且并发安全（stopGen 守卫）：超时仅记录，
                // 残留线程不会污染新纪元（isCurrentEpoch 校验兜底）
                android.util.Log.w("TailnetManager", "Tailnet 停止超时（15s），停止线程仍在运行")
            }
        }
    }

    private fun safeStopHttpProxy() {
        try {
            bridge.stopHttpProxy()
        } catch (_: Exception) {
        } catch (_: LinkageError) {
        }
    }

    private fun bridgeStatus(): String =
        try {
            bridge.status()
        } catch (e: Exception) {
            "idle"
        } catch (e: LinkageError) {
            "idle"
        }

    private fun bridgeStatusIsClosed(): Boolean = bridgeStatus() == "closed"

    private fun cancelPeriodic() {
        main.removeCallbacks(periodicRunnable)
        periodicScheduled.set(false)
    }

    // ---- 前后台节奏 ----

    fun onForeground() {
        background = false
        adjustWatcher()
        reschedulePeriodic()
    }

    fun onBackground() {
        background = true
        adjustWatcher()
        reschedulePeriodic()
    }

    private fun adjustWatcher() {
        try {
            bridge.setWatcherInterval(
                if (background) WATCHER_INTERVAL_BACKGROUND_MS else WATCHER_INTERVAL_FOREGROUND_MS
            )
        } catch (_: Exception) {
        } catch (_: LinkageError) {
        }
    }

    // ---- 轮询任务 ----

    private fun refreshPeriodicNow() {
        workerExec.execute {
            refreshSubnetRoutes()
            refreshConnectionInfo()
        }
    }

    private fun schedulePeriodic() {
        if (!periodicScheduled.compareAndSet(false, true)) return
        main.postDelayed(periodicRunnable, nextPeriodicDelay())
    }

    private fun reschedulePeriodic() {
        if (!periodicScheduled.get()) return
        main.removeCallbacks(periodicRunnable)
        main.postDelayed(periodicRunnable, nextPeriodicDelay())
    }

    private fun nextPeriodicDelay(): Long =
        if (background) maxOf(ROUTE_REFRESH_BACKGROUND_MS, CONNINFO_REFRESH_BACKGROUND_MS)
        else minOf(ROUTE_REFRESH_FOREGROUND_MS, CONNINFO_REFRESH_FOREGROUND_MS)

    private val periodicRunnable = object : Runnable {
        override fun run() {
            // 二次校验：cancelPeriodic 可能在入队后、执行前清除了标志（跨线程）
            if (!periodicScheduled.get()) return
            // 停用后不再派发刷新任务（watcher 已停，轮询无意义）
            if (enabledFlag) refreshPeriodicNow()
            main.postDelayed(this, nextPeriodicDelay())
        }
    }

    /** 刷新 Go 侧共享子网缓存（代理目标白名单依赖 ListRoutes 的缓存） */
    private fun refreshSubnetRoutes() {
        try {
            val json = bridge.listRoutes()
            val routes = parseStringArray(json)
            state.update { it.copy(subnetRoutes = routes) }
        } catch (_: Exception) {
            // 保留旧缓存；watcher 重启后下一轮再刷
        } catch (_: LinkageError) {
        }
    }

    /** 刷新连接模式（直连/中继）：取承载当前服务器地址的 peer 的 CurAddr/Relay */
    private fun refreshConnectionInfo() {
        try {
            val info = bridge.connectionInfo()
            val target = targetHostFromServerUrl()
            val (mode, selfIp) = resolveTargetMode(info, target)
            state.update {
                it.copy(
                    targetMode = mode,
                    selfIp = selfIp.ifEmpty { it.selfIp }
                )
            }
        } catch (_: Exception) {
        } catch (_: LinkageError) {
        }
    }

    private fun pollLoginUrlOnce() {
        val s = uiState
        if (s.status != "starting" && s.status != "recovering") return
        try {
            val url = bridge.getLoginUrl()
            if (url.isNotEmpty() && url != s.loginUrl) {
                state.update { it.copy(loginUrl = url) }
            }
        } catch (_: Exception) {
        } catch (_: LinkageError) {
        }
    }

    /** 进入 starting/recovering 即启动独立轮询：bridge.start() 阻塞期间不依赖其返回 */
    private fun scheduleLoginPoll() {
        synchronized(loginPollLock) {
            val current = loginPollFuture
            if (current != null && !current.isDone) return
            val generation = loginPollGeneration
            loginPollFuture = try {
                loginPollExec.schedule(object : Runnable {
                    override fun run() {
                        if (generation != loginPollGeneration || !enabledFlag) return
                        val st = uiState.status
                        if (st != "starting" && st != "recovering") return
                        pollLoginUrlOnce()
                        if (generation == loginPollGeneration &&
                            (uiState.status == "starting" || uiState.status == "recovering")
                        ) {
                            scheduleLoginPoll()
                        }
                    }
                }, LOGIN_URL_POLL_MS, TimeUnit.MILLISECONDS)
            } catch (_: Exception) {
                null
            }
        }
    }

    private fun cancelLoginPoll() {
        synchronized(loginPollLock) {
            loginPollGeneration++
            loginPollFuture?.cancel(false)
            loginPollFuture = null
        }
    }

    private fun targetHostFromServerUrl(): String {
        return try {
            val baseUrl = AppConfig.getBaseUrl()
            val host = java.net.URI(baseUrl).host
            host ?: ""
        } catch (e: Exception) {
            ""
        }
    }

    /**
     * 从 ConnectionInfo JSON 解析目标 peer 的连接模式。
     * 返回 Pair(mode, selfIp)：mode 为 ""(未知) / "direct" / "relay:<region>"。
     *
     * 匹配策略：
     * 1. 目标为 IP 字面量：优先取 PrimaryRoutes CIDR 覆盖该 IP 的 peer（子网路由器）
     * 2. 否则取 Active 的 peer（当前承担路由/流量职责的节点）
     * 3. 兜底取任一在线 peer
     */
    fun resolveTargetMode(connectionInfoJson: String, targetHost: String): Pair<String, String> {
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

    private fun containsCidr(peer: JSONObject, targetIp: String): Boolean {
        val routes = peer.optJSONArray("routes") ?: return false
        for (i in 0 until routes.length()) {
            val cidr = routes.optString(i, "")
            if (cidr.isEmpty()) continue
            if (ipInCidr(targetIp, cidr)) return true
        }
        return false
    }

    private fun ipInCidr(ip: String, cidr: String): Boolean {
        val parts = cidr.split("/")
        if (parts.size != 2) return false
        val prefixLen = parts[1].toIntOrNull() ?: return false
        if (prefixLen !in 0..32) return false
        val ipNum = ipToLong(ip) ?: return false
        val cidrNum = ipToLong(parts[0]) ?: return false
        return if (prefixLen == 0) true else (ipNum shr (32 - prefixLen)) == (cidrNum shr (32 - prefixLen))
    }

    private fun ipToLong(ip: String): Long? {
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

    private fun parseStringArray(json: String): List<String> {
        return try {
            val arr = JSONArray(json)
            (0 until arr.length()).map { arr.getString(it) }
        } catch (e: Exception) {
            emptyList()
        }
    }

    // ---- 回调（Go 线程触发）----

    private fun onStatus(stateStr: String) {
        postStatus(stateStr)
    }

    private fun onLog(line: String) {
        // 仅保留有界环形缓冲供排障；不转发到 UI
        val clipped = if (line.length > LOG_LINE_MAX_CHARS) line.take(LOG_LINE_MAX_CHARS) else line
        synchronized(logBuffer) {
            if (logBuffer.size >= LOG_BUFFER_MAX) logBuffer.removeFirst()
            logBuffer.addLast(clipped)
        }
    }

    /** 最近的原生层日志（Go 侧已脱敏），供设置页排障/诊断导出读取 */
    fun recentLogs(): List<String> = synchronized(logBuffer) { logBuffer.toList() }

    /** Go 回调在任意线程触发：StateFlow.update 为原子 CAS，直接归并（UI 经 collect 切线程） */
    private fun postStatus(newStatus: String, lastError: String = "") {
        state.update { prev ->
            prev.copy(
                status = newStatus,
                lastError = lastError.ifEmpty { prev.lastError },
                loginUrl = if (newStatus == "running" || newStatus == "idle" || newStatus == "closed") "" else prev.loginUrl,
                targetMode = if (newStatus == "running") prev.targetMode else ""
            )
        }
        if (newStatus == "starting" || newStatus == "recovering") {
            scheduleLoginPoll()
        } else {
            cancelLoginPoll()
        }
    }

    private fun randomLoopbackHost(): String {
        val rnd = java.util.concurrent.ThreadLocalRandom.current()
        return "127." + rnd.nextInt(1, 255) + "." + rnd.nextInt(1, 255) + "." + rnd.nextInt(1, 255)
    }
}

/**
 * Go bridge 错误消息（形如 "tsnetbridge[E_TIMEOUT]: timeout waiting for node online"）
 * 按稳定错误码映射为用户可见中文文案；非 bridge 错误原样返回。
 */
internal fun describeBridgeError(raw: String): String {
    val code = if (raw.startsWith("tsnetbridge[")) {
        raw.substringAfter("[", "").substringBefore(']')
    } else {
        ""
    }
    return when (code) {
        "E_NOT_RUNNING" -> "Tailnet 节点未运行"
        "E_ALREADY_RUNNING" -> "Tailnet 节点已在运行"
        "E_BAD_PARAM" -> "参数无效"
        "E_AUTH_FAILED" -> "Tailnet 认证失败，请检查 AuthKey 或重新批准"
        "E_OFFLINE" -> "Tailnet 网络不可用（节点离线）"
        "E_TIMEOUT" -> "操作超时（等待节点就绪）"
        "E_DNS_NO_MATCH" -> "域名未解析到地址"
        "E_LISTEN_FAIL" -> "本地代理监听失败"
        "E_TOKEN_MISMATCH" -> "本地代理访问令牌不匹配"
        "E_IO" -> "网络 I/O 错误"
        "E_ACCESS_DENIED" -> "访问被拒绝"
        else -> raw
    }
}
