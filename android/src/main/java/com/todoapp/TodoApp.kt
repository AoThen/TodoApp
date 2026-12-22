package com.todoapp

import android.app.Application
import androidx.work.Configuration
import com.todoapp.config.AppConfig
import com.todoapp.data.crypto.KeyStorage
import com.todoapp.data.remote.RetrofitClient
import com.todoapp.data.tailnet.TailnetManager
import com.todoapp.utils.JwtUtils
import com.todoapp.utils.ThemeUtils
import dagger.hilt.android.HiltAndroidApp

@HiltAndroidApp
class TodoApp : Application(), Configuration.Provider {

    override fun onCreate() {
        super.onCreate()

        KeyStorage.init()
        AppConfig.initialize(this)
        // 进程重启后恢复上次配对的服务端地址，避免登录/同步仍指向构建期默认地址
        RetrofitClient.setBaseUrl(AppConfig.getBaseUrl())
        // 恢复 Tailnet 连接配置（未配置/未启用时 no-op；WorkManager 冷启动也经此路径重建节点）
        TailnetManager.init(this)
        ThemeUtils.applySavedMode(this)
    }

    // WorkManager 2.9+ 的 Configuration.Provider 使用属性而非 getter 方法
    override val workManagerConfiguration: Configuration
        get() = Configuration.Builder()
            .setMinimumLoggingLevel(if (BuildConfig.DEBUG) android.util.Log.DEBUG else android.util.Log.ERROR)
            .build()

    fun isUserPaired(): Boolean {
        return try {
            KeyStorage.hasValidPairing(this)
        } catch (e: Exception) {
            false
        }
    }

    fun isUserLoggedIn(): Boolean {
        val token = RetrofitClient.getAccessToken(this)
        if (token.isEmpty()) return false
        // Valid/Expired 均视为已登录：过期令牌由网络层 401→自动续期链路无感刷新，
        // 仅格式/类型非法或为空才判定为未登录，避免"假登录"（过期后仍进主界面且接口全 401）
        return when (JwtUtils.validateAccessToken(token)) {
            is JwtUtils.TokenValidation.Valid,
            is JwtUtils.TokenValidation.Expired -> true
            else -> false
        }
    }
}