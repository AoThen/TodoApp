package com.todoapp.ui.pairing

import android.provider.Settings
import androidx.lifecycle.ViewModel
import androidx.lifecycle.viewModelScope
import com.google.gson.Gson
import com.google.gson.JsonSyntaxException
import com.google.gson.annotations.SerializedName
import com.todoapp.R
import com.todoapp.config.AppConfig
import com.todoapp.data.crypto.EcdhKeyWrap
import com.todoapp.data.crypto.KeyStorage
import com.todoapp.data.remote.InitPairingRequest
import com.todoapp.data.remote.PairingRequest
import com.todoapp.data.remote.RetrofitClient
import com.todoapp.data.tailnet.TailnetManager
import com.todoapp.data.tailnet.TailnetSettings
import com.todoapp.utils.ServerUrlValidator
import dagger.hilt.android.lifecycle.HiltViewModel
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.launch
import javax.inject.Inject

data class PairingData(
    // release 开启混淆后 Gson 反射按字段名匹配会失败，必须显式声明序列化名
    @SerializedName("type") val type: String,
    @SerializedName("v") val v: Int,
    @SerializedName("key") val key: String?,
    @SerializedName("server") val server: String,
    @SerializedName("expires") val expires: String?
)

sealed class PairingState {
    object Idle : PairingState()
    object Loading : PairingState()
    data class Success(val message: String) : PairingState()
    data class Error(val message: String) : PairingState()
}

@HiltViewModel
class PairingViewModel @Inject constructor() : ViewModel() {

    private var _pairingState = MutableStateFlow<PairingState>(PairingState.Idle)
    val pairingState: StateFlow<PairingState> = _pairingState.asStateFlow()

