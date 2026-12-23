package com.todoapp.data.tailnet

import android.content.Context
import android.content.SharedPreferences
import androidx.security.crypto.EncryptedSharedPreferences
import androidx.security.crypto.MasterKeys
import com.todoapp.BuildConfig
import org.json.JSONObject

/**
 * Tailnet 配置持久化：
 * - 非敏感项（hostname/control_url/开关等）走普通 SharedPreferences
 * - 敏感项（AuthKey、自签证书指纹）走 EncryptedSharedPreferences；
 *   安全存储不可用时仅调试/单测环境允许明文回退，release 设备 fail-closed
 *   （AuthKey 读不到时降级为 keyless 网页批准，不落明文；证书 pin 无法保存）
 */
class TailnetSettings(context: Context) {

    companion object {
        private const val PREFS_NAME = "todoapp_tailnet"
        private const val SECURE_PREFS_NAME = "todoapp_tailnet_secret"
        private const val KEY_ENABLED = "enabled"
        private const val KEY_HOSTNAME = "hostname"
        private const val KEY_CONTROL_URL = "control_url"
        private const val KEY_ACCEPT_ROUTES = "accept_routes"
        private const val KEY_AUTH_KEY = "auth_key"
        private const val KEY_CERT_PINS = "cert_pins"

        /** 生成默认设备名：todoapp-<8hex>，避免与 tailnet 内既有节点重名 */
        fun defaultHostname(): String {
            val hex = java.util.UUID.randomUUID().toString().replace("-", "")
            return "todoapp-" + hex.take(8)
        }

        /** 轻量读启用标志（仅普通 SP，不构造 EncryptedSharedPreferences；应用启动热路径使用） */
        fun isFlagEnabled(context: Context): Boolean = try {
            context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
                .getBoolean(KEY_ENABLED, false)
        } catch (e: Exception) {
            false
        }
    }

    private val appContext = context.applicationContext
    private val prefs: SharedPreferences =
        appContext.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
    private val securePrefs: SharedPreferences? = createSecurePrefs()

    private fun createSecurePrefs(): SharedPreferences? {
        var failure: Throwable? = null
        val secure: SharedPreferences? = try {
            val masterKeyAlias = MasterKeys.getOrCreate(MasterKeys.AES256_GCM_SPEC)
            EncryptedSharedPreferences.create(
                SECURE_PREFS_NAME,
                masterKeyAlias,
                appContext,
                EncryptedSharedPreferences.PrefKeyEncryptionScheme.AES256_SIV,
                EncryptedSharedPreferences.PrefValueEncryptionScheme.AES256_GCM
            )
        } catch (e: Exception) {
            failure = e
            null
        } catch (e: LinkageError) {
            // Robolectric/部分设备上 KeyGenParameterSpec 类初始化失败（ExceptionInInitializerError）
            failure = e
            null
        }
        if (secure != null) return secure
        if (BuildConfig.DEBUG || android.os.Build.FINGERPRINT.contains("robolectric")) {
            android.util.Log.w("TailnetSettings", "安全存储不可用，回退明文（仅调试/测试）", failure)
            return appContext.getSharedPreferences(SECURE_PREFS_NAME, Context.MODE_PRIVATE)
        }
        android.util.Log.e("TailnetSettings", "安全存储不可用，敏感配置 fail-closed", failure)
        return null
    }

    var isEnabled: Boolean
        get() = prefs.getBoolean(KEY_ENABLED, false)
        set(value) = prefs.edit().putBoolean(KEY_ENABLED, value).apply()

    var hostname: String
        get() = prefs.getString(KEY_HOSTNAME, "").orEmpty()
        set(value) = prefs.edit().putString(KEY_HOSTNAME, value).apply()

    var controlUrl: String
        get() = prefs.getString(KEY_CONTROL_URL, "").orEmpty()
        set(value) = prefs.edit().putString(KEY_CONTROL_URL, value).apply()

    /** 接受共享子网路由（访问局域网自托管服务器必需） */
    var acceptRoutes: Boolean
        get() = prefs.getBoolean(KEY_ACCEPT_ROUTES, true)
        set(value) = prefs.edit().putBoolean(KEY_ACCEPT_ROUTES, value).apply()

    /** AuthKey；空串表示 keyless 网页批准登录 */
    var authKey: String
        get() = securePrefs?.getString(KEY_AUTH_KEY, "").orEmpty()
        set(value) {
            setAuthKey(value)
        }

    /**
     * 写入 AuthKey；返回 false 表示安全存储不可用（release fail-closed）。
     * 使用 commit 以便调用方得知写入是否真正落盘。
     */
    fun setAuthKey(value: String): Boolean {
        val secure = securePrefs ?: return false
        return try {
            secure.edit().putString(KEY_AUTH_KEY, value).commit()
        } catch (e: Exception) {
            false
        } catch (e: LinkageError) {
            false
        }
    }

    // ---- 自签证书指纹（TOFU pin）----

    /** 已确认信任的证书指纹：key 为 "host:port"，value 为 SHA-256 hex（大写） */
    fun getCertPins(): Map<String, String> {
        val raw = securePrefs?.getString(KEY_CERT_PINS, null) ?: return emptyMap()
        return try {
            val obj = JSONObject(raw)
            val out = LinkedHashMap<String, String>()
            val iterator = obj.keys()
            while (iterator.hasNext()) {
                val key = iterator.next()
                out[key] = obj.getString(key)
            }
            out
        } catch (e: Exception) {
            emptyMap()
        }
    }

    /** 返回 false 表示敏感存储不可用（release fail-closed） */
    fun setCertPin(hostPort: String, sha256Hex: String): Boolean {
        val secure = securePrefs ?: return false
        val pins = getCertPins().toMutableMap()
        pins[hostPort] = sha256Hex.uppercase()
        secure.edit().putString(KEY_CERT_PINS, JSONObject(pins as Map<String, Any?>).toString()).apply()
        return true
    }

    fun removeCertPin(hostPort: String): Boolean {
        val secure = securePrefs ?: return false
        val pins = getCertPins().toMutableMap()
        if (pins.remove(hostPort) == null) return false
        secure.edit().putString(KEY_CERT_PINS, JSONObject(pins as Map<String, Any?>).toString()).apply()
        return true
    }

    fun isCertPinned(hostPort: String): Boolean = getCertPins()[hostPort] != null

    /** 是否配置过 tailnet 连接信息（用于 UI 状态区分与冷启动自动启动判断） */
    fun isConfigured(): Boolean = hostname.isNotEmpty() || authKey.isNotEmpty()
}
