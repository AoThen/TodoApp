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

    /**
     * DNS 查询（经 tailnet 完整 DNS 链：MagicDNS + split DNS + 上游 resolver，
     * 可解析内网域名）；返回 JSON `{"ips":[...],"resolvers":[...],"bytes":"<base64>"}`；
     * 节点未运行或查询失败时抛出（消息形如 "tsnetbridge[E_TIMEOUT]: ..."）
     */
    fun queryDns(name: String, queryType: String): String

    /** 在线 peer 的直连/中继/路由快照（JSON 字符串） */
    fun connectionInfo(): String

    /** keyless 网页批准链接（starting 期间由 Go 侧从节点日志捕获，就绪后清空） */
    fun getLoginUrl(): String

    fun dataPlaneLastError(): String

    fun setAndroidNetworkInterfaces(payload: String, defaultIfName: String)
}

/** 直接调用 gomobile 生成的 [Tsnetbridge] 静态方法 */
class TsnetBridge : TailnetBridge {

    // 注意（签名约定）：x/mobile 将 Go int 生成为 Java long——Median 的 CI 已按此验证
    // （setWatcherInterval(long)/startHTTPProxyOn(String, long): long）；
    // fork 参考 demo（android/library）里的 Int 调用从未被 CI 编译过，勿以它为准。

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

    override fun queryDns(name: String, queryType: String): String = Tsnetbridge.queryDNS(name, queryType)

    override fun connectionInfo(): String = Tsnetbridge.connectionInfo()

    override fun getLoginUrl(): String = Tsnetbridge.getLoginURL()

    override fun dataPlaneLastError(): String = Tsnetbridge.dataPlaneLastError()

    override fun setAndroidNetworkInterfaces(payload: String, defaultIfName: String) {
        Tsnetbridge.setAndroidNetworkInterfaces(payload, defaultIfName)
    }
}
