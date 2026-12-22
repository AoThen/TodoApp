package com.todoapp.data.tailnet

import io.mockk.every
import io.mockk.mockk
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import java.security.cert.X509Certificate
import javax.net.ssl.SSLSession
import javax.net.ssl.X509TrustManager

/**
 * 自签证书 pin 判定测试（纯 JVM）：
 * - PinnedTrustManager：叶子指纹命中 pin 放行；未命中回退系统信任链
 * - hostnameVerifier：pin 命中且 host 与 pin 键一致才放行（自签证书 SAN 常不含 IP），
 *   且 pin 不得跨 host 复用
 * - sha256Hex 已知向量
 *
 * 证书/会话桩用 MockK（JVM 单测）：android.jar 的 X509Certificate/SSLSession
 * 桩签名与 JDK 不一致，直接子类化会在单测编译期出错。
 */
class TailnetCertPinTest {

    private fun stubCert(leafBytes: ByteArray): X509Certificate {
        val cert = mockk<X509Certificate>(relaxed = true)
        every { cert.encoded } returns leafBytes
        return cert
    }

    private fun stubSession(vararg leafBytes: ByteArray): SSLSession {
        val certs = leafBytes.map { bytes -> stubCert(bytes) }.toTypedArray()
        val session = mockk<SSLSession>(relaxed = true)
        every { session.peerCertificates } returns certs
        return session
    }

    private class RejectingTrustManager(
        var fallbackChecks: Int = 0
    ) : X509TrustManager {
        override fun checkServerTrusted(chain: Array<X509Certificate>, authType: String) {
            fallbackChecks++
            throw java.security.cert.CertPathValidatorException("模拟系统链不信任")
        }

        override fun checkClientTrusted(chain: Array<X509Certificate>, authType: String) {}

        override fun getAcceptedIssuers(): Array<X509Certificate> = arrayOf()
    }

    @Test
    fun testSha256HexKnownVector() {
        // "abc" 的 SHA-256
        assertEquals(
            "BA7816BF8F01CFEA414140DE5DAE2223B00361A396177A9CB410FF61F20015AD",
            TailnetCertPin.sha256Hex("abc".toByteArray())
        )
    }

    @Test
    fun testPinnedTrustManagerAcceptsPinnedLeaf() {
        val pinnedCert = stubCert("pinned-leaf".toByteArray())
        val fp = TailnetCertPin.certFingerprintHex(pinnedCert)
        val fallback = RejectingTrustManager()
        val tm = TailnetCertPin.PinnedTrustManager(setOf(fp), fallback)

        tm.checkServerTrusted(arrayOf(pinnedCert), "RSA")
        assertEquals("pin 命中不应触碰系统信任链", 0, fallback.fallbackChecks)
    }

    @Test
    fun testPinnedTrustManagerDelegatesUnpinnedToSystem() {
        val otherCert = stubCert("other-leaf".toByteArray())
        val fp = TailnetCertPin.certFingerprintHex(stubCert("pinned-leaf".toByteArray()))
        val fallback = RejectingTrustManager()
        val tm = TailnetCertPin.PinnedTrustManager(setOf(fp), fallback)

        val thrown = try {
            tm.checkServerTrusted(arrayOf(otherCert), "RSA")
            null
        } catch (e: Exception) {
            e
        }
        assertTrue("未命中 pin 应回退系统链并被其拒绝", thrown is java.security.cert.CertPathValidatorException)
        assertEquals(1, fallback.fallbackChecks)
    }

    @Test
    fun testPinnedTrustManagerAllowsSystemTrustedChainWhenNoPinMatches() {
        val cert = stubCert("system-ca-leaf".toByteArray())
        val fp = TailnetCertPin.certFingerprintHex(stubCert("unrelated".toByteArray()))
        val accepting = object : X509TrustManager {
            var checks = 0
            override fun checkServerTrusted(chain: Array<X509Certificate>, authType: String) {
                checks++
            }

            override fun checkClientTrusted(chain: Array<X509Certificate>, authType: String) {}

            override fun getAcceptedIssuers(): Array<X509Certificate> = arrayOf()
        }
        val tm = TailnetCertPin.PinnedTrustManager(setOf(fp), accepting)

        tm.checkServerTrusted(arrayOf(cert), "RSA")
        assertEquals("未命中 pin 应委托系统信任链", 1, accepting.checks)
    }

    @Test
    fun testHostnameVerifierAllowsPinnedLeafWithMismatchedHost() {
        val pinnedCert = stubCert("self-signed-lan".toByteArray())
        val fp = TailnetCertPin.certFingerprintHex(pinnedCert)
        val verifier = TailnetCertPin.hostnameVerifier(mapOf("192.168.1.50:8443" to fp))

        // 自签证书 SAN 不含 IP：指纹命中且 host 与 pin 键一致即放行
        assertTrue(verifier.verify("192.168.1.50", stubSession("self-signed-lan".toByteArray())))
    }

    @Test
    fun testHostnameVerifierRejectsPinnedCertFromOtherHost() {
        val cert = stubCert("lan-cert".toByteArray())
        val fp = TailnetCertPin.certFingerprintHex(cert)
        val verifier = TailnetCertPin.hostnameVerifier(mapOf("192.168.1.50:8443" to fp))

        // pin 只为 192.168.1.50 确认过；其他 host 出示同一证书不得经 pin 通道放行
        val allowed = try {
            verifier.verify("example.com", stubSession("lan-cert".toByteArray()))
        } catch (e: Exception) {
            // 系统校验器对桩 session 抛异常同样视为"未放行"
            false
        }
        assertFalse(allowed)
    }
}
