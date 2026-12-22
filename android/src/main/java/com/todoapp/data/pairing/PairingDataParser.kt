package com.todoapp.data.pairing

import com.google.gson.Gson
import com.google.gson.JsonSyntaxException
import com.google.gson.annotations.SerializedName
import com.todoapp.data.crypto.AesGcmManager
import com.todoapp.utils.ServerUrlValidator

/**
 * 配对二维码数据模型：扫码页与配对 ViewModel 共用的唯一解析/校验来源。
 * 字段与 Web 端 buildPairingData 下发格式对齐：
 *   - type/v/server/key/expires（expires 为秒级时间戳数字，Web 端 Math.floor(getTime()/1000)）
 * 自定义服务器路径（PairingFragment.applyCustomServer）构造的 JSON 仅含 type/v/server，
 * key 与 expires 为空属合法：key 为空走服务端 initPairing 领取一次性码，expires 为空无过期语义。
 * release 开启混淆后 Gson 反射按字段名匹配会失败，必须显式声明序列化名。
 * 注意：Gson 反射分配绕过构造器，JSON 缺字段时非空声明字段实际可能为 null，故可空字段一律判空后使用。
 */
data class PairingData(
    @SerializedName("type") val type: String?,
    @SerializedName("v") val v: Int,
    @SerializedName("key") val key: String?,
    @SerializedName("server") val server: String?,
    @SerializedName("expires") val expires: Long?
)

sealed class PairingParseResult {
    data class Success(val data: PairingData) : PairingParseResult()
    object Invalid : PairingParseResult()
    object InvalidServer : PairingParseResult()
    object InvalidKey : PairingParseResult()
    object OutdatedVersion : PairingParseResult()
    object Expired : PairingParseResult()
}

object PairingDataParser {

    private const val TYPE_PAIRING = "todoapp-pairing"
    private const val MIN_VERSION = 2

    /**
     * 解析并校验配对二维码。
     * @param nowMillis 当前时间（毫秒），可注入便于测试；默认取系统时间。
     */
    fun parse(rawValue: String, nowMillis: Long = System.currentTimeMillis()): PairingParseResult {
        val data: PairingData? = try {
            Gson().fromJson(rawValue, PairingData::class.java)
        } catch (e: JsonSyntaxException) {
            null
        }

        if (data == null || data.type != TYPE_PAIRING) {
            return PairingParseResult.Invalid
        }

        if (data.v < MIN_VERSION) {
            return PairingParseResult.OutdatedVersion
        }

        val server = data.server?.trim()
        if (server == null || !ServerUrlValidator.isValidServerUrl(server)) {
            return PairingParseResult.InvalidServer
        }

        val key = data.key
        if (!key.isNullOrEmpty() && !AesGcmManager.isValidKey(key)) {
            return PairingParseResult.InvalidKey
        }

        val expiresAt = data.expires
        if (expiresAt != null && expiresAt <= nowMillis / 1000) {
            return PairingParseResult.Expired
        }

        return PairingParseResult.Success(PairingData(data.type, data.v, key, server, expiresAt))
    }
}
