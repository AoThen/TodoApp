package com.todoapp.ui

import com.todoapp.R

/**
 * 导航守卫：登录/配对状态决定强制跳转目标与认证屏判定，
 * 供 MainActivity 的导航分发与底部栏可见性逻辑复用。
 */
object NavigationGuard {

    fun isAuthScreen(destinationId: Int): Boolean =
        destinationId == R.id.pairingFragment || destinationId == R.id.loginFragment

    fun requiredDestination(
        isUserPaired: Boolean,
        isUserLoggedIn: Boolean,
        isGuestMode: Boolean = false
    ): Int? =
        when {
            // 游客模式：不强制登录/配对，直接放行主界面（同步与实时通知内部会安全跳过）
            isGuestMode -> null
            !isUserPaired -> R.id.pairingFragment
            !isUserLoggedIn -> R.id.loginFragment
            else -> null
        }

    /**
     * 冷启动正向跳转决策：从配对页（start destination）是否应直接前进到主界面。
     * 游客态已持久化、或"已配对且已登录"的既有会话，冷启动不应把用户挡在配对页。
     */
    fun shouldForwardFromPairing(
        isGuestMode: Boolean,
        isUserPaired: Boolean,
        isUserLoggedIn: Boolean
    ): Boolean = isGuestMode || (isUserPaired && isUserLoggedIn)
}
