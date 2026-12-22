package com.todoapp.utils

import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.annotation.Config

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34])
class ServerUrlValidatorTest {

    @Test
    fun `https 公网地址不触发明文警示`() {
        assertFalse(ServerUrlValidator.requiresPlainHttpWarning("https://8.8.8.8"))
        assertFalse(ServerUrlValidator.requiresPlainHttpWarning("https://example.com"))
    }

    @Test
    fun `私网 http 地址不触发警示`() {
        assertFalse(ServerUrlValidator.requiresPlainHttpWarning("http://10.0.0.5:8080"))
        assertFalse(ServerUrlValidator.requiresPlainHttpWarning("http://172.16.1.1"))
        assertFalse(ServerUrlValidator.requiresPlainHttpWarning("http://172.31.255.255"))
        assertFalse(ServerUrlValidator.requiresPlainHttpWarning("http://192.168.1.10"))
        assertFalse(ServerUrlValidator.requiresPlainHttpWarning("http://169.254.10.1"))
        assertFalse(ServerUrlValidator.requiresPlainHttpWarning("http://127.0.0.1"))
        assertFalse(ServerUrlValidator.requiresPlainHttpWarning("http://localhost"))
    }

    @Test
    fun `CGNAT 与 Tailscale ULA 视为受信不触发警示`() {
        // 100.64.0.0/10 边界内
        assertFalse(ServerUrlValidator.requiresPlainHttpWarning("http://100.64.0.1"))
        assertFalse(ServerUrlValidator.requiresPlainHttpWarning("http://100.127.255.1"))
        // ULA IPv6（带方括号与裸 host 两种形态）
        assertFalse(ServerUrlValidator.requiresPlainHttpWarning("http://[fd7a:115c:a1e0::5]"))
        assertFalse(ServerUrlValidator.requiresPlainHttpWarning("http://fd7a:115c:a1e0::5"))
        assertFalse(ServerUrlValidator.requiresPlainHttpWarning("http://[::1]"))
        assertFalse(ServerUrlValidator.requiresPlainHttpWarning("http://[fe80::1]"))
    }

    @Test
    fun `公网 IPv4 与边界外 CGNAT 触发警示`() {
        assertTrue(ServerUrlValidator.requiresPlainHttpWarning("http://8.8.8.8"))
        assertTrue(ServerUrlValidator.requiresPlainHttpWarning("http://172.15.0.1"))
        assertTrue(ServerUrlValidator.requiresPlainHttpWarning("http://172.32.0.1"))
        assertTrue(ServerUrlValidator.requiresPlainHttpWarning("http://100.63.255.255"))
        assertTrue(ServerUrlValidator.requiresPlainHttpWarning("http://100.128.0.1"))
    }

    @Test
    fun `主机名 http 无法判定网段按警示处理`() {
        assertTrue(ServerUrlValidator.requiresPlainHttpWarning("http://server.example.com"))
        assertTrue(ServerUrlValidator.requiresPlainHttpWarning("http://myserver"))
        // 以 fe80 开头的主机名不是 IPv6 字面量，不应误判受信
        assertTrue(ServerUrlValidator.requiresPlainHttpWarning("http://fe80evil.com"))
    }

    @Test
    fun `通用 ULA 与链路本地 IPv6 视为受信`() {
        assertFalse(ServerUrlValidator.requiresPlainHttpWarning("http://[fd00::1]"))
        assertFalse(ServerUrlValidator.requiresPlainHttpWarning("http://[fc12:3456::1]"))
        assertFalse(ServerUrlValidator.requiresPlainHttpWarning("http://[fe80::1%25en0]"))
        assertFalse(ServerUrlValidator.requiresPlainHttpWarning("http://[febf::1]"))
        // 公网 IPv6 触发警示
        assertTrue(ServerUrlValidator.requiresPlainHttpWarning("http://[2606:4700:4700::1111]"))
    }

    @Test
    fun `isValidServerUrl 行为不变：仅校验协议与 host`() {
        assertTrue(ServerUrlValidator.isValidServerUrl("http://8.8.8.8"))
        assertTrue(ServerUrlValidator.isValidServerUrl("https://example.com"))
        assertFalse(ServerUrlValidator.isValidServerUrl("ftp://example.com"))
        assertFalse(ServerUrlValidator.isValidServerUrl(""))
    }
}
