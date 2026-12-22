package com.todoapp.data.tailnet

import android.content.Context
import android.net.ConnectivityManager
import android.net.LinkProperties
import android.net.Network
import android.os.Build
import org.json.JSONArray
import org.json.JSONObject
import java.util.concurrent.atomic.AtomicBoolean

/**
 * 将 ConnectivityManager 网络接口快照喂给 Go bridge：Wi-Fi <-> 蜂窝切换时
 * tsnet 数秒内重新绑定新出口网卡，无需重启节点（摘自 fork 的参考实现，
 * 去掉 androidx 依赖，仅依赖 Android SDK 与 tsnetbridge AAR）。
 *
 * 需要 ACCESS_NETWORK_STATE 权限（manifest 已声明）。
 * 快照经 [bridge] 抽象送出（JVM 单测可注入 fake，避免触碰原生库）。
 */
class TailnetNetworkMonitor private constructor() {

    companion object {
        val INSTANCE = TailnetNetworkMonitor()
    }

    /** 注入点：默认直连 tsnetbridge；单测可替换为 fake bridge */
    @Volatile
    var bridge: TailnetBridge = TsnetBridge()

    private val registered = AtomicBoolean(false)
    @Volatile
    private var cm: ConnectivityManager? = null

    private val callback = object : ConnectivityManager.NetworkCallback() {
        override fun onLinkPropertiesChanged(network: Network, linkProperties: LinkProperties) {
            injectQuietly()
        }

        override fun onCapabilitiesChanged(network: Network, caps: android.net.NetworkCapabilities) {
            // Wi-Fi <-> 蜂窝切换只改 capabilities 不改 link properties，
            // 缺此回调则出口快照要等 Go 侧 20s 离线兜底
            injectQuietly()
        }

        override fun onAvailable(network: Network) {
            injectQuietly()
        }
    }

    private fun injectQuietly() {
        try {
            inject()
        } catch (_: Exception) {
            // 下个回调重试
        }
    }

    fun start(context: Context) {
        val c = context.applicationContext
        if (!registered.compareAndSet(false, true)) return
        val conn = c.getSystemService(Context.CONNECTIVITY_SERVICE) as ConnectivityManager
        cm = conn
        conn.registerDefaultNetworkCallback(callback)
    }

    fun stop() {
        if (!registered.compareAndSet(true, false)) return
        try {
            cm?.unregisterNetworkCallback(callback)
        } catch (_: Exception) {
            // callback 可能已随进程销毁
        }
    }

    /** 序列化当前网络快照并喂给 bridge（bridge 不可用时静默等待下次回调） */
    fun inject() {
        val conn = cm ?: return
        val payload = JSONArray()
        var defaultIfName = ""
        try {
            conn.activeNetwork?.let { net ->
                conn.getLinkProperties(net)?.interfaceName?.let { defaultIfName = it }
            }
            for (net in conn.allNetworks) {
                val props = conn.getLinkProperties(net) ?: continue
                val name = props.interfaceName ?: continue
                val caps = conn.getNetworkCapabilities(net)
                val iface = JSONObject()
                iface.put("name", name)
                iface.put("index", 0)
                // getMtu 需 API 29，低版本回退标准以太网 MTU
                iface.put("mtu", if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) props.mtu else 1500)
                iface.put("up", caps != null)
                iface.put("broadcast", true)
                iface.put("loopback", false)
                iface.put("pointToPoint", false)
                iface.put("multicast", true)
                val addrs = JSONArray()
                for (la in props.linkAddresses) {
                    val ip = la.address.hostAddress ?: continue
                    val a = JSONObject()
                    a.put("ip", ip)
                    a.put("prefixLen", la.prefixLength)
                    addrs.put(a)
                }
                iface.put("addrs", addrs)
                payload.put(iface)
            }
        } catch (_: SecurityException) {
            return
        }
        // 空快照不得顶替当前可用的接口读取器
        if (payload.length() == 0) return
        try {
            bridge.setAndroidNetworkInterfaces(payload.toString(), defaultIfName)
        } catch (_: Exception) {
            // bridge 拒绝（未运行/解析失败），等下次回调重试
        } catch (_: LinkageError) {
            // 原生库不可用（如 JVM 单测），等下次回调重试
        }
    }
}
