package com.todoapp.data.pairing

import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.annotation.Config

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34])
class PairingDataParserTest {

    // 固定"当前时刻"，避免依赖系统时钟：2026-01-01 00:00:00 UTC
    private val nowMillis = 1767225600000L

    // 未过期的过期时间戳（当前时刻 + 5 分钟，秒级）
    private val validExpires = nowMillis / 1000 + 5 * 60

    private fun pairingJson(
        type: String = "todoapp-pairing",
        v: Int = 2,
        key: String? = "a".repeat(64),
        server: String = "https://example.com",
        expires: Long? = validExpires
    ): String = buildString {
        append("{")
        append("\"type\":\"$type\",")
        append("\"v\":$v,")
        if (key != null) append("\"key\":\"$key\",")
        if (expires != null) append("\"expires\":$expires,")
        append("\"server\":\"$server\"")
        append("}")
    }

    @Test
    fun `正常v2二维码返回Success并携带字段`() {
        val result = PairingDataParser.parse(pairingJson(), nowMillis)

        assertTrue(result is PairingParseResult.Success)
        val data = (result as PairingParseResult.Success).data
        assertEquals("todoapp-pairing", data.type)
        assertEquals(2, data.v)
        assertEquals("a".repeat(64), data.key)
        assertEquals("https://example.com", data.server)
        assertEquals(validExpires, data.expires)
    }

    @Test
    fun `坏JSON返回Invalid`() {
        assertEquals(PairingParseResult.Invalid, PairingDataParser.parse("not-json{{", nowMillis))
    }

    @Test
    fun `空字符串返回Invalid`() {
        assertEquals(PairingParseResult.Invalid, PairingDataParser.parse("", nowMillis))
    }

    @Test
    fun `字面量null返回Invalid`() {
        assertEquals(PairingParseResult.Invalid, PairingDataParser.parse("null", nowMillis))
    }

    @Test
    fun `type不符返回Invalid`() {
        assertEquals(
            PairingParseResult.Invalid,
            PairingDataParser.parse(pairingJson(type = "other-app"), nowMillis)
        )
    }

    @Test
    fun `type缺失返回Invalid`() {
        val json = "{\"v\":2,\"key\":\"${"a".repeat(64)}\",\"server\":\"https://example.com\",\"expires\":$validExpires}"
        assertEquals(PairingParseResult.Invalid, PairingDataParser.parse(json, nowMillis))
    }

    @Test
    fun `v1返回OutdatedVersion`() {
        assertEquals(
            PairingParseResult.OutdatedVersion,
            PairingDataParser.parse(pairingJson(v = 1), nowMillis)
        )
    }

    @Test
    fun `v缺失视为过旧`() {
        val json = "{\"type\":\"todoapp-pairing\",\"key\":\"${"a".repeat(64)}\",\"server\":\"https://example.com\",\"expires\":$validExpires}"
        assertEquals(PairingParseResult.OutdatedVersion, PairingDataParser.parse(json, nowMillis))
    }

    @Test
    fun `host为空返回InvalidServer`() {
        assertEquals(
            PairingParseResult.InvalidServer,
            PairingDataParser.parse(pairingJson(server = "https://"), nowMillis)
        )
    }

    @Test
    fun `server缺失返回InvalidServer`() {
        val json = "{\"type\":\"todoapp-pairing\",\"v\":2,\"key\":\"${"a".repeat(64)}\",\"expires\":$validExpires}"
        assertEquals(PairingParseResult.InvalidServer, PairingDataParser.parse(json, nowMillis))
    }

    @Test
    fun `非http协议返回InvalidServer`() {
        assertEquals(
            PairingParseResult.InvalidServer,
            PairingDataParser.parse(pairingJson(server = "ftp://example.com"), nowMillis)
        )
    }

    @Test
    fun `key非64hex返回InvalidKey`() {
        assertEquals(
            PairingParseResult.InvalidKey,
            PairingDataParser.parse(pairingJson(key = "abc123"), nowMillis)
        )
    }

    @Test
    fun `key含非hex字符返回InvalidKey`() {
        assertEquals(
            PairingParseResult.InvalidKey,
            PairingDataParser.parse(pairingJson(key = "g".repeat(64)), nowMillis)
        )
    }

    @Test
    fun `key空字符串放行走initPairing`() {
        val result = PairingDataParser.parse(pairingJson(key = ""), nowMillis)
        assertTrue(result is PairingParseResult.Success)
    }

    @Test
    fun `已过期返回Expired`() {
        val expired = nowMillis / 1000 - 1
        assertEquals(
            PairingParseResult.Expired,
            PairingDataParser.parse(pairingJson(expires = expired), nowMillis)
        )
    }

    @Test
    fun `恰好等于过期时刻返回Expired`() {
        // 边界：now == expires*1000，与服务端「当前时刻不早于过期时刻即过期」语义一致
        assertEquals(
            PairingParseResult.Expired,
            PairingDataParser.parse(pairingJson(expires = nowMillis / 1000), nowMillis)
        )
    }

    @Test
    fun `未过期返回Success`() {
        val result = PairingDataParser.parse(pairingJson(expires = validExpires), nowMillis)
        assertTrue(result is PairingParseResult.Success)
    }

    @Test
    fun `自定义服务器JSON无key无expires返回Success`() {
        val json = "{\"type\":\"todoapp-pairing\",\"v\":2,\"server\":\"https://lan.example.com\"}"
        val result = PairingDataParser.parse(json, nowMillis)

        assertTrue(result is PairingParseResult.Success)
        val data = (result as PairingParseResult.Success).data
        assertEquals(null, data.key)
        assertEquals(null, data.expires)
        assertEquals("https://lan.example.com", data.server)
    }

    @Test
    fun `expires非数字返回Invalid`() {
        val json = "{\"type\":\"todoapp-pairing\",\"v\":2,\"key\":\"${"a".repeat(64)}\",\"expires\":\"abc\",\"server\":\"https://example.com\"}"
        assertEquals(PairingParseResult.Invalid, PairingDataParser.parse(json, nowMillis))
    }

    @Test
    fun `http协议放行`() {
        val result = PairingDataParser.parse(
            pairingJson(server = "http://192.168.1.10:8080"),
            nowMillis
        )
        assertTrue(result is PairingParseResult.Success)
    }
}
