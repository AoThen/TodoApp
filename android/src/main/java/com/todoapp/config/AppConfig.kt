package com.todoapp.config

import android.content.Context
import com.todoapp.BuildConfig

object AppConfig {
    private const val PREFS_NAME = "app_config"
    private const val KEY_BASE_URL = "base_url"
    private const val KEY_IS_FIRST_LAUNCH = "is_first_launch"
    private const val KEY_USER_EMAIL = "user_email"
    private const val KEY_GUEST_MODE = "guest_mode"

    /** 游客态任务归属标识：登录后统一迁移到真实用户名下 */
    const val GUEST_USER_ID = "unknown-user"

    // 默认服务端地址来自构建时注入的 BuildConfig.SERVER_URL（可用 -PSERVER_URL 覆盖）
    val DEFAULT_BASE_URL = BuildConfig.SERVER_URL

    @Volatile
    private var baseUrl: String = DEFAULT_BASE_URL

    fun initialize(context: Context) {
        val prefs = context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
        baseUrl = prefs.getString(KEY_BASE_URL, DEFAULT_BASE_URL) ?: DEFAULT_BASE_URL
    }

    fun getBaseUrl(): String = baseUrl

    /** 当前登录用户邮箱（登录成功时写入，用于首页问候语展示） */
    fun getUserEmail(context: Context): String =
        context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
            .getString(KEY_USER_EMAIL, "") ?: ""

    fun setUserEmail(context: Context, email: String) {
        try {
            context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
                .edit()
                .putString(KEY_USER_EMAIL, email)
                .apply()
        } catch (e: Exception) {
            // 邮箱仅用于问候语展示，写入失败不影响登录流程
            android.util.Log.e("AppConfig", "保存用户邮箱失败", e)
        }
    }

    fun setBaseUrl(context: Context, url: String) {
        var normalized = url.trim()
        // 去掉末尾的 /api/v1 或 /api/v1/ 后缀，避免重复拼接成 /api/v1/api/v1/
        normalized = normalized.removeSuffix("/api/v1/").removeSuffix("/api/v1")
        if (normalized.endsWith("/")) {
            normalized = normalized.dropLast(1)
        }
        baseUrl = "$normalized/api/v1/"

        context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
            .edit()
            .putString(KEY_BASE_URL, baseUrl)
            .apply()

        // 网络层运行态统一由此处驱动：新调用点无需再并行调 RetrofitClient.setBaseUrl，
        // 避免 AppConfig 已切换而网络层仍指向旧服务器的双状态漂移
        com.todoapp.data.remote.RetrofitClient.setBaseUrl(baseUrl)
    }

    fun isFirstLaunch(context: Context): Boolean {
        return context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
            .getBoolean(KEY_IS_FIRST_LAUNCH, true)
    }

    fun setFirstLaunchComplete(context: Context) {
        context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
            .edit()
            .putBoolean(KEY_IS_FIRST_LAUNCH, false)
            .apply()
    }

    /** 游客模式：未登录也可离线使用，任务先落在本地，登录后合并同步 */
    fun isGuestMode(context: Context): Boolean {
        return context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
            .getBoolean(KEY_GUEST_MODE, false)
    }

    fun setGuestMode(context: Context, enabled: Boolean) {
        context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
            .edit()
            .putBoolean(KEY_GUEST_MODE, enabled)
            .apply()
    }
}

object SyncConfig {
    const val SYNC_INTERVAL_MINUTES = 15L
    const val MAX_RETRY_ATTEMPTS = 3
    const val CONNECTION_TIMEOUT_SECONDS = 30L
    const val READ_TIMEOUT_SECONDS = 30L
    const val WRITE_TIMEOUT_SECONDS = 30L

    const val PING_INTERVAL_SECONDS = 30
    const val MAX_RECONNECT_ATTEMPTS = 10
    const val MAX_RECONNECT_DELAY_MS = 60_000L

    const val CONNECTION_CHECK_INTERVAL_SECONDS = 30
    const val CONNECTION_CHECK_TIMEOUT_MS = 5000
}

object EncryptionConfig {
    const val KEY_SIZE = 256
    const val GCM_IV_LENGTH = 12
    const val GCM_TAG_LENGTH = 128
    const val ALGORITHM = "AES/GCM/NoPadding"
}

object TaskConfig {
    const val MAX_TITLE_LENGTH = 200
    const val MAX_DESCRIPTION_LENGTH = 2000
    const val DEFAULT_STATUS = "todo"
    const val DEFAULT_PRIORITY = "medium"

    val PRIORITIES = listOf("low", "medium", "high")
    val STATUSES = listOf("todo", "in_progress", "done", "archived")
}

object NotificationConfig {
    const val PRIORITY_URGENT = "urgent"
    const val PRIORITY_HIGH = "high"
    const val PRIORITY_NORMAL = "normal"
    const val PRIORITY_LOW = "low"

    val PRIORITIES = listOf(PRIORITY_URGENT, PRIORITY_HIGH, PRIORITY_NORMAL, PRIORITY_LOW)
}
