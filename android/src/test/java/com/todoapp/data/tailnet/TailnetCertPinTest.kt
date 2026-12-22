package com.todoapp.data.tailnet

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Test
import java.math.BigInteger
import java.security.Principal
import java.security.PublicKey
import java.security.cert.CertPathValidatorException
import java.security.cert.X509Certificate
import java.util.Date
import java.security.Provider
import javax.net.ssl.SSLSession
import javax.net.ssl.X509TrustManager

/**
 * 自签证书 pin 判定测试（纯 JVM，不触碰 Android 证书体系）：
 * - PinnedTrustManager：叶子指纹命中 pin 放行；未命中回退系统信任链
 * - hostnameVerifier：pin 命中时放行 hostname 不匹配（自签证书 SAN 常不含 IP）
 * - sha256Hex 已知向量
 */
class TailnetCertPinTest {

    /** 仅 getEncoded 有效的桩证书，其余返回安全默认值 */
    private class StubCert(private val encoded: ByteArray) : X509Certificate() {
        override fun getAlgorithmName(): String = "SHA256withRSA"
        override fun getSigAlgName(): String = "SHA256withRSA"
        override fun checkValidity(d: Long) {}
        override fun checkValidity(date: Date?) {}
        override fun getVersion(): Int = 3
        override fun getSerialNumber(): BigInteger = BigInteger.ONE
        override fun getIssuerX500Principal(): Principal =
            java.security.cert.X500Principal.parseName("CN=test-issuer")
        override fun getSubjectX500Principal(): Principal =
            java.security.cert.X500Principal.parseName("CN=test-server")
        override fun getIssuerDN(): String = "CN=test-issuer"
        override fun getSubjectDN(): String = "CN=test-server"
        override fun getNotBefore(): Date = Date(0)
        override fun getNotAfter(): Date = Date(Long.MAX_VALUE)
        override fun getSignature(): ByteArray = ByteArray(0)
        override fun getEncoded(): ByteArray = encoded
        override fun getCriticalExtensionOIDs(): List<String> = emptyList()
        override fun getNonCriticalExtensionOIDs(): List<String> = emptyList()
        override fun getExtensionValue(oid: String): ByteArray = ByteArray(0)
        override fun getSubjectAlternativeNames(): List<String> = emptyList()
        override fun getIssuerAlternativeNames(): List<String> = emptyList()
        override fun checkSignature(sigProvider: Provider?) {}
        override fun checkSignature(publicKey: PublicKey) {}
        override fun getSigAlgOID(): String = "1.2.840.113549.1.1.11"
        override fun getSigCertValue(): ByteArray = ByteArray(0)
    }

    private class RecordingTrustManager(
        var fallbackChecks: Int = 0,
        private val reject: Boolean = true
    ) : X509TrustManager {
        override fun checkServerTrusted(chain: Array<X509Certificate>, authType: String) {
            fallbackChecks++
            if (reject) throw CertPathValidatorException("模拟系统链不信任")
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
        val pinnedCert = StubCert("pinned-leaf".toByteArray())
        val fp = TailnetCertPin.certFingerprintHex(pinnedCert)
        val fallback = RecordingTrustManager()
        val tm = TailnetCertPin.PinnedTrustManager(setOf(fp), fallback)

        tm.checkServerTrusted(arrayOf(pinnedCert), "RSA")
        assertEquals("pin 命中不应触碰系统信任链", 0, fallback.fallbackChecks)
    }

    @Test
    fun testPinnedTrustManagerDelegatesUnpinnedToSystem() {
        val otherCert = StubCert("other-leaf".toByteArray())
        val fp = TailnetCertPin.certFingerprintHex(StubCert("pinned-leaf".toByteArray()))
        val fallback = RecordingTrustManager()
        val tm = TailnetCertPin.PinnedTrustManager(setOf(fp), fallback)

        val thrown = try {
            tm.checkServerTrusted(arrayOf(otherCert), "RSA")
            null
        } catch (e: Exception) {
            e
        }
        assertTrue("未命中 pin 应回退系统链并被其拒绝", thrown is CertPathValidatorException)
        assertEquals(1, fallback.fallbackChecks)
    }

    @Test
    fun testPinnedTrustManagerAllowsSystemTrustedChainWhenNoPinMatches() {
        val cert = StubCert("system-ca-leaf".toByteArray())
        val fp = TailnetCertPin.certFingerprintHex(StubCert("unrelated".toByteArray()))
        val accepting = RecordingTrustManager(reject = false)
        val tm = TailnetCertPin.PinnedTrustManager(setOf(fp), accepting)

        tm.checkServerTrusted(arrayOf(cert), "RSA")
        assertEquals(1, accepting.fallbackChecks)
    }

    private class StubSession(private val certs: Array<X509Certificate>) : SSLSession {
        override fun getProtocol(): String = "TLSv1.3"
        override fun invalidate() {}
        override fun close() {}
        override fun getPeerPrincipal(): Principal =
            java.security.cert.X500Principal.parseName("CN=test-server")
        override fun getLocalPrincipal(): Principal? = null
        override fun getPeerCertificates(): Array<java.security.cert.Certificate> =
            certs.map { it as java.security.cert.Certificate }.toTypedArray()
        override fun getCipherSuite(): String = "TLS_RSA_WITH_AES_128_GCM_SHA256"
        override fun getSessionID(): ByteArray = ByteArray(0)
        override fun getSupportedSSLEngineSession(): javax.net.ssl.SSLEngineSession =
            throw UnsupportedOperationException()
    }

    @Test
    fun testHostnameVerifierAllowsPinnedLeafWithMismatchedHost() {
        val pinnedCert = StubCert("self-signed-lan".toByteArray())
        val fp = TailnetCertPin.certFingerprintHex(pinnedCert)
        val verifier = TailnetCertPin.hostnameVerifier(mapOf("192.168.1.50:8443" to fp))

        // 自签证书 SAN 不含 IP：指纹命中且 host 与 pin 键一致即放行
        assertTrue(verifier.verify("192.168.1.50", StubSession(arrayOf(pinnedCert))))
    }

    @Test
    fun testHostnameVerifierRejectsPinnedCertFromOtherHost() {
        val cert = StubCert("lan-cert".toByteArray())
        val fp = TailnetCertPin.certFingerprintHex(cert)
        // pin 只为 192.168.1.50 确认过；其他 host 出示同一证书不得经 pin 通道放行
        val verifier = TailnetCertPin.hostnameVerifier(mapOf("192.168.1.50:8443" to fp))
        val allowed = try {
            verifier.verify("example.com", StubSession(arrayOf(cert)))
        } catch (e: Exception) {
            // 系统校验器对桩 session 抛异常同样视为“未放行”
            false
        }
        assertFalse(allowed)
    }
}