    fun pairDevice(qrData: String, context: android.content.Context) {
        viewModelScope.launch {
            _pairingState.value = PairingState.Loading

            try {
                val pairingData = parsePairingData(qrData)

                if (pairingData == null || !isValidPairingData(pairingData)) {
                    _pairingState.value = PairingState.Error(
                        context.getString(R.string.pairing_failed)
                    )
                    return@launch
                }

                val deviceId = resolveDeviceId(context)
                if (deviceId.isEmpty()) {
                    _pairingState.value = PairingState.Error(
                        context.getString(R.string.pairing_failed) + ": 无法获取设备ID"
                    )
                    return@launch
                }

                var pairingKey = pairingData.key
                var serverUrl = pairingData.server

                // 无配对凭据（如自定义服务器）时，先向服务端申请一次性配对码
                if (pairingKey.isNullOrEmpty()) {
                    val initResponse = RetrofitClient.getPairingApiService(context, pairingData.server)
                        .initPairing(InitPairingRequest("android", deviceId))
                    val initBody = initResponse.body()
                    if (!initResponse.isSuccessful || initBody == null) {
                        _pairingState.value = PairingState.Error(
                            context.getString(R.string.pairing_failed) + ": 无法获取配对密钥"
                        )
                        return@launch
                    }
                    pairingKey = initBody.key
                    serverUrl = initBody.serverUrl.ifBlank { serverUrl }
                }

                // 生成一次性客户端密钥对，用其公钥领取本设备专属密钥
                val clientKey = EcdhKeyWrap.generateClientKeyPair()
                val pairResponse = RetrofitClient.getPairingApiService(context, serverUrl).pairDevice(
                    PairingRequest(
                        key = pairingKey,
                        deviceType = "android",
                        deviceId = deviceId,
                        clientPublicKey = clientKey.publicKeySpkiB64
                    )
                )
                val pairBody = pairResponse.body()
                if (!pairResponse.isSuccessful || pairBody == null) {
                    _pairingState.value = PairingState.Error(
                        context.getString(R.string.pairing_failed)
                    )
                    return@launch
                }

                val wrappedKey = pairBody.wrappedKey
                val serverPublicKey = pairBody.serverPublicKey
                val nonce = pairBody.nonce
                if (wrappedKey.isNullOrEmpty() || serverPublicKey.isNullOrEmpty() || nonce.isNullOrEmpty()) {
                    _pairingState.value = PairingState.Error(
                        context.getString(R.string.pairing_failed) + ": 配对响应缺少密钥材料"
                    )
                    return@launch
                }

                val deviceKey = EcdhKeyWrap.unwrapDeviceKey(
                    clientPrivateKey = clientKey.privateKey,
                    clientPublicSpki = clientKey.publicKeySpki,
                    serverPublicKeyB64 = serverPublicKey,
                    wrappedKeyB64 = wrappedKey,
                    nonceB64 = nonce,
                    deviceId = deviceId,
                    pairingKey = pairingKey
                )

                if (!KeyStorage.saveKey(context, deviceKey, serverUrl)) {
                    _pairingState.value = PairingState.Error(
                        context.getString(R.string.pairing_failed) + ": 本机安全存储不可用"
                    )
                    return@launch
                }

                // 同步刷新加密拦截器的内存密钥缓存，使后续请求立即启用加密通道
                com.todoapp.data.crypto.CryptoInterceptor.getInstance(context.applicationContext).refreshKey()
                // 换服务器后旧账号的凭据绝不能带到新服务器（不同服务器账号体系互不通用）
                RetrofitClient.clearToken(context.applicationContext)
                RetrofitClient.setBaseUrl(serverUrl)
                // 同步更新并持久化到 AppConfig，保证 Hilt 注入的登录/业务通道与同步通道指向同一服务器
                AppConfig.setBaseUrl(context.applicationContext, serverUrl)

                // T1 内网直连：配对响应携带配置时自动写入并启用（已有手动配置的设备名保持不变）；
                // 无配置（null/不全）时静默跳过，继续走既有公网/LAN 直连。
                // acceptRoutes 保留设置页既有开关；已启用时 saveConfig 内部已重启，未启用才补 setEnabled，避免双重启
                pairBody.tailnet?.let { cfg ->
                    val controlUrl = cfg.controlUrl
                    val authKey = cfg.authKey
                    if (!controlUrl.isNullOrBlank() && !authKey.isNullOrBlank()) {
                        val appCtx = context.applicationContext
                        val existing = TailnetSettings(appCtx)
                        val wasEnabled = existing.isEnabled
                        TailnetManager.saveConfig(
                            appCtx,
                            existing.hostname.ifBlank { TailnetSettings.defaultHostname() },
                            authKey,
                            controlUrl,
                            existing.acceptRoutes
                        )
                        if (!wasEnabled) {
                            TailnetManager.setEnabled(appCtx, true)
                        }
                    }
                }

                _pairingState.value = PairingState.Success(
                    context.getString(R.string.pairing_success)
                )

            } catch (e: JsonSyntaxException) {
                _pairingState.value = PairingState.Error(
                    context.getString(R.string.pairing_invalid_qr)
                )
            } catch (e: Exception) {
                _pairingState.value = PairingState.Error(
                    context.getString(R.string.pairing_failed) + ": ${e.message}"
                )
            }
        }
    }

    private fun resolveDeviceId(context: android.content.Context): String {
        val prefs = context.getSharedPreferences("TodoAppPrefs", android.content.Context.MODE_PRIVATE)
        val existing = prefs.getString("device_id", null)
        if (!existing.isNullOrEmpty()) {
            return existing
        }
        val id = Settings.Secure.getString(
            context.contentResolver,
            Settings.Secure.ANDROID_ID
        ) ?: return ""
        prefs.edit().putString("device_id", id).apply()
        return id
    }

    private fun parsePairingData(qrData: String): PairingData? {
        // 非法 JSON 或字面量 "null" 会得到 null，由调用方按无效二维码处理
        return Gson().fromJson(qrData, PairingData::class.java)
    }

    private fun isValidPairingData(data: PairingData): Boolean {
        if (data.type != "todoapp-pairing" || data.v < 2) {
            return false
        }

        if (data.server.isBlank()) {
            return false
        }

        // 服务端地址校验：http/https 均放行（Tailnet 场景允许局域网自托管服务器）；
        // 明文风险由应用层 E2E 加密兜底，不再按构建类型区分
        if (!ServerUrlValidator.isValidServerUrl(data.server)) {
            return false
        }

        if (!data.key.isNullOrEmpty()) {
            return data.key.matches(Regex("[0-9a-fA-F]{64}"))
        }

        return true
    }
}
