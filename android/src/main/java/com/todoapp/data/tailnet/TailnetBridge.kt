package com.todoapp.data.tailnet

import tsnetbridge.Tsnetbridge

/**
 * tsnetbridge（gomobile）调用抽象：让 TailnetManager 的状态机逻辑可被 JVM 单测用 fake 覆盖，
 * 避免单测触碰原生库（libgojni.so 仅存在于设备/模拟器）。
 */
interface TailnetBridge {

    /** 注册 Go 侧状态/日志回调（回调在非主线程触发） */
    fun setCallbacks(onStatus: (String) -> Unit, onLog: (String) -> Unit)

    /** 配置节点；running/starting 中调用会拒绝（E_ALREADY_RUNNING），需先 stop */
    fun configure(dataDir: String, hostname: String, authKey: String, controlUrl: String)

    /** 阻塞直至 running 或失败/超时（keyless 首次批准窗口最长 15 分钟） */
    fun start()

    fun stop()

    /** Go 状态：idle / starting / running / recovering / error / closed */
    fun status(): String

    fun setAcceptRoutes(enabled: Boolean)

    fun setWatcherInterval(ms: Long)

    /** 本地 HTTP 代理的 origin 门禁令牌；空串关闭门禁 */
    fun setProxyOriginToken(token: String)

    /** 启动本地 HTTP 代理（CONNECT + absolute-form），返回实际监听端口 */
    fun startHttpProxyOn(host: String, port: Long): Long

    fun stopHttpProxy()

    fun isHttpProxyRunning(): Boolean

    /** 共享子网路由 CIDR（JSON 数组字符串） */
    fun listRoutes(): String

    /** 在线 peer 的直连/中继/路由快照（JSON 字符串） */
    fun connectionInfo(): String

    /** keyless 网页批准链接（starting 期间由 Go 侧从节点日志捕获，就绪后清空） */
    fun getLoginUrl(): String

    fun dataPlaneLastError(): String

    fun setAndroidNetworkInterfaces(payload: String, defaultIfName: String)
}

/** 直接调用 gomobile 生成的 [Tsnetbridge] 静态方法 */
class TsnetBridge : TailnetBridge {

    companion object {
        init {
            // gomobile 运行时常量/句柄初始化（与 Median 集成一致的防御性调用）
            try {
                go.Seq.init()
            } catch (_: Throwable) {
                // AAR 缺失等异常由调用方捕获处理
            }
        }
    }

    private var statusCb: ((String) -> Unit)? = null
    private var logCb: ((String) -> Unit)? = null

    override fun setCallbacks(onStatus: (String) -> Unit, onLog: (String) -> Unit) {
        statusCb = onStatus
        logCb = onLog
        Tsnetbridge.setCallbacks(
            tsnetbridge.StatusCallback { state -> statusCb?.invoke(state ?: "") },
            tsnetbridge.LogCallback { line -> logCb?.invoke(line ?: "") }
        )
    }

    override fun configure(dataDir: String, hostname: String, authKey: String, controlUrl: String) {
        Tsnetbridge.configure(dataDir, hostname, authKey, controlUrl)
    }

    override fun start() {
        Tsnetbridge.start()
    }

    override fun stop() {
        Tsnetbridge.stop()
    }

    override fun status(): String = Tsnetbridge.status()

    override fun setAcceptRoutes(enabled: Boolean) {
        Tsnetbridge.setAcceptRoutes(enabled)
    }

    override fun setWatcherInterval(ms: Long) {
        Tsnetbridge.setWatcherInterval(ms)
    }

    override fun setProxyOriginToken(token: String) {
        Tsnetbridge.setProxyOriginToken(token)
    }

    override fun startHttpProxyOn(host: String, port: Long): Long {
        return Tsnetbridge.startHTTPProxyOn(host, port)
    }

    override fun stopHttpProxy() {
        Tsnetbridge.stopHTTPProxy()
    }

    override fun isHttpProxyRunning(): Boolean = Tsnetbridge.isHTTPProxyRunning()

    override fun listRoutes(): String = Tsnetbridge.listRoutes()

    override fun connectionInfo(): String = Tsnetbridge.connectionInfo()

    override fun getLoginUrl(): String = Tsnetbridge.getLoginURL()

    override fun dataPlaneLastError(): String = Tsnetbridge.dataPlaneLastError()

    override fun setAndroidNetworkInterfaces(payload: String, defaultIfName: String) {
        Tsnetbridge.setAndroidNetworkInterfaces(payload, defaultIfName)
    }
}
